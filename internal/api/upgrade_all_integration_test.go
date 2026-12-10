//go:build integration

package api

import (
	"context"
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

// upgradeAll runs "Upgrade all" and answers what it said of each server,
// by name, and the totals.
func upgradeAll(t *testing.T, browser *client) (map[string][]openapi.AgentUpgradeProgress, openapi.AgentUpgradeTotals) {
	t.Helper()

	stream := browser.stream(http.MethodPost, "/agents/upgrade", nil)
	events := stream.until(eventDone)
	stream.requireEnd()

	told := map[string][]openapi.AgentUpgradeProgress{}

	for _, event := range events[:len(events)-1] {
		require.Equal(t, eventServer, event.name)

		var progress openapi.AgentUpgradeProgress

		event.decode(t, &progress)
		told[progress.ServerName] = append(told[progress.ServerName], progress)
	}

	var totals openapi.AgentUpgradeTotals

	events[len(events)-1].decode(t, &totals)

	return told, totals
}

func statuses(progress []openapi.AgentUpgradeProgress) []openapi.AgentUpgradeProgressStatus {
	var list []openapi.AgentUpgradeProgressStatus
	for _, p := range progress {
		list = append(list, p.Status)
	}

	return list
}

func TestUpgradeAllAgents(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	// The local server's agent is gone: it can only be repaired over SSH.
	h.stopAgent()
	h.awaitStatus(h.server.ID, hub.StatusOffline)

	// An agent whose binary is a stand-in, so the test can see it replaced.
	cfg := h.enrollServer("upgraded")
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

	// Someone who may not upgrade agents cannot upgrade them all.
	_, viewer := h.member(admin, "viewer@example.com", "server.view")
	viewer.post("/agents/upgrade", nil).problem(http.StatusForbidden)

	// Kaze has no binary to hand out: the upgrade fails and says why.
	told, totals := upgradeAll(t, admin)
	assert.Equal(t, openapi.AgentUpgradeTotals{Failed: 1, Unreachable: 1}, totals)
	assert.Equal(t, []openapi.AgentUpgradeProgressStatus{openapi.Upgrading, openapi.Failed}, statuses(told["upgraded"]))
	require.NotNil(t, told["upgraded"][1].Detail)
	assert.Contains(t, *told["upgraded"][1].Detail, "KAZE_AGENT_DIR")
	assert.Equal(t, "test", told["upgraded"][1].FromVersion)
	assert.Equal(t, []openapi.AgentUpgradeProgressStatus{openapi.Unreachable}, statuses(told["local"]))
	assert.Equal(t, fakeBinary("test"), readFile(t, executable))

	// With the binary in place, the online agent is upgraded.
	require.NoError(t, os.WriteFile(
		filepath.Join(h.agentDir, "kaze-"+runtime.GOOS+"-"+runtime.GOARCH), fakeBinary(harnessVersion), 0o600))

	told, totals = upgradeAll(t, admin)
	assert.Equal(t, openapi.AgentUpgradeTotals{Upgraded: 1, Unreachable: 1}, totals)
	assert.Equal(t, []openapi.AgentUpgradeProgressStatus{openapi.Upgrading, openapi.Upgraded}, statuses(told["upgraded"]))

	select {
	case err := <-ended:
		require.ErrorIs(t, err, agent.ErrRestart)
	case <-t.Context().Done():
		t.Fatal("the agent did not stop to restart")
	}

	assert.Equal(t, fakeBinary(harnessVersion), readFile(t, executable))

	entry := h.awaitAudit(admin, "server.upgrade_all_agents", openapi.Ok)
	assert.Equal(t, harnessVersion, entry.Detail["version"])
}
