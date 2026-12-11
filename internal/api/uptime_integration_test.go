//go:build integration

package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
)

func (h *harness) siteCheck(name string, extra map[string]any) map[string]any {
	body := map[string]any{
		"group_id":   h.group.ID,
		"name":       name,
		"kind":       "http",
		"url":        "https://shop.example.com/health?token=secret",
		"is_enabled": false,
	}

	maps.Copy(body, extra)

	return body
}

func TestUptime_Checks(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var created openapi.UptimeCheck

	admin.post("/uptime-checks", h.siteCheck("Shop", nil)).expect(http.StatusCreated).decode(&created)
	assert.Equal(t, "Shop", created.Name)
	assert.Equal(t, "GET", string(*created.Method))
	assert.Equal(t, 200, *created.StatusMin)
	assert.Equal(t, 399, *created.StatusMax)
	assert.Equal(t, 60, created.IntervalSeconds)
	assert.Equal(t, 10, created.TimeoutSeconds)
	assert.Equal(t, 2, created.FailuresToDown)
	assert.Nil(t, created.State)
	assert.True(t, created.CanManage)

	var tcp openapi.UptimeCheck

	admin.post("/uptime-checks", map[string]any{
		"group_id": h.group.ID, "name": "Database", "kind": "tcp", "host": "db.internal", "port": 5432,
		"interval_seconds": 30, "is_enabled": false,
	}).expect(http.StatusCreated).decode(&tcp)
	assert.Equal(t, "db.internal:5432", tcp.Target)
	assert.Nil(t, tcp.Url)

	detail := admin.post("/uptime-checks", h.siteCheck("Bad", map[string]any{"url": "ftp://x"})).problem(http.StatusBadRequest)
	assert.Contains(t, detail, "https://")

	var listed []openapi.UptimeCheck

	admin.get("/uptime-checks").expect(http.StatusOK).decode(&listed)
	require.Len(t, listed, 2)
	assert.Equal(t, "Database", listed[0].Name)

	var updated openapi.UptimeCheck

	admin.put("/uptime-checks/"+created.Id.String(), h.siteCheck("Shop front", map[string]any{
		"method": "HEAD", "status_min": 200, "status_max": 299, "updated_at": created.UpdatedAt,
	})).expect(http.StatusOK).decode(&updated)
	assert.Equal(t, "Shop front", updated.Name)
	assert.Equal(t, "HEAD", string(*updated.Method))

	// A form opened before that save is refused, not saved over it.
	detail = admin.put("/uptime-checks/"+created.Id.String(), h.siteCheck("Stale", map[string]any{
		"updated_at": created.UpdatedAt,
	})).problem(http.StatusConflict)
	assert.Contains(t, detail, "changed this check")
	admin.put("/uptime-checks/"+created.Id.String(), h.siteCheck("Shop front", nil)).
		problem(http.StatusBadRequest)

	// The scheme counts in any case, as in a browser.
	admin.post("/uptime-checks", h.siteCheck("Capitals", map[string]any{"url": "HTTPS://shop.example"})).
		expect(http.StatusCreated)

	var shown openapi.UptimeCheckDetail

	admin.get("/uptime-checks/" + created.Id.String()).expect(http.StatusOK).decode(&shown)
	assert.Equal(t, "Shop front", shown.Check.Name)
	assert.Empty(t, shown.Outages)
	assert.Empty(t, shown.Failures)

	var history []openapi.UptimePoint

	admin.get("/uptime-checks/" + created.Id.String() + "/history?period=month").expect(http.StatusOK).decode(&history)
	assert.Empty(t, history)

	// A rule can watch the check.
	admin.post("/alert-rules", map[string]any{
		"name": "Shop down", "kind": "check_down", "check_id": created.Id,
		"duration_seconds": 0, "is_enabled": true, "channel_ids": []string{},
	}).expect(http.StatusCreated)

	// The audit log keeps the host, not the token in the address.
	var entries []openapi.AuditEntry

	admin.get("/audit?action=uptime_check.create").expect(http.StatusOK).decode(&entries)
	require.NotEmpty(t, entries)

	for _, entry := range entries {
		encoded, err := json.Marshal(entry.Detail)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), "secret", "the audit log keeps no address, which may hold a token")
	}

	admin.delete("/uptime-checks/" + created.Id.String()).expect(http.StatusNoContent)
	admin.get("/uptime-checks/" + created.Id.String()).problem(http.StatusNotFound)

	// A group with checks cannot be deleted.
	admin.delete("/groups/" + h.group.ID.String()).problem(http.StatusConflict)
}

func TestUptime_Access(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var otherGroup openapi.Group

	admin.post("/groups", map[string]any{"name": "other"}).expect(http.StatusCreated).decode(&otherGroup)

	var theirs openapi.UptimeCheck

	admin.post("/uptime-checks", h.siteCheck("Theirs", map[string]any{"group_id": otherGroup.Id})).
		expect(http.StatusCreated).decode(&theirs)

	var ours openapi.UptimeCheck

	admin.post("/uptime-checks", h.siteCheck("Ours", nil)).expect(http.StatusCreated).decode(&ours)

	// check.view for the group: its checks only, read-only.
	_, viewer := h.member(admin, "viewer@example.com", "server.view", "check.view")

	var listed []openapi.UptimeCheck

	viewer.get("/uptime-checks").expect(http.StatusOK).decode(&listed)
	require.Len(t, listed, 1)
	assert.Equal(t, ours.Id, listed[0].Id)
	assert.False(t, listed[0].CanManage)

	viewer.get("/uptime-checks/" + theirs.Id.String()).problem(http.StatusNotFound)
	viewer.get("/uptime-checks/" + theirs.Id.String() + "/history").problem(http.StatusNotFound)
	viewer.post("/uptime-checks", h.siteCheck("New", nil)).problem(http.StatusForbidden)
	viewer.delete("/uptime-checks/" + ours.Id.String()).problem(http.StatusForbidden)

	// check.manage for the group: its checks, and not moved elsewhere.
	_, manager := h.member(admin, "manager@example.com", "server.view", "check.view", "check.manage")

	manager.post("/uptime-checks", h.siteCheck("New", nil)).expect(http.StatusCreated)
	manager.post("/uptime-checks", h.siteCheck("Elsewhere", map[string]any{"group_id": otherGroup.Id})).
		problem(http.StatusForbidden)
	manager.put("/uptime-checks/"+ours.Id.String(), h.siteCheck("Moved", map[string]any{
		"group_id": otherGroup.Id, "updated_at": ours.UpdatedAt,
	})).
		problem(http.StatusForbidden)
	manager.delete("/uptime-checks/" + theirs.Id.String()).problem(http.StatusNotFound)
	manager.delete("/uptime-checks/" + ours.Id.String()).expect(http.StatusNoContent)

	// Alert rules about a check follow the check's group.
	_, alerter := h.member(admin, "alerter@example.com", "server.view", "alert.view", "alert.manage")

	alerter.post("/alert-rules", map[string]any{
		"name": "Theirs down", "kind": "check_down", "check_id": theirs.Id,
		"duration_seconds": 0, "is_enabled": true, "channel_ids": []string{},
	}).problem(http.StatusForbidden)

	// Without check.view: nothing.
	_, other := h.member(admin, "other@example.com", "server.view")
	other.get("/uptime-checks").problem(http.StatusForbidden)
}
