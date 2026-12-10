//go:build integration

package api

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	dockerclient "github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/backup"
	"github.com/kychongdev/kaze/internal/tests3"
)

// inVolume runs a shell command in a container with the volume at /v, on
// the test daemon, and returns what it printed.
func (h *harness) inVolume(volume, command string) string {
	h.t.Helper()

	ctx := h.t.Context()

	created, err := h.rawDocker.ContainerCreate(ctx, dockerclient.ContainerCreateOptions{
		Config: &container.Config{Image: testImage, Cmd: []string{"sh", "-c", command}},
		HostConfig: &container.HostConfig{
			Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: volume, Target: "/v"}},
		},
	})
	require.NoError(h.t, err)

	defer func() {
		_, _ = h.rawDocker.ContainerRemove(context.WithoutCancel(ctx), created.ID, dockerclient.ContainerRemoveOptions{Force: true})
	}()

	waited := h.rawDocker.ContainerWait(ctx, created.ID, dockerclient.ContainerWaitOptions{Condition: container.WaitConditionNextExit})

	_, err = h.rawDocker.ContainerStart(ctx, created.ID, dockerclient.ContainerStartOptions{})
	require.NoError(h.t, err)

	select {
	case <-waited.Result:
	case err := <-waited.Error:
		require.NoError(h.t, err)
	case <-time.After(waitFor):
		h.t.Fatal("the command did not end")
	}

	logs, err := h.rawDocker.ContainerLogs(ctx, created.ID, dockerclient.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
	require.NoError(h.t, err)

	defer func() { _ = logs.Close() }()

	var output bytes.Buffer

	_, err = stdcopy.StdCopy(&output, &output, logs)
	require.NoError(h.t, err)

	return output.String()
}

func (h *harness) awaitBackupRun(admin *client, planID string, runID uuid.UUID) openapi.BackupRun {
	h.t.Helper()

	var found openapi.BackupRun

	require.Eventually(h.t, func() bool {
		var runs []openapi.BackupRun

		admin.get("/backup-runs?plan_id=" + planID).expect(http.StatusOK).decode(&runs)

		for _, run := range runs {
			if run.Id == runID && run.EndedAt != nil {
				found = run

				return true
			}
		}

		return false
	}, waitFor, waitCheck, "no run of plan %s ended", planID)

	return found
}

func (h *harness) awaitRestore(admin *client, id string) openapi.BackupRestore {
	h.t.Helper()

	var found openapi.BackupRestore

	require.Eventually(h.t, func() bool {
		admin.get("/backup-restores/" + id).expect(http.StatusOK).decode(&found)

		return found.EndedAt != nil
	}, waitFor, waitCheck, "restore %s did not end", id)

	return found
}

func TestBackups(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	ctx := t.Context()

	s3, err := tests3.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s3.Stop() })

	_, err = s3.Bucket(ctx, "kaze-backups")
	require.NoError(t, err)

	// A volume with something in it, used by a running container.
	volume := "bk-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	_, err = h.rawDocker.VolumeCreate(ctx, dockerclient.VolumeCreateOptions{Name: volume})
	require.NoError(t, err)
	h.inVolume(volume, "echo orders > /v/data.txt")

	destination := map[string]any{
		"group_id":   h.group.ID,
		"name":       "Mock S3",
		"endpoint":   "http://" + s3.Endpoint(),
		"region":     "us-east-1",
		"bucket":     "kaze-backups",
		"prefix":     "/kaze/",
		"access_key": "test-access",
		"secret_key": "test-secret",
	}

	// Storage Kaze cannot write to is refused when it is saved.
	unreachable := maps.Clone(destination)

	unreachable["endpoint"] = "http://127.0.0.1:1"
	detail := admin.post("/backup-destinations", unreachable).problem(http.StatusBadRequest)
	assert.Contains(t, detail, "could not write to the bucket")

	var created openapi.BackupDestinationCreated

	admin.post("/backup-destinations", destination).expect(http.StatusCreated).decode(&created)
	assert.True(t, strings.HasPrefix(created.Key, "AGE-SECRET-KEY-PQ-1"))
	assert.False(t, created.Destination.Secure)
	assert.Equal(t, "kaze", created.Destination.Prefix)
	assert.True(t, strings.HasPrefix(created.Destination.Recipient, "age1pq1"))

	destinationID := created.Destination.Id.String()

	var plan openapi.BackupPlan

	admin.post("/backup-plans", map[string]any{
		"name":           "Orders",
		"server_id":      h.server.ID,
		"destination_id": destinationID,
		"volumes":        []string{volume},
		"mode":           "stop",
		"frequency":      "daily",
		"minute_of_day":  2 * 60,
		"keep_daily":     1,
		"keep_weekly":    0,
		"keep_monthly":   0,
		"is_enabled":     true,
		"channel_ids":    []any{},
	}).expect(http.StatusCreated).decode(&plan)
	assert.Equal(t, "local", plan.ServerName)
	assert.True(t, plan.CanManage)
	assert.True(t, plan.CanRestore)

	// A destination that plans use stays.
	admin.delete("/backup-destinations/" + destinationID).problem(http.StatusConflict)

	planID := plan.Id.String()

	// Back up now: the agent copies the volume to the storage.
	var run openapi.BackupRun

	admin.post("/backup-plans/"+planID+"/run", nil).expect(http.StatusAccepted).decode(&run)

	run = h.awaitBackupRun(admin, planID, run.Id)
	require.Nil(t, run.Error)
	assert.Empty(t, run.Failures)
	assert.Positive(t, run.Size)

	var backups []openapi.Backup

	admin.get("/backups?plan_id=" + planID).expect(http.StatusOK).decode(&backups)
	require.Len(t, backups, 1)
	assert.Equal(t, volume, backups[0].Volume)
	assert.True(t, strings.HasPrefix(backups[0].Key, "kaze/"+h.server.ID.String()+"/"+volume+"/"))

	entry := h.awaitAudit(admin, backup.AuditAction, openapi.Ok)
	assert.Equal(t, "backup_plan:"+planID, entry.Target)

	// A second run, a minute later: the plan keeps one backup a day, so
	// the first is deleted from the storage.
	h.clock.Advance(time.Minute)
	h.inVolume(volume, "echo more orders >> /v/data.txt")

	admin.post("/backup-plans/"+planID+"/run", nil).expect(http.StatusAccepted).decode(&run)
	run = h.awaitBackupRun(admin, planID, run.Id)
	require.Nil(t, run.Error)
	assert.Empty(t, run.Failures)

	admin.get("/backups?plan_id=" + planID).expect(http.StatusOK).decode(&backups)
	require.Len(t, backups, 1)

	keys, err := s3.Keys(ctx, "kaze-backups", "kaze/")
	require.NoError(t, err)
	assert.Equal(t, []string{backups[0].Key}, keys)

	// Restore into a new volume.
	var restore openapi.BackupRestore

	admin.post("/backups/"+backups[0].Id.String()+"/restore", map[string]any{
		"server_id": h.server.ID,
		"volume":    volume + "-copy",
	}).expect(http.StatusAccepted).decode(&restore)

	restore = h.awaitRestore(admin, restore.Id.String())
	require.Nil(t, restore.Error)
	assert.Equal(t, volume, restore.FromVolume)
	assert.Equal(t, "orders\nmore orders\n", h.inVolume(volume+"-copy", "cat /v/data.txt"))

	h.awaitAudit(admin, backup.RestoreAuditAction, openapi.Ok)
	h.awaitAudit(admin, "backup.restore", openapi.Ok)

	// Into the same volume again: it exists, so only with overwrite.
	admin.post("/backups/"+backups[0].Id.String()+"/restore", map[string]any{
		"server_id": h.server.ID,
		"volume":    volume + "-copy",
	}).expect(http.StatusAccepted).decode(&restore)

	restore = h.awaitRestore(admin, restore.Id.String())
	require.NotNil(t, restore.Error)
	assert.Contains(t, *restore.Error, "exists already")

	h.inVolume(volume+"-copy", "echo stray > /v/stray.txt")
	admin.post("/backups/"+backups[0].Id.String()+"/restore", map[string]any{
		"server_id": h.server.ID,
		"volume":    volume + "-copy",
		"overwrite": true,
	}).expect(http.StatusAccepted).decode(&restore)

	restore = h.awaitRestore(admin, restore.Id.String())
	require.Nil(t, restore.Error)
	assert.Equal(t, "gone\n", h.inVolume(volume+"-copy", "test -e /v/stray.txt || echo gone"))

	// A plan for a Compose project finds the project's volumes when it
	// runs.
	project := volume + "proj"
	_, err = h.rawDocker.VolumeCreate(ctx, dockerclient.VolumeCreateOptions{
		Name:   project + "_db",
		Labels: map[string]string{"com.docker.compose.project": project},
	})
	require.NoError(t, err)

	var projectPlan openapi.BackupPlan

	admin.post("/backup-plans", map[string]any{
		"name":           "Project",
		"server_id":      h.server.ID,
		"destination_id": destinationID,
		"project":        project,
		"mode":           "running",
		"frequency":      "weekly",
		"weekday":        1,
		"minute_of_day":  0,
		"keep_daily":     0,
		"keep_weekly":    4,
		"keep_monthly":   0,
		"is_enabled":     true,
		"channel_ids":    []any{},
	}).expect(http.StatusCreated).decode(&projectPlan)

	admin.post("/backup-plans/"+projectPlan.Id.String()+"/run", nil).expect(http.StatusAccepted).decode(&run)
	run = h.awaitBackupRun(admin, projectPlan.Id.String(), run.Id)
	require.Nil(t, run.Error)

	admin.get("/backups?plan_id=" + projectPlan.Id.String()).expect(http.StatusOK).decode(&backups)
	require.Len(t, backups, 1)
	assert.Equal(t, project+"_db", backups[0].Volume)
	admin.delete("/backup-plans/" + projectPlan.Id.String()).expect(http.StatusNoContent)

	// A volume that is not there fails the run, and says which.
	var missingPlan openapi.BackupPlan

	admin.post("/backup-plans", map[string]any{
		"name":           "Missing",
		"server_id":      h.server.ID,
		"destination_id": destinationID,
		"volumes":        []string{volume + "-none"},
		"mode":           "running",
		"frequency":      "daily",
		"minute_of_day":  0,
		"keep_daily":     1,
		"keep_weekly":    0,
		"keep_monthly":   0,
		"is_enabled":     true,
		"channel_ids":    []any{},
	}).expect(http.StatusCreated).decode(&missingPlan)

	admin.post("/backup-plans/"+missingPlan.Id.String()+"/run", nil).expect(http.StatusAccepted).decode(&run)
	run = h.awaitBackupRun(admin, missingPlan.Id.String(), run.Id)
	require.Len(t, run.Failures, 1)
	assert.Contains(t, run.Failures[0], volume+"-none: there is no volume named")
	h.awaitAudit(admin, backup.AuditAction, openapi.Error)
	admin.delete("/backup-plans/" + missingPlan.Id.String()).expect(http.StatusNoContent)

	// Deleting the plan keeps its backups; then the destination may go.
	admin.delete("/backup-plans/" + planID).expect(http.StatusNoContent)
	admin.get("/backup-runs").expect(http.StatusOK).decode(&[]openapi.BackupRun{})
	admin.delete("/backup-destinations/" + destinationID).expect(http.StatusNoContent)
}

func TestBackups_Access(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var otherGroup openapi.Group

	admin.post("/groups", map[string]any{"name": "other"}).expect(http.StatusCreated).decode(&otherGroup)

	// The storage is never reached: every request is refused before.
	_, viewer := h.member(admin, "viewer@example.com", "server.view", "backup.view")

	var destinations []openapi.BackupDestination

	viewer.get("/backup-destinations").expect(http.StatusOK).decode(&destinations)
	assert.Empty(t, destinations)

	viewer.post("/backup-destinations", map[string]any{
		"group_id":   h.group.ID,
		"name":       "Mine",
		"endpoint":   "s3.example.com",
		"bucket":     "b",
		"access_key": "a",
		"secret_key": "s",
	}).problem(http.StatusForbidden)

	viewer.post("/backup-plans", map[string]any{
		"name":           "Mine",
		"server_id":      h.server.ID,
		"destination_id": uuid.New(),
		"volumes":        []string{"data"},
		"mode":           "running",
		"frequency":      "daily",
		"minute_of_day":  0,
		"keep_daily":     7,
		"keep_weekly":    0,
		"keep_monthly":   0,
		"is_enabled":     true,
		"channel_ids":    []any{},
	}).problem(http.StatusForbidden)

	viewer.post("/backup-plans/"+uuid.NewString()+"/run", nil).problem(http.StatusForbidden)
	viewer.post("/backups/"+uuid.NewString()+"/restore", map[string]any{
		"server_id": h.server.ID,
		"volume":    "data",
	}).problem(http.StatusForbidden)

	// A manager of another group may not make a destination here.
	managerAccount := h.createUser(admin, "manager@example.com", false)
	h.setAccess(admin, managerAccount, []grant{
		{groupID: otherGroup.Id, permission: "backup.view"},
		{groupID: otherGroup.Id, permission: "backup.manage"},
	})
	manager := h.login(managerAccount)

	manager.post("/backup-destinations", map[string]any{
		"group_id":   h.group.ID,
		"name":       "Theirs",
		"endpoint":   "s3.example.com",
		"bucket":     "b",
		"access_key": "a",
		"secret_key": "s",
	}).problem(http.StatusForbidden)

	// Without backup.view at all, the endpoints refuse.
	_, nobody := h.member(admin, "nobody@example.com", "server.view")
	nobody.get("/backup-plans").problem(http.StatusForbidden)
}
