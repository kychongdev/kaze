//go:build integration

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/cleanup"
)

// safePlan is a plan for the harness's group that finds nothing to remove:
// the tests of this package share one Docker daemon, and the docker
// package's own tests are where things are removed.
func (h *harness) safePlan(name string) map[string]any {
	return map[string]any{
		"name":             name,
		"group_id":         h.group.ID,
		"frequency":        "weekly",
		"weekday":          0,
		"minute_of_day":    3 * 60,
		"container_days":   3650,
		"image_days":       3650,
		"all_images":       true,
		"build_cache_days": 3650,
		"networks":         false,
		"is_enabled":       true,
		"channel_ids":      []any{},
	}
}

func (h *harness) awaitCleanupRun(admin *client, planID string, trigger openapi.CleanupRunTrigger) openapi.CleanupRun {
	h.t.Helper()

	var found openapi.CleanupRun

	require.Eventually(h.t, func() bool {
		var runs []openapi.CleanupRun

		admin.get("/cleanup-runs?plan_id=" + planID).expect(http.StatusOK).decode(&runs)

		for _, run := range runs {
			if run.Trigger == trigger && run.EndedAt != nil {
				found = run

				return true
			}
		}

		return false
	}, waitFor, waitCheck, "no %s run of plan %s ended", trigger, planID)

	return found
}

func TestCleanup_Plans(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	// Nothing to remove is refused.
	empty := h.safePlan("nothing")
	delete(empty, "container_days")
	delete(empty, "image_days")
	delete(empty, "build_cache_days")
	admin.post("/cleanup-plans", empty).problem(http.StatusBadRequest)

	var plan openapi.CleanupPlan

	admin.post("/cleanup-plans", h.safePlan("Weekly")).expect(http.StatusCreated).decode(&plan)
	assert.True(t, plan.CanManage)
	assert.Equal(t, time.Sunday, plan.NextRunAt.UTC().Weekday())
	assert.Equal(t, 3, plan.NextRunAt.UTC().Hour())

	var listed openapi.CleanupPlans

	admin.get("/cleanup-plans").expect(http.StatusOK).decode(&listed)
	assert.Equal(t, "UTC", listed.TimeZone)
	require.Len(t, listed.Plans, 1)

	// The preview looks at the one server of the group.
	var previews []openapi.CleanupPreview

	admin.post("/cleanup-plans/"+plan.Id.String()+"/preview", nil).expect(http.StatusOK).decode(&previews)
	require.Len(t, previews, 1)
	assert.Equal(t, h.server.ID, previews[0].ServerId)
	assert.Nil(t, previews[0].Error)
	assert.Empty(t, previews[0].Images)

	// Clean up now: the run goes through the agent and is written down.
	var queued []openapi.CleanupRun

	admin.post("/cleanup-plans/"+plan.Id.String()+"/run", nil).expect(http.StatusAccepted).decode(&queued)
	require.Len(t, queued, 1)

	run := h.awaitCleanupRun(admin, plan.Id.String(), openapi.CleanupRunTriggerManual)
	assert.Nil(t, run.Error)
	assert.Empty(t, run.Failures)
	assert.Equal(t, "local", run.ServerName)

	entry := h.awaitAudit(admin, cleanup.AuditAction, openapi.Ok)
	assert.Equal(t, "cleanup_plan:"+plan.Id.String(), entry.Target)
	assert.Equal(t, "Weekly", entry.Detail["plan"])
	h.awaitAudit(admin, "cleanup_plan.run", openapi.Ok)

	// The schedule: a daily plan a few minutes from now runs once the
	// time has come.
	now := h.clock.Now().UTC()
	daily := h.safePlan("Daily")
	daily["frequency"] = "daily"
	delete(daily, "weekday")
	daily["minute_of_day"] = (now.Hour()*60 + now.Minute() + 5) % (24 * 60)

	var scheduled openapi.CleanupPlan

	admin.post("/cleanup-plans", daily).expect(http.StatusCreated).decode(&scheduled)
	h.clock.Advance(10 * time.Minute)

	h.awaitCleanupRun(admin, scheduled.Id.String(), openapi.CleanupRunTriggerSchedule)

	admin.get("/cleanup-plans").expect(http.StatusOK).decode(&listed)

	for _, listedPlan := range listed.Plans {
		if listedPlan.Id == scheduled.Id {
			assert.True(t, listedPlan.NextRunAt.After(h.clock.Now()), "moved on to its next time")
		}
	}

	// A deleted plan's runs stay.
	admin.delete("/cleanup-plans/" + plan.Id.String()).expect(http.StatusNoContent)
	admin.get("/cleanup-plans").expect(http.StatusOK).decode(&listed)
	assert.Len(t, listed.Plans, 1)

	var runs []openapi.CleanupRun

	admin.get("/cleanup-runs").expect(http.StatusOK).decode(&runs)
	assert.Len(t, runs, 2)
}

func TestCleanup_Access(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var everywhere openapi.CleanupPlan

	all := h.safePlan("Everywhere")
	delete(all, "group_id")
	admin.post("/cleanup-plans", all).expect(http.StatusCreated).decode(&everywhere)

	// system.prune for the group: plans for the group, not for every
	// server.
	_, pruner := h.member(admin, "pruner@example.com", "server.view", "system.prune")

	var own openapi.CleanupPlan

	pruner.post("/cleanup-plans", h.safePlan("Mine")).expect(http.StatusCreated).decode(&own)
	pruner.post("/cleanup-plans", all).problem(http.StatusForbidden)

	var listed openapi.CleanupPlans

	pruner.get("/cleanup-plans").expect(http.StatusOK).decode(&listed)
	require.Len(t, listed.Plans, 2, "a plan for every server is no secret")

	for _, plan := range listed.Plans {
		assert.Equal(t, plan.Id == own.Id, plan.CanManage)
	}

	pruner.put("/cleanup-plans/"+everywhere.Id.String(), all).problem(http.StatusForbidden)
	pruner.post("/cleanup-plans/"+everywhere.Id.String()+"/run", nil).problem(http.StatusForbidden)
	pruner.delete("/cleanup-plans/" + everywhere.Id.String()).problem(http.StatusForbidden)

	// Moving a plan to every server needs every group.
	pruner.put("/cleanup-plans/"+own.Id.String(), all).problem(http.StatusForbidden)

	// Without system.prune: nothing.
	_, viewer := h.member(admin, "viewer@example.com", "server.view", "image.remove")
	viewer.get("/cleanup-plans").problem(http.StatusForbidden)
	viewer.get("/cleanup-runs").problem(http.StatusForbidden)
	viewer.post("/cleanup-plans", h.safePlan("No")).problem(http.StatusForbidden)
}
