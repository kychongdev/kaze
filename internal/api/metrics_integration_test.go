//go:build integration

package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
)

func (h *harness) metricsRoute(suffix string) string {
	return "/servers/" + h.server.ID.String() + "/metrics" + suffix
}

// awaitOverview waits until the overview has a sample of the harness's
// server.
func (h *harness) awaitOverview(browser *client) openapi.ServerSample {
	h.t.Helper()

	var found openapi.ServerSample

	require.Eventually(h.t, func() bool {
		var overview openapi.MetricsOverview

		browser.get("/metrics/overview").expect(http.StatusOK).decode(&overview)

		for _, entry := range overview.Servers {
			if entry.ServerId == h.server.ID {
				found = entry

				return true
			}
		}

		return false
	}, waitFor, 50*time.Millisecond, "the server's samples did not arrive")

	return found
}

func TestMetrics_FromTheAgentToTheBrowser(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	// The agent of the test measures the machine the tests run on.
	latest := h.awaitOverview(admin)
	assert.Positive(t, latest.Sample.MemTotal)
	assert.NotEmpty(t, latest.Sample.Disks)
	assert.WithinDuration(t, time.Now(), latest.Sample.At, time.Minute)

	// The live view starts with what Kaze holds, then gets new samples.
	live := admin.stream(http.MethodGet, h.metricsRoute("/live"), nil)
	defer live.close()

	var previous openapi.MetricsSample

	for range 4 {
		event := live.until("sample")[0]

		var sample openapi.MetricsSample

		event.decode(t, &sample)
		assert.True(t, sample.At.After(previous.At), "samples arrive in order, each once")

		previous = sample
	}

	// History is read from what was written.
	require.NoError(t, h.metrics.Flush(t.Context()))

	var history openapi.MetricsHistory

	admin.get(h.metricsRoute("")).expect(http.StatusOK).decode(&history)
	assert.Equal(t, openapi.MetricsHistoryResolution("raw"), history.Resolution)
	assert.NotEmpty(t, history.Host)
	assert.NotEmpty(t, history.Disks)
	assert.Equal(t, time.Hour, history.To.Sub(history.From), "the last hour, without a range")

	// A week is read from the hours, after the rollup.
	require.NoError(t, h.metrics.Rollup(t.Context(), time.Now()))

	week := url.Values{
		"from": {time.Now().Add(-7 * 24 * time.Hour).Format(time.RFC3339)},
		"to":   {time.Now().Add(time.Hour).Format(time.RFC3339)},
	}

	admin.get(h.metricsRoute("?" + week.Encode())).expect(http.StatusOK).decode(&history)
	assert.Equal(t, openapi.MetricsHistoryResolution("hour"), history.Resolution)
	require.NotEmpty(t, history.Host)
	assert.GreaterOrEqual(t, history.Host[0].CpuPercentMax, history.Host[0].CpuPercent)
}

func TestMetrics_BadRange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	now := time.Now()

	for _, span := range [][2]time.Time{
		{now, now.Add(-time.Hour)},
		{now.Add(-500 * 24 * time.Hour), now},
	} {
		query := url.Values{"from": {span[0].Format(time.RFC3339)}, "to": {span[1].Format(time.RFC3339)}}
		detail := admin.get(h.metricsRoute("?" + query.Encode())).problem(http.StatusBadRequest)
		assert.Contains(t, detail, "time range")
	}

	admin.get(h.metricsRoute("?from=yesterday")).problem(http.StatusBadRequest)
}

func TestMetrics_Access(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	h.awaitOverview(admin)

	// Seeing a server is not seeing its metrics.
	_, onlyServers := h.member(admin, "servers@example.com", "server.view")
	onlyServers.get(h.metricsRoute("")).problem(http.StatusForbidden)
	onlyServers.get(h.metricsRoute("/live")).problem(http.StatusForbidden)
	onlyServers.get("/metrics/overview").problem(http.StatusForbidden)

	_, viewer := h.member(admin, "metrics@example.com", "metrics.view")
	viewer.get(h.metricsRoute("")).expect(http.StatusOK)
	h.awaitOverview(viewer)

	// Metrics in another group show nothing of this one.
	var other openapi.Group

	admin.post("/groups", map[string]any{"name": "Elsewhere"}).expect(http.StatusCreated).decode(&other)

	elsewhere := h.createUser(admin, "elsewhere@example.com", false)
	h.setAccess(admin, elsewhere, []grant{{groupID: other.Id, permission: "metrics.view"}})
	outsider := h.login(elsewhere)

	outsider.get(h.metricsRoute("")).problem(http.StatusNotFound)

	var overview openapi.MetricsOverview

	outsider.get("/metrics/overview").expect(http.StatusOK).decode(&overview)
	assert.Empty(t, overview.Servers)
}
