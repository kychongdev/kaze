//go:build integration

package api

import (
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/agent"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/hub"
)

// fakeBinary is a script that answers `version` the way kaze does.
func fakeBinary(version string) []byte {
	return []byte("#!/bin/sh\nprintf 'kaze %s\\ncommit test\\n' '" + version + "'\n")
}

func TestUpgradeAgent(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	cfg := h.enrollServer("upgraded")

	// The agent's own binary is a stand-in, so the test can see it replaced.
	executable := filepath.Join(t.TempDir(), "kaze")
	require.NoError(t, os.WriteFile(executable, fakeBinary("test"), 0o755)) // #nosec G306 -- it must run

	runner, err := agent.New(cfg, "test", h.logger,
		agent.WithBackoff(agentMinBackoff, agentMaxBackoff),
		agent.WithExecutable(executable),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)

	ended := make(chan error, 1)

	go func() { ended <- runner.Run(ctx) }()

	h.awaitStatus(cfg.ServerID, hub.StatusOnline)

	route := "/servers/" + cfg.ServerID.String() + "/upgrade-agent"
	ownBinary := filepath.Join(h.agentDir, "kaze-"+runtime.GOOS+"-"+runtime.GOARCH)

	// Kaze has nothing to hand out yet.
	detail := admin.post(route, nil).problem(http.StatusConflict)
	assert.Contains(t, detail, "KAZE_AGENT_DIR")

	// Only a binary for another platform: the agent says so.
	other := filepath.Join(h.agentDir, "kaze-plan9-mips")
	require.NoError(t, os.WriteFile(other, fakeBinary(harnessVersion), 0o600))

	detail = admin.post(route, nil).problem(http.StatusConflict)
	assert.Contains(t, detail, "no agent binary for "+runtime.GOOS+"/"+runtime.GOARCH)

	// A binary that is not the version Kaze names never replaces the agent.
	require.NoError(t, os.WriteFile(ownBinary, fakeBinary("8.0.0"), 0o600))

	detail = admin.post(route, nil).problem(http.StatusBadGateway)
	assert.Contains(t, detail, "is not version "+harnessVersion)
	assert.Equal(t, fakeBinary("test"), readFile(t, executable), "the agent's binary is untouched")

	// The download needs an agent's credential.
	h.newClient().get("/agent/binary?os=" + runtime.GOOS + "&arch=" + runtime.GOARCH).problem(http.StatusUnauthorized)

	// Someone who may see the server but not upgrade its agent cannot.
	_, viewer := h.member(admin, "viewer@example.com", "server.view")
	viewer.post(route, nil).problem(http.StatusForbidden)

	// The right binary: the agent puts it in place and restarts.
	require.NoError(t, os.WriteFile(ownBinary, fakeBinary(harnessVersion), 0o600))

	var upgraded openapi.AgentUpgrade

	admin.post(route, nil).expect(http.StatusOK).decode(&upgraded)
	assert.Equal(t, openapi.AgentUpgrade{FromVersion: "test", Version: harnessVersion}, upgraded)

	select {
	case err := <-ended:
		require.ErrorIs(t, err, agent.ErrRestart)
	case <-t.Context().Done():
		t.Fatal("the agent did not stop to restart")
	}

	assert.Equal(t, fakeBinary(harnessVersion), readFile(t, executable))

	info, err := os.Stat(executable)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())

	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(executable), ".kaze-upgrade-*"))
	require.NoError(t, err)
	assert.Empty(t, leftovers)

	var entries []openapi.AuditEntry

	admin.get("/audit?action=server.upgrade_agent").expect(http.StatusOK).decode(&entries)
	require.NotEmpty(t, entries)
	assert.Equal(t, "ok", string(entries[0].Result))

	// The dashboard learns the version agents are upgraded to.
	var me openapi.Me

	admin.get("/auth/me").expect(http.StatusOK).decode(&me)
	assert.Equal(t, harnessVersion, me.KazeVersion)
}

func TestUpgradeAgent_Offline(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	cfg := h.enrollServer("asleep")

	require.NoError(t, os.WriteFile(
		filepath.Join(h.agentDir, "kaze-"+runtime.GOOS+"-"+runtime.GOARCH), fakeBinary(harnessVersion), 0o600))

	admin.post("/servers/"+cfg.ServerID.String()+"/upgrade-agent", nil).problem(http.StatusServiceUnavailable)
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()

	content, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	require.NoError(t, err)

	return content
}
