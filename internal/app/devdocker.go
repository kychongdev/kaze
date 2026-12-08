package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
)

// Names of the group and the server that stand for this machine's Docker
// daemon when KAZE_DEV_DOCKER_HOST is set.
const (
	devGroupName  = "Local"
	devServerName = "local"
)

// newHub returns the hub that holds the tunnels of the connected agents,
// and a function that releases what it uses besides them.
//
// Servers are reached through their agents. With KAZE_DEV_DOCKER_HOST set,
// the daemon at that address is reached directly as well, as a server named
// "local", which is created when it does not exist.
func (a *App) newHub(ctx context.Context, opts ...hub.Option) (agents *hub.Hub, closeLocal func(), err error) {
	host := a.cfg.DevDockerHost
	if host == "" {
		return hub.New(a.logger, opts...), func() {}, nil
	}

	server, err := a.ensureDevServer(ctx)
	if err != nil {
		return nil, nil, err
	}

	direct, err := docker.NewDirect(host, server.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to development docker host: %w", err)
	}

	// security: config only accepts the setting together with a
	// plain-http localhost address, and this line makes sure nobody runs
	// with it without noticing.
	a.logger.WarnContext(ctx, "development mode: Kaze controls the local Docker daemon directly",
		slog.String("docker_host", host),
		slog.String("server", server.Name),
	)

	a.recordDevFacts(ctx, docker.New(direct), server)

	closeLocal = func() {
		if err := direct.Close(); err != nil {
			a.logger.WarnContext(ctx, "closing development docker connection", slog.Any("error", err))
		}
	}

	return hub.New(a.logger, append(opts, hub.WithLocal(server.ID, direct))...), closeLocal, nil
}

// ensureDevServer returns the server that stands for the local Docker
// daemon, and creates it in a group named "Local" on first use.
func (a *App) ensureDevServer(ctx context.Context) (fleet.Server, error) {
	server, err := a.fleet.ServerByName(ctx, devServerName)
	if err == nil {
		return server, nil
	}

	if !errors.Is(err, fleet.ErrServerNotFound) {
		return fleet.Server{}, fmt.Errorf("looking for the development server: %w", err)
	}

	group, err := a.ensureDevGroup(ctx)
	if err != nil {
		return fleet.Server{}, err
	}

	server, err = a.fleet.RegisterServer(ctx, fleet.RegisterParams{
		GroupID: group.ID,
		Name:    devServerName,
		// In development Kaze runs on the machine whose daemon this is.
		IsKazeHost: true,
	})
	if err != nil {
		return fleet.Server{}, fmt.Errorf("creating the development server: %w", err)
	}

	return server, nil
}

func (a *App) ensureDevGroup(ctx context.Context) (access.Group, error) {
	groups, err := a.access.ListGroups(ctx, access.Scope{All: true})
	if err != nil {
		return access.Group{}, fmt.Errorf("listing groups: %w", err)
	}

	for _, group := range groups {
		if group.Name == devGroupName {
			return group, nil
		}
	}

	group, err := a.access.CreateGroup(ctx, devGroupName, "This machine, for development.")
	if err != nil {
		return access.Group{}, fmt.Errorf("creating the development group: %w", err)
	}

	return group, nil
}

// recordDevFacts stores what the local daemon says about its machine. A
// daemon that is not running is not a reason to refuse to start: the server
// then simply shows as unreachable.
func (a *App) recordDevFacts(ctx context.Context, service *docker.Service, server fleet.Server) {
	facts, err := service.Facts(ctx, server.ID)
	if err != nil {
		a.logger.WarnContext(ctx, "the development docker host did not answer", slog.Any("error", err))

		return
	}

	err = a.fleet.RecordFacts(ctx, server.ID, fleet.Facts{
		Hostname:      facts.Hostname,
		OS:            facts.OS,
		Arch:          facts.Arch,
		Kernel:        facts.Kernel,
		DockerVersion: facts.DockerVersion,
	})
	if err != nil {
		a.logger.WarnContext(ctx, "recording development server facts", slog.Any("error", err))
	}
}
