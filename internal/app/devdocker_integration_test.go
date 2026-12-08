//go:build integration

package app

import (
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/testdocker"
)

// newDevApp builds an App that is set up to control the Docker daemon at
// host directly, and collects what it logs.
func newDevApp(t *testing.T, databaseURL, host string) (*App, *logBuffer) {
	t.Helper()

	cfg := testConfig(t, databaseURL)
	cfg.DevDockerHost = host

	logs := &logBuffer{}

	application, err := New(t.Context(), cfg, slog.New(slog.NewJSONHandler(logs, nil)))
	require.NoError(t, err)
	t.Cleanup(application.Close)

	return application, logs
}

func TestApp_Hub_NoDevelopmentServer(t *testing.T) {
	t.Parallel()

	application := newTestApp(t)

	agents, closeLocal, err := application.newHub(t.Context())
	require.NoError(t, err)
	t.Cleanup(closeLocal)
	t.Cleanup(agents.Close)

	// Without the development setting no server is made up, and none can
	// be reached until its agent connects.
	_, err = application.fleet.ServerByName(t.Context(), devServerName)
	require.ErrorIs(t, err, fleet.ErrServerNotFound)

	_, err = agents.Client(t.Context(), uuid.New())
	require.ErrorIs(t, err, docker.ErrOffline)
}

func TestApp_Hub_Development(t *testing.T) {
	t.Parallel()

	// Never the Docker daemon of the machine the tests run on: a daemon of
	// its own, inside a container.
	daemon, err := testdocker.Start(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, daemon.Stop()) })

	databaseURL := database.NewDatabase(t)
	application, logs := newDevApp(t, databaseURL, daemon.Host())
	ctx := t.Context()

	agents, closeLocal, err := application.newHub(ctx)
	require.NoError(t, err)
	t.Cleanup(closeLocal)
	t.Cleanup(agents.Close)

	// The daemon shows up as a server named "local", with what it said
	// about its machine.
	server, err := application.fleet.ServerByName(ctx, devServerName)
	require.NoError(t, err)
	assert.True(t, server.IsKazeHost)
	assert.NotEmpty(t, server.DockerVersion)
	assert.NotEmpty(t, server.Arch)
	assert.NotNil(t, server.LastSeenAt)
	assert.Equal(t, hub.StatusOnline, agents.Status(server.ID), "the development server needs no agent")
	assert.Equal(t, hub.StatusOffline, agents.Status(uuid.New()))

	group, err := application.access.GetGroup(ctx, server.GroupID)
	require.NoError(t, err)
	assert.Equal(t, devGroupName, group.Name)

	version, err := docker.New(agents).Facts(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, server.DockerVersion, version.DockerVersion)

	// Only that one server is reached directly.
	_, err = docker.New(agents).Facts(ctx, uuid.New())
	require.ErrorIs(t, err, docker.ErrOffline)

	// Running with this setting must be impossible to overlook.
	assert.Contains(t, logs.String(), "development mode")
	assert.Contains(t, logs.String(), `"level":"WARN"`)

	// A second start finds the same server again.
	again, _ := newDevApp(t, databaseURL, daemon.Host())

	secondHub, closeAgain, err := again.newHub(ctx)
	require.NoError(t, err)
	closeAgain()
	secondHub.Close()

	servers, err := again.fleet.ListServers(ctx, access.Scope{All: true})
	require.NoError(t, err)
	require.Len(t, servers, 1)
	assert.Equal(t, server.ID, servers[0].ID)
}

func TestApp_Hub_DevelopmentDaemonNotRunning(t *testing.T) {
	t.Parallel()

	// Port 1 on this machine: nothing listens there.
	application, logs := newDevApp(t, database.NewDatabase(t), "tcp://127.0.0.1:1")

	agents, closeLocal, err := application.newHub(t.Context())
	require.NoError(t, err, "a Docker daemon that is not running must not keep Kaze from starting")
	t.Cleanup(closeLocal)
	t.Cleanup(agents.Close)

	server, err := application.fleet.ServerByName(t.Context(), devServerName)
	require.NoError(t, err)
	assert.Nil(t, server.LastSeenAt)
	assert.Contains(t, logs.String(), "did not answer")

	_, err = docker.New(agents).Facts(context.WithoutCancel(t.Context()), server.ID)
	require.Error(t, err)
}
