package api

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
)

// auditKindContainer is the first part of an audit target such as
// "container:web".
const auditKindContainer = "container"

// ListContainers returns the containers of a server.
func (s *Server) ListContainers(
	ctx context.Context,
	request openapi.ListContainersRequestObject,
) (openapi.ListContainersResponseObject, error) {
	containers, err := s.docker.ListContainers(ctx, serverFrom(ctx).ID, valueOr(request.Params.All, false))
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListContainers200JSONResponse, 0, len(containers))
	for _, container := range containers {
		response = append(response, toAPIContainer(container))
	}

	s.markRestartLoops(serverFrom(ctx).ID, response)

	return response, nil
}

// markRestartLoops marks the containers that keep restarting by
// themselves.
func (s *Server) markRestartLoops(serverID uuid.UUID, containers []openapi.Container) {
	if s.watcher == nil {
		return
	}

	loops := s.watcher.RestartLoops(serverID)

	for index := range containers {
		if loops[containers[index].Name] {
			containers[index].IsRestartLoop = new(true)
		}
	}
}

// CreateContainer creates a container and, unless asked not to, starts it.
// The image is pulled first when the server does not have it.
func (s *Server) CreateContainer(
	ctx context.Context,
	request openapi.CreateContainerRequestObject,
) (openapi.CreateContainerResponseObject, error) {
	server := serverFrom(ctx)
	spec := fromAPIContainerSpec(*request.Body)

	auditDetail(ctx, "image", spec.Image)

	if spec.Name != "" {
		auditObject(ctx, auditKindContainer, spec.Name)
	}

	warnings, err := s.checkPublicPorts(ctx, spec.Ports)
	if err != nil {
		return nil, err
	}

	spec.Auth, err = s.registryAuth(ctx, server.GroupID, spec.Image)
	if err != nil {
		return nil, err
	}

	created, err := s.docker.CreateContainer(ctx, server.ID, spec)
	if err != nil {
		return nil, err
	}

	if spec.Name == "" {
		auditObject(ctx, auditKindContainer, created.ID)
	}

	return openapi.CreateContainer201JSONResponse(toAPICreated(created, warnings)), nil
}

// InspectContainer returns everything Docker knows about a container. The
// values of environment variables are hidden unless the user holds
// container.view_env, because they often hold passwords.
func (s *Server) InspectContainer(
	ctx context.Context,
	request openapi.InspectContainerRequestObject,
) (openapi.InspectContainerResponseObject, error) {
	server := serverFrom(ctx)
	user, _ := currentUser(ctx)

	canSeeEnv, err := s.access.Can(ctx, subjectOf(user), access.ContainerViewEnv, server.GroupID)
	if err != nil {
		return nil, err
	}

	details, err := s.docker.InspectContainer(ctx, server.ID, request.Cid, canSeeEnv)
	if err != nil {
		return nil, err
	}

	return rawJSONResponse{body: details}, nil
}

// RemoveContainer deletes a container.
func (s *Server) RemoveContainer(
	ctx context.Context,
	request openapi.RemoveContainerRequestObject,
) (openapi.RemoveContainerResponseObject, error) {
	params := docker.RemoveParams{
		Force:       valueOr(request.Params.Force, false),
		WithVolumes: valueOr(request.Params.Volumes, false),
	}

	auditObject(ctx, auditKindContainer, request.Cid)
	auditDetail(ctx, "force", params.Force)
	auditDetail(ctx, "volumes", params.WithVolumes)

	if err := s.docker.RemoveContainer(ctx, serverFrom(ctx).ID, request.Cid, params); err != nil {
		return nil, err
	}

	return openapi.RemoveContainer204Response{}, nil
}

// StartContainer starts a stopped container.
func (s *Server) StartContainer(
	ctx context.Context,
	request openapi.StartContainerRequestObject,
) (openapi.StartContainerResponseObject, error) {
	if err := s.onContainer(ctx, request.Cid, s.docker.StartContainer); err != nil {
		return nil, err
	}

	return openapi.StartContainer204Response{}, nil
}

// StopContainer stops a running container.
func (s *Server) StopContainer(
	ctx context.Context,
	request openapi.StopContainerRequestObject,
) (openapi.StopContainerResponseObject, error) {
	auditObject(ctx, auditKindContainer, request.Cid)

	if err := s.docker.StopContainer(ctx, serverFrom(ctx).ID, request.Cid, request.Params.Timeout); err != nil {
		return nil, err
	}

	return openapi.StopContainer204Response{}, nil
}

// RestartContainer stops and starts a container.
func (s *Server) RestartContainer(
	ctx context.Context,
	request openapi.RestartContainerRequestObject,
) (openapi.RestartContainerResponseObject, error) {
	auditObject(ctx, auditKindContainer, request.Cid)

	if err := s.docker.RestartContainer(ctx, serverFrom(ctx).ID, request.Cid, request.Params.Timeout); err != nil {
		return nil, err
	}

	return openapi.RestartContainer204Response{}, nil
}

// KillContainer sends a signal to a container; SIGKILL unless another is
// named.
func (s *Server) KillContainer(
	ctx context.Context,
	request openapi.KillContainerRequestObject,
) (openapi.KillContainerResponseObject, error) {
	signal := valueOr(request.Params.Signal, "")

	auditObject(ctx, auditKindContainer, request.Cid)

	if signal != "" {
		auditDetail(ctx, "signal", signal)
	}

	if err := s.docker.KillContainer(ctx, serverFrom(ctx).ID, request.Cid, signal); err != nil {
		return nil, err
	}

	return openapi.KillContainer204Response{}, nil
}

// PauseContainer freezes the processes of a container.
func (s *Server) PauseContainer(
	ctx context.Context,
	request openapi.PauseContainerRequestObject,
) (openapi.PauseContainerResponseObject, error) {
	if err := s.onContainer(ctx, request.Cid, s.docker.PauseContainer); err != nil {
		return nil, err
	}

	return openapi.PauseContainer204Response{}, nil
}

// UnpauseContainer lets a paused container run again.
func (s *Server) UnpauseContainer(
	ctx context.Context,
	request openapi.UnpauseContainerRequestObject,
) (openapi.UnpauseContainerResponseObject, error) {
	if err := s.onContainer(ctx, request.Cid, s.docker.UnpauseContainer); err != nil {
		return nil, err
	}

	return openapi.UnpauseContainer204Response{}, nil
}

// onContainer runs an action that takes nothing but the container, and
// names the container in the audit entry.
func (s *Server) onContainer(
	ctx context.Context,
	containerID string,
	action func(ctx context.Context, serverID uuid.UUID, containerID string) error,
) error {
	auditObject(ctx, auditKindContainer, containerID)

	return action(ctx, serverFrom(ctx).ID, containerID)
}

// RenameContainer gives a container a new name.
func (s *Server) RenameContainer(
	ctx context.Context,
	request openapi.RenameContainerRequestObject,
) (openapi.RenameContainerResponseObject, error) {
	auditObject(ctx, auditKindContainer, request.Cid)
	auditDetail(ctx, "name", request.Body.Name)

	if err := s.docker.RenameContainer(ctx, serverFrom(ctx).ID, request.Cid, request.Body.Name); err != nil {
		return nil, err
	}

	return openapi.RenameContainer204Response{}, nil
}

// RecreateContainer replaces a container with a new one that has the
// changes of the request. The old container comes back if the new one does
// not start.
func (s *Server) RecreateContainer(
	ctx context.Context,
	request openapi.RecreateContainerRequestObject,
) (openapi.RecreateContainerResponseObject, error) {
	server := serverFrom(ctx)
	edit := fromAPIContainerEdit(*request.Body)

	auditObject(ctx, auditKindContainer, request.Cid)
	auditDetail(ctx, "changed", changedFields(edit))

	warnings := []string{}

	if edit.Ports != nil {
		var err error

		warnings, err = s.checkPublicPorts(ctx, *edit.Ports)
		if err != nil {
			return nil, err
		}
	}

	if edit.Image != nil {
		auditDetail(ctx, "image", *edit.Image)

		auth, err := s.registryAuth(ctx, server.GroupID, *edit.Image)
		if err != nil {
			return nil, err
		}

		edit.Auth = auth
	}

	created, err := s.docker.RecreateContainer(ctx, server.ID, request.Cid, edit)
	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "new_id", created.ID)

	return openapi.RecreateContainer200JSONResponse(toAPICreated(created, warnings)), nil
}

// changedFields names the parts of a container an edit replaces. The values
// stay out of the audit log: environment variables often hold passwords.
func changedFields(edit docker.Edit) []string {
	changed := []string{}

	if edit.Image != nil {
		changed = append(changed, "image")
	}

	if edit.Env != nil {
		changed = append(changed, "env")
	}

	if edit.Ports != nil {
		changed = append(changed, "ports")
	}

	if edit.Mounts != nil {
		changed = append(changed, "mounts")
	}

	if edit.Restart != nil {
		changed = append(changed, "restart_policy")
	}

	return changed
}

// maxTailBefore caps the lines asked for before a time.
const maxTailBefore = 10_000

// StreamContainerLogs sends the log of a container, line by line.
func (s *Server) StreamContainerLogs(
	ctx context.Context,
	request openapi.StreamContainerLogsRequestObject,
) (openapi.StreamContainerLogsResponseObject, error) {
	serverID := serverFrom(ctx).ID
	params := docker.LogParams{
		Tail:           valueOr(request.Params.Tail, 0),
		Limit:          valueOr(request.Params.Limit, 0),
		Follow:         valueOr(request.Params.Follow, false),
		WithTimestamps: valueOr(request.Params.Timestamps, false),
	}

	if request.Params.Since != nil {
		params.Since = *request.Params.Since
	}

	if request.Params.Until != nil {
		params.Until = *request.Params.Until
	}

	if params.Limit > 0 && params.Tail > 0 {
		return nil, newProblem(http.StatusBadRequest, "Ask for the newest lines (tail) or the first ones (limit), not both.")
	}

	// The newest lines before a time are gathered in Kaze's memory.
	if params.Tail > maxTailBefore && !params.Until.IsZero() {
		return nil, newProblem(http.StatusBadRequest, fmt.Sprintf("Ask for at most %d lines before a time.", maxTailBefore))
	}

	return s.stream(ctx, func(send sendFunc) error {
		result, err := s.docker.Logs(ctx, serverID, request.Cid, params, func(line docker.LogLine) error {
			return send(eventLog, openapi.LogLine{Stream: openapi.LogLineStream(line.Stream), Text: line.Text})
		})
		if err != nil {
			return err
		}

		// Tells the client the log is complete, so it does not reconnect.
		return send(eventEnd, openapi.LogEnd{Cut: result.IsCut})
	}), nil
}

// StreamContainerStats sends the resource use of a container about once a
// second, until the client closes the stream or the container stops.
func (s *Server) StreamContainerStats(
	ctx context.Context,
	request openapi.StreamContainerStatsRequestObject,
) (openapi.StreamContainerStatsResponseObject, error) {
	serverID := serverFrom(ctx).ID

	return s.stream(ctx, func(send sendFunc) error {
		err := s.docker.StatsStream(ctx, serverID, request.Cid, func(stats docker.Stats) error {
			return send(eventStats, toAPIStats(stats))
		})
		if err != nil {
			return err
		}

		return send(eventEnd, struct{}{})
	}), nil
}

// TopContainer returns the processes running in a container.
func (s *Server) TopContainer(
	ctx context.Context,
	request openapi.TopContainerRequestObject,
) (openapi.TopContainerResponseObject, error) {
	processes, err := s.docker.TopContainer(ctx, serverFrom(ctx).ID, request.Cid)
	if err != nil {
		return nil, err
	}

	return openapi.TopContainer200JSONResponse{Titles: processes.Titles, Rows: processes.Rows}, nil
}

// checkPublicPorts looks at the ports a new container publishes. A port
// that other machines can reach needs container.publish_ports, on top of
// the permission to create or edit the container. The result is one warning
// for each such port, for the response.
func (s *Server) checkPublicPorts(ctx context.Context, ports []docker.Port) ([]string, error) {
	warnings := []string{}
	public := []string{}

	for _, port := range ports {
		if !port.IsPublicBinding() {
			continue
		}

		name := portName(port)
		public = append(public, name)
		warnings = append(warnings, "Port "+name+" is open to every machine that can reach this server.")
	}

	if len(public) == 0 {
		return warnings, nil
	}

	auditDetail(ctx, "public_ports", public)

	user, _ := currentUser(ctx)

	isAllowed, err := s.access.Can(ctx, subjectOf(user), access.ContainerPublishPorts, serverFrom(ctx).GroupID)
	if err != nil {
		return nil, err
	}

	if !isAllowed {
		return nil, newProblem(http.StatusForbidden, "You are not allowed to open a port to the internet.")
	}

	return warnings, nil
}

// portName writes a publication the way Docker does, such as
// "0.0.0.0:3306->3306/tcp". A host port of 0 is shown as "any".
func portName(port docker.Port) string {
	hostIP := port.HostIP
	if hostIP == "" {
		hostIP = netip.IPv4Unspecified().String()
	}

	hostPort := "any"
	if port.HostPort != 0 {
		hostPort = strconv.Itoa(int(port.HostPort))
	}

	return hostIP + ":" + hostPort + "->" + strconv.Itoa(int(port.ContainerPort)) + "/" + port.Protocol
}

// registryAuth returns the group's login for the registry an image comes
// from. It returns nil when the group has none, which means an anonymous
// pull.
func (s *Server) registryAuth(ctx context.Context, groupID uuid.UUID, imageName string) (*docker.RegistryAuth, error) {
	host, err := docker.RegistryHost(imageName)
	if err != nil {
		// Not a name with a registry in it, such as an image ID. There is
		// no login to look up, and Docker judges the name itself.
		return nil, nil //nolint:nilerr // an unparsable name means "no login", not a failure
	}

	credentials, hasLogin, err := s.fleet.Credentials(ctx, groupID, host)
	if err != nil {
		return nil, err
	}

	if !hasLogin {
		return nil, nil
	}

	return &docker.RegistryAuth{
		Host:     credentials.Host,
		Username: credentials.Username,
		Password: credentials.Password,
	}, nil
}
