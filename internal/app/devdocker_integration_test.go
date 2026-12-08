//go:build integration

package app

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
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

func TestApp_DockerConnector_Off(t *testing.T) {
	t.Parallel()

	application := newTestApp(t)

	connector, closeConnector, err := application.dockerConnector(t.Context())
	require.NoError(t, err)
	closeConnector()

	// Without the development setting no server can be reached, and none
	// is made up.
	assert.Equal(t, docker.Offline{}, connector)

	_, err = application.fleet.ServerByName(t.Context(), devServerName)
	require.ErrorIs(t, err, fleet.ErrServerNotFound)
}

func TestApp_DockerConnector_Development(t *testing.T) {
	t.Parallel()

	// Never the Docker daemon of the machine the tests run on: a daemon of
	// its own, inside a container.
	daemon, err := testdocker.Start(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, daemon.Stop()) })

	databaseURL := database.NewDatabase(t)
	application, logs := newDevApp(t, databaseURL, daemon.Host())
	ctx := t.Context()

	connector, closeConnector, err := application.dockerConnector(ctx)
	require.NoError(t, err)
	t.Cleanup(closeConnector)

	// The daemon shows up as a server named "local", with what it said
	// about its machine.
	server, err := application.fleet.ServerByName(ctx, devServerName)
	require.NoError(t, err)
	assert.True(t, server.IsKazeHost)
	assert.NotEmpty(t, server.DockerVersion)
	assert.NotEmpty(t, server.Arch)
	assert.NotNil(t, server.LastSeenAt)

	group, err := application.access.GetGroup(ctx, server.GroupID)
	require.NoError(t, err)
	assert.Equal(t, devGroupName, group.Name)

	version, err := docker.New(connector).Facts(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, server.DockerVersion, version.DockerVersion)

	// Running with this setting must be impossible to overlook.
	assert.Contains(t, logs.String(), "development mode")
	assert.Contains(t, logs.String(), `"level":"WARN"`)

	// A second start finds the same server again.
	again, _ := newDevApp(t, databaseURL, daemon.Host())

	_, closeAgain, err := again.dockerConnector(ctx)
	require.NoError(t, err)
	closeAgain()

	servers, err := again.fleet.ListServers(ctx, access.Scope{All: true})
	require.NoError(t, err)
	require.Len(t, servers, 1)
	assert.Equal(t, server.ID, servers[0].ID)
}

func TestApp_DockerConnector_DaemonNotRunning(t *testing.T) {
	t.Parallel()

	// Port 1 on this machine: nothing listens there.
	application, logs := newDevApp(t, database.NewDatabase(t), "tcp://127.0.0.1:1")

	connector, closeConnector, err := application.dockerConnector(t.Context())
	require.NoError(t, err, "a Docker daemon that is not running must not keep Kaze from starting")
	t.Cleanup(closeConnector)

	server, err := application.fleet.ServerByName(t.Context(), devServerName)
	require.NoError(t, err)
	assert.Nil(t, server.LastSeenAt)
	assert.Contains(t, logs.String(), "did not answer")

	_, err = docker.New(connector).Facts(context.WithoutCancel(t.Context()), server.ID)
	require.Error(t, err)
}
