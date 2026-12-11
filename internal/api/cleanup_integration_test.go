//go:build integration

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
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
	var preview openapi.CleanupPreviews

	admin.post("/cleanup-plans/"+plan.Id.String()+"/preview", nil).expect(http.StatusOK).decode(&preview)
	require.Len(t, preview.Servers, 1)
	assert.Equal(t, h.server.ID, preview.Servers[0].ServerId)
	assert.Nil(t, preview.Servers[0].Error)
	assert.Empty(t, preview.Servers[0].Images)
	assert.True(t, preview.PlanUpdatedAt.Equal(plan.UpdatedAt))

	// Clean up now: the run goes through the agent and is written down.
	var queued openapi.CleanupRunsStarted

	admin.post("/cleanup-plans/"+plan.Id.String()+"/run", map[string]any{
		"plan_updated_at": preview.PlanUpdatedAt,
		"server_ids":      []any{h.server.ID},
	}).expect(http.StatusAccepted).decode(&queued)
	require.Len(t, queued.Runs, 1)
	assert.Empty(t, queued.LeftOut)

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

	all["updated_at"] = everywhere.UpdatedAt
	pruner.put("/cleanup-plans/"+everywhere.Id.String(), all).problem(http.StatusForbidden)
	pruner.post("/cleanup-plans/"+everywhere.Id.String()+"/run", map[string]any{
		"plan_updated_at": everywhere.UpdatedAt,
		"server_ids":      []any{h.server.ID},
	}).problem(http.StatusForbidden)
	pruner.delete("/cleanup-plans/" + everywhere.Id.String()).problem(http.StatusForbidden)

	// Moving a plan to every server needs every group.
	all["updated_at"] = own.UpdatedAt
	pruner.put("/cleanup-plans/"+own.Id.String(), all).problem(http.StatusForbidden)

	// Without system.prune: nothing.
	_, viewer := h.member(admin, "viewer@example.com", "server.view", "image.remove")
	viewer.get("/cleanup-plans").problem(http.StatusForbidden)
	viewer.get("/cleanup-runs").problem(http.StatusForbidden)
	viewer.post("/cleanup-plans", h.safePlan("No")).problem(http.StatusForbidden)
}

func TestCleanup_RunNowFollowsThePreview(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	// A second server of the group, whose agent never connects.
	offline := h.enrollServer("offline")

	var plan openapi.CleanupPlan

	admin.post("/cleanup-plans", h.safePlan("Now")).expect(http.StatusCreated).decode(&plan)

	var preview openapi.CleanupPreviews

	admin.post("/cleanup-plans/"+plan.Id.String()+"/preview", nil).expect(http.StatusOK).decode(&preview)
	require.Len(t, preview.Servers, 2)

	// Someone changes the plan after the preview: the preview no longer
	// says what the run would remove.
	changed := h.safePlan("Now, changed")
	changed["updated_at"] = plan.UpdatedAt
	admin.put("/cleanup-plans/"+plan.Id.String(), changed).expect(http.StatusOK).decode(&plan)

	run := func(updatedAt time.Time, serverIDs ...any) *response {
		return admin.post("/cleanup-plans/"+plan.Id.String()+"/run", map[string]any{
			"plan_updated_at": updatedAt,
			"server_ids":      serverIDs,
		})
	}

	detail := run(preview.PlanUpdatedAt, h.server.ID).problem(http.StatusConflict)
	assert.Contains(t, detail, "Look at the preview again")

	// An edit made from the old form is refused too.
	stale := h.safePlan("Now, from an old form")
	stale["updated_at"] = preview.PlanUpdatedAt
	admin.put("/cleanup-plans/"+plan.Id.String(), stale).problem(http.StatusConflict)

	// A run goes only to the servers named that are online. While another
	// job runs on the server, the run waits for it.
	done, isStarted := h.jobs.Start(h.server.ID)
	require.True(t, isStarted)

	var started openapi.CleanupRunsStarted

	run(plan.UpdatedAt, h.server.ID, offline.ServerID).expect(http.StatusAccepted).decode(&started)
	require.Len(t, started.Runs, 1)
	assert.Equal(t, h.server.ID, *started.Runs[0].ServerId)
	assert.Equal(t, []uuid.UUID{h.server.ID}, started.WaitingServerIds)
	require.Len(t, started.LeftOut, 1)
	assert.Equal(t, offline.ServerID, started.LeftOut[0].ServerId)
	assert.Equal(t, "The server is offline.", started.LeftOut[0].Reason)

	// It stays waiting, and can be cancelled.
	time.Sleep(2 * time.Second)

	var runs []openapi.CleanupRun

	admin.get("/cleanup-runs?plan_id=" + plan.Id.String()).expect(http.StatusOK).decode(&runs)
	require.Len(t, runs, 1, "no run for the offline server")
	assert.Nil(t, runs[0].StartedAt, "it waits for the other job")

	admin.delete("/cleanup-runs/" + runs[0].Id.String()).expect(http.StatusNoContent)
	admin.get("/cleanup-runs?plan_id=" + plan.Id.String()).expect(http.StatusOK).decode(&runs)
	assert.Empty(t, runs)
	h.awaitAudit(admin, "cleanup_run.cancel", openapi.Ok)

	// Once the other job ends, a run starts.
	run(plan.UpdatedAt, h.server.ID).expect(http.StatusAccepted)
	done()

	ended := h.awaitCleanupRun(admin, plan.Id.String(), openapi.CleanupRunTriggerManual)
	assert.Nil(t, ended.Error)

	admin.delete("/cleanup-runs/" + ended.Id.String()).problem(http.StatusConflict)
}
