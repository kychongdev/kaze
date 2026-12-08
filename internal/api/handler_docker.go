package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
)

const (
	// portsTimeout is how long one server gets to answer for the ports
	// list. A server that is slower is reported as unreachable, so one slow
	// server cannot hold up the whole page.
	portsTimeout = 5 * time.Second
	// portsWorkers is how many servers are asked at the same time.
	portsWorkers = 8
)

// Names of the messages the Docker event streams send.
const (
	eventDockerEvent = "event"
	eventLog         = "log"
	eventStats       = "stats"
	eventProgress    = "progress"
	eventDone        = "done"
)

// GetDockerInfo returns what `docker info` shows.
func (s *Server) GetDockerInfo(
	ctx context.Context,
	_ openapi.GetDockerInfoRequestObject,
) (openapi.GetDockerInfoResponseObject, error) {
	info, err := s.docker.Info(ctx, serverFrom(ctx).ID)
	if err != nil {
		return nil, err
	}

	return rawJSONResponse{body: info}, nil
}

// GetDockerVersion returns what `docker version` shows.
func (s *Server) GetDockerVersion(
	ctx context.Context,
	_ openapi.GetDockerVersionRequestObject,
) (openapi.GetDockerVersionResponseObject, error) {
	version, err := s.docker.Version(ctx, serverFrom(ctx).ID)
	if err != nil {
		return nil, err
	}

	return rawJSONResponse{body: version}, nil
}

// GetDockerDiskUsage returns how much disk space Docker's objects take.
func (s *Server) GetDockerDiskUsage(
	ctx context.Context,
	_ openapi.GetDockerDiskUsageRequestObject,
) (openapi.GetDockerDiskUsageResponseObject, error) {
	usage, err := s.docker.DiskUsage(ctx, serverFrom(ctx).ID)
	if err != nil {
		return nil, err
	}

	response := make(openapi.GetDockerDiskUsage200JSONResponse, 0, len(usage))
	for _, item := range usage {
		response = append(response, openapi.DiskUsage{
			Kind:        openapi.DiskUsageKind(item.Kind),
			Total:       item.Total,
			Active:      item.Active,
			Size:        item.Size,
			Reclaimable: item.Reclaimable,
		})
	}

	return response, nil
}

// StreamDockerEvents sends Docker's events as they happen, until the client
// closes the stream.
func (s *Server) StreamDockerEvents(
	ctx context.Context,
	_ openapi.StreamDockerEventsRequestObject,
) (openapi.StreamDockerEventsResponseObject, error) {
	serverID := serverFrom(ctx).ID

	return s.stream(ctx, func(send sendFunc) error {
		return s.docker.Events(ctx, serverID, func(event docker.Event) error {
			return send(eventDockerEvent, toAPIEvent(event))
		})
	}), nil
}

// PruneDocker removes unused objects of the kinds the request names.
func (s *Server) PruneDocker(
	ctx context.Context,
	request openapi.PruneDockerRequestObject,
) (openapi.PruneDockerResponseObject, error) {
	body := valueOr(request.Body, openapi.PruneRequest{})
	params := docker.PruneParams{
		Containers: valueOr(body.Containers, false),
		Images:     valueOr(body.Images, false),
		AllImages:  valueOr(body.AllImages, false),
		Volumes:    valueOr(body.Volumes, false),
		Networks:   valueOr(body.Networks, false),
		BuildCache: valueOr(body.BuildCache, false),
	}

	isEmpty := !params.Containers && !params.Images && !params.Volumes && !params.Networks && !params.BuildCache
	if isEmpty {
		return nil, newProblem(http.StatusBadRequest, "Choose at least one kind of object to prune.")
	}

	report, err := s.prune(ctx, params)
	if err != nil {
		return nil, err
	}

	return openapi.PruneDocker200JSONResponse(report), nil
}

// prune runs a prune on the request's server and puts what it removed in
// the audit entry, also when it failed part way.
func (s *Server) prune(ctx context.Context, params docker.PruneParams) (openapi.PruneReport, error) {
	server := serverFrom(ctx)

	auditTarget(ctx, "server", server.ID)

	report, err := s.docker.Prune(ctx, server.ID, params)

	auditDetail(ctx, "containers", report.Containers)
	auditDetail(ctx, "images", report.Images)
	auditDetail(ctx, "volumes", report.Volumes)
	auditDetail(ctx, "networks", report.Networks)
	auditDetail(ctx, "space_reclaimed", report.SpaceReclaimed)

	if err != nil {
		return openapi.PruneReport{}, err
	}

	return toAPIPruneReport(report), nil
}

// ListPublishedPorts returns every published port on every server where the
// user may see containers. Servers that do not answer are listed too, so a
// missing port is never taken for a closed one.
func (s *Server) ListPublishedPorts(
	ctx context.Context,
	_ openapi.ListPublishedPortsRequestObject,
) (openapi.ListPublishedPortsResponseObject, error) {
	user, _ := currentUser(ctx)

	scope, err := s.access.ScopeOf(ctx, subjectOf(user), access.ContainerView)
	if err != nil {
		return nil, err
	}

	servers, err := s.fleet.ListServers(ctx, scope)
	if err != nil {
		return nil, err
	}

	var (
		mu          sync.Mutex
		ports       = []openapi.PublishedPort{}
		unreachable = []uuid.UUID{}
		workers     sync.WaitGroup
		slots       = make(chan struct{}, portsWorkers)
	)

	for _, server := range servers {
		workers.Go(func() {
			slots <- struct{}{}

			defer func() { <-slots }()

			found, err := s.publishedPorts(ctx, server)

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				unreachable = append(unreachable, server.ID)

				// An offline server is normal. Anything else is worth a
				// look, and the response has no room to say why.
				if !errors.Is(err, docker.ErrOffline) {
					s.logger.WarnContext(ctx, "listing the ports of a server failed", "server_id", server.ID, "error", err)
				}

				return
			}

			ports = append(ports, found...)
		})
	}

	workers.Wait()

	// The servers answer in any order; sorting keeps the page stable.
	slices.SortFunc(ports, func(a, b openapi.PublishedPort) int {
		return cmp.Or(
			cmp.Compare(a.ServerName, b.ServerName),
			cmp.Compare(a.HostPort, b.HostPort),
			cmp.Compare(a.Protocol, b.Protocol),
			cmp.Compare(a.HostIp, b.HostIp),
		)
	})
	slices.SortFunc(unreachable, func(a, b uuid.UUID) int { return cmp.Compare(a.String(), b.String()) })

	return openapi.ListPublishedPorts200JSONResponse{Ports: ports, Unreachable: unreachable}, nil
}

// publishedPorts returns the published ports of one server's running
// containers.
func (s *Server) publishedPorts(ctx context.Context, server fleet.Server) ([]openapi.PublishedPort, error) {
	ctx, cancel := context.WithTimeout(ctx, portsTimeout)
	defer cancel()

	// Only running containers hold ports, so stopped ones are not asked for.
	containers, err := s.docker.ListContainers(ctx, server.ID, false)
	if err != nil {
		return nil, err
	}

	ports := []openapi.PublishedPort{}

	for _, container := range containers {
		for _, port := range container.Ports {
			if !port.IsPublished() {
				continue
			}

			ports = append(ports, openapi.PublishedPort{
				ServerId:      server.ID,
				ServerName:    server.Name,
				ContainerId:   container.ID,
				ContainerName: container.Name,
				ContainerPort: int(port.ContainerPort),
				Protocol:      port.Protocol,
				HostIp:        port.HostIP,
				HostPort:      int(port.HostPort),
				Public:        port.IsPublic(),
			})
		}
	}

	return ports, nil
}
