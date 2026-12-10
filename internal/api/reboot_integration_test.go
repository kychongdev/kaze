//go:build integration

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
)

func TestReboot(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	serverRoute := "/servers/" + h.agentConfig.ServerID.String()

	var server openapi.Server

	admin.get(serverRoute).expect(http.StatusOK).decode(&server)
	assert.True(t, server.CanReboot, "a connected agent of this version can reboot")

	// The permission is terminal.open: whoever may open a shell there
	// could reboot it from there.
	_, viewer := h.member(admin, "viewer@example.com", "server.view", "server.upgrade_agent")
	viewer.post(serverRoute+"/reboot", nil).problem(http.StatusForbidden)
	assert.NoFileExists(t, h.rebooted)

	_, operator := h.member(admin, "ops@example.com", "server.view", "terminal.open")
	operator.post(serverRoute+"/reboot", nil).expect(http.StatusNoContent)
	assert.FileExists(t, h.rebooted, "the agent ran its reboot command")

	entry := h.awaitAudit(admin, "server.reboot", openapi.Ok)
	assert.Equal(t, server.Name, entry.Detail["name"])

	// The server is going down, as far as the agent knows: a second
	// reboot is refused in its words.
	problem := operator.post(serverRoute+"/reboot", nil).problem(http.StatusConflict)
	assert.Contains(t, problem, "rebooting")

	// The server comes back: its agent connects anew, which the dashboard
	// tells by connected_since.
	require.NotNil(t, server.ConnectedSince)
	h.stopAgent()
	h.awaitStatus(h.agentConfig.ServerID, hub.StatusOffline)

	var down openapi.Server

	admin.get(serverRoute).expect(http.StatusOK).decode(&down)
	assert.Nil(t, down.ConnectedSince)
	assert.False(t, down.CanReboot)

	h.startAgent(h.agentConfig)
	h.awaitStatus(h.agentConfig.ServerID, hub.StatusOnline)

	var back openapi.Server

	admin.get(serverRoute).expect(http.StatusOK).decode(&back)
	require.NotNil(t, back.ConnectedSince)
	assert.True(t, back.ConnectedSince.After(*server.ConnectedSince))
}

func TestReboot_NotKazesOwnServer(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	token, err := h.fleet.NewEnrollmentToken(t.Context(), fleet.TokenParams{
		GroupID: h.group.ID, ServerName: "kaze-host", IsKazeHost: true,
	})
	require.NoError(t, err)

	cfg := h.enrollWith(token.Token, false)
	h.startAgent(cfg)
	h.awaitStatus(cfg.ServerID, hub.StatusOnline)

	serverRoute := "/servers/" + cfg.ServerID.String()

	var server openapi.Server

	admin.get(serverRoute).expect(http.StatusOK).decode(&server)
	assert.True(t, server.IsKazeHost)
	assert.False(t, server.CanReboot)

	problem := admin.post(serverRoute+"/reboot", nil).problem(http.StatusConflict)
	assert.Contains(t, problem, "Kaze runs on this server")
	assert.NoFileExists(t, h.rebooted)
}
