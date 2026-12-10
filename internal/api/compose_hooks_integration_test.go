//go:build integration

package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
)

// hookSecret returns the secret at the end of a hook's URL.
func (h *harness) hookSecret(hookURL string) string {
	h.t.Helper()

	prefix := h.publicURL.JoinPath(BasePath, "hooks").String() + "/"
	require.True(h.t, strings.HasPrefix(hookURL, prefix), "hook URL %q", hookURL)

	return strings.TrimPrefix(hookURL, prefix)
}

// createHook adds a hook to a project and returns it with its secret.
func (h *harness) createHook(admin *client, route string, body map[string]any) (openapi.ComposeHook, string) {
	h.t.Helper()

	var created openapi.ComposeHookWithURL

	admin.post(route+"/hooks", body).expect(http.StatusCreated).decode(&created)

	return created.Hook, h.hookSecret(created.Url)
}

// callHook calls a hook as CI does, with no login.
func (h *harness) callHook(secret string) *response {
	h.t.Helper()

	return h.newClient().post("/hooks/"+secret, nil)
}

// awaitRun waits until a run of a project has ended and returns it with
// its output.
func awaitRun(t *testing.T, browser *client, route string, runID uuid.UUID) openapi.ComposeRunOutput {
	t.Helper()

	var run openapi.ComposeRunOutput

	require.Eventually(t, func() bool {
		browser.get(route + "/runs/" + runID.String()).expect(http.StatusOK).decode(&run)

		return run.Run.EndedAt != nil
	}, 2*time.Minute, 100*time.Millisecond)

	return run
}

func TestComposeHooks_CallDeploysTheCurrentVersion(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	project := uniqueName("p")
	h.downLater(project)
	route := h.composeRoute("/" + project)

	_, done := deploy(t, admin, route, map[string]any{"compose": composeFile("one"), "env": "GREETING=hello\n"})
	require.Equal(t, eventDone, done.name, done.data)

	hook, secret := h.createHook(admin, route, map[string]any{"name": "GitHub Actions"})
	assert.Equal(t, "GitHub Actions", hook.Name)
	assert.True(t, hook.Enabled)
	assert.Empty(t, hook.Channels)

	// The list never shows the secret again.
	raw := admin.get(route + "/hooks").expect(http.StatusOK)
	assert.NotContains(t, string(raw.body), secret)

	var hooks []openapi.ComposeHook

	raw.decode(&hooks)
	require.Len(t, hooks, 1)
	assert.Equal(t, hook.Id, hooks[0].Id)

	// A call answers at once and deploys in the background. What it sends,
	// such as Docker Hub's JSON about the pushed image, is not read.
	var accepted openapi.HookCallAccepted

	h.newClient().post("/hooks/"+secret, map[string]any{
		"push_data":  map[string]any{"tag": "latest"},
		"repository": map[string]any{"repo_name": "example/app"},
	}).expect(http.StatusAccepted).decode(&accepted)

	run := awaitRun(t, admin, route, accepted.RunId)
	assert.Equal(t, openapi.ComposeRunActionHookDeploy, run.Run.Action)
	require.NotNil(t, run.Run.HookName)
	assert.Equal(t, "GitHub Actions", *run.Run.HookName)
	require.NotNil(t, run.Run.HookId)
	assert.Equal(t, hook.Id, *run.Run.HookId)
	assert.Nil(t, run.Run.UserId)
	require.NotNil(t, run.Run.Version)
	assert.Equal(t, 1, *run.Run.Version)
	require.NotNil(t, run.Run.ExitCode, "error: %v", run.Run.Error)
	assert.Equal(t, 0, *run.Run.ExitCode)
	assert.NotEmpty(t, run.Output)
	assert.True(t, h.appContainer(project).State.Running)
	assert.Contains(t, h.appContainer(project).Config.Env, "GREETING=hello")

	// The secret also works as a bearer token.
	bearer := http.Header{"Authorization": {"Bearer " + secret}}
	h.newClient().do(http.MethodPost, "/hooks", nil, bearer).expect(http.StatusAccepted).decode(&accepted)
	awaitRun(t, admin, route, accepted.RunId)

	// The dashboard's deploy is a run too, with who did it.
	var runs []openapi.ComposeRun

	admin.get(route + "/runs").expect(http.StatusOK).decode(&runs)
	require.Len(t, runs, 3)
	assert.Equal(t, openapi.ComposeRunActionHookDeploy, runs[0].Action)
	assert.Equal(t, openapi.ComposeRunActionDeploy, runs[2].Action)
	require.NotNil(t, runs[2].UserEmail)
	require.NotNil(t, runs[2].ExitCode)
	assert.Equal(t, 0, *runs[2].ExitCode)

	called := h.awaitAudit(admin, "compose.hook_deploy", openapi.Ok)
	assert.Equal(t, "compose_project:"+project, called.Target)
	assert.Equal(t, "Hook: GitHub Actions", called.UserEmail)
	assert.Nil(t, called.UserId)
	assert.Equal(t, accepted.RunId.String(), called.Detail["run_id"])
	h.awaitAudit(admin, "compose.hook_create", openapi.Ok)

	// A made-up secret is not found, and writes nothing to the audit log.
	h.callHook(strings.Repeat("x", 43)).problem(http.StatusNotFound)
	h.newClient().do(http.MethodPost, "/hooks", nil, http.Header{"Authorization": {"Basic abc"}}).
		problem(http.StatusNotFound)
	assert.Len(t, h.auditEntries(admin, "compose.hook_deploy"), 2)

	// A new secret ends the old one.
	var rotated openapi.ComposeHookWithURL

	admin.post(route+"/hooks/"+hook.Id.String()+"/rotate", nil).expect(http.StatusOK).decode(&rotated)
	newSecret := h.hookSecret(rotated.Url)
	assert.NotEqual(t, secret, newSecret)
	h.callHook(secret).problem(http.StatusNotFound)

	// A hook that is off is not found either.
	var updated openapi.ComposeHook

	admin.patch(route+"/hooks/"+hook.Id.String(), map[string]any{"enabled": false, "name": "CI"}).
		expect(http.StatusOK).decode(&updated)
	assert.False(t, updated.Enabled)
	assert.Equal(t, "CI", updated.Name)
	h.callHook(newSecret).problem(http.StatusNotFound)

	// Removing the hook keeps its runs, with its name.
	admin.delete(route + "/hooks/" + hook.Id.String()).expect(http.StatusNoContent)
	admin.delete(route + "/hooks/" + hook.Id.String()).problem(http.StatusNotFound)

	var kept []openapi.ComposeRun

	admin.get(route + "/runs").expect(http.StatusOK).decode(&kept)
	require.Len(t, kept, 3)
	assert.Nil(t, kept[0].HookId)
	require.NotNil(t, kept[0].HookName)
	assert.Equal(t, "GitHub Actions", *kept[0].HookName)
}

func TestComposeHooks_CallsWhileARunWaitsAddNoOther(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	project := uniqueName("p")
	h.downLater(project)
	route := h.composeRoute("/" + project)

	_, done := deploy(t, admin, route, map[string]any{"compose": composeFile("one")})
	require.Equal(t, eventDone, done.name, done.data)

	_, secret := h.createHook(admin, route, map[string]any{"name": "CI"})

	// A deploy takes seconds; ten calls come in far faster. At most one run
	// starts and one more waits, which serves every later call.
	runIDs := map[uuid.UUID]bool{}

	for range 10 {
		var accepted openapi.HookCallAccepted

		h.callHook(secret).expect(http.StatusAccepted).decode(&accepted)
		runIDs[accepted.RunId] = true
	}

	assert.LessOrEqual(t, len(runIDs), 3, "ten calls during a run must not give ten runs")

	for runID := range runIDs {
		run := awaitRun(t, admin, route, runID)
		require.NotNil(t, run.Run.ExitCode, "error: %v", run.Run.Error)
		assert.Equal(t, 0, *run.Run.ExitCode)
	}

	var runs []openapi.ComposeRun

	admin.get(route + "/runs").expect(http.StatusOK).decode(&runs)
	assert.Len(t, runs, len(runIDs)+1)
}

func TestComposeHooks_AFailedRunTellsTheHooksChannels(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	catcher := newWebhookCatcher(t)

	var channel openapi.AlertChannel

	admin.post("/alert-channels", map[string]any{"name": "Ops", "kind": "webhook", "url": catcher.server.URL}).
		expect(http.StatusCreated).decode(&channel)

	// Compose refuses this file, so every run of it fails.
	project := uniqueName("p")
	h.downLater(project)
	route := h.composeRoute("/" + project)

	_, last := deploy(t, admin, route, map[string]any{
		"compose": "services:\n  app:\n    image: " + testImage + "\n    restart: sometimes\n",
	})
	require.Equal(t, eventError, last.name)

	hook, secret := h.createHook(admin, route, map[string]any{
		"name": "CI", "channel_ids": []string{channel.Id.String()},
	})
	require.Len(t, hook.Channels, 1)
	assert.Equal(t, "Ops", hook.Channels[0].Name)

	var accepted openapi.HookCallAccepted

	h.callHook(secret).expect(http.StatusAccepted).decode(&accepted)

	run := awaitRun(t, admin, route, accepted.RunId)
	require.NotNil(t, run.Run.ExitCode)
	assert.NotEqual(t, 0, *run.Run.ExitCode)
	assert.Contains(t, run.Output, "restart")

	require.Eventually(t, func() bool { return catcher.count() == 1 }, 30*time.Second, 50*time.Millisecond)

	catcher.mu.Lock()
	body := catcher.bodies[0]
	catcher.mu.Unlock()

	assert.Contains(t, body, `"event":"deploy.failed"`)
	assert.Contains(t, body, `"project":"`+project+`"`)
	assert.Contains(t, body, `"hook":"CI"`)
	assert.Contains(t, body, "exited with code")

	// The channel can be taken off the hook again.
	var updated openapi.ComposeHook

	admin.patch(route+"/hooks/"+hook.Id.String(), map[string]any{"channel_ids": []string{}}).
		expect(http.StatusOK).decode(&updated)
	assert.Empty(t, updated.Channels)
}

func TestComposeHooks_RulesAndAccess(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	project := uniqueName("p")
	h.downLater(project)
	route := h.composeRoute("/" + project)

	_, done := deploy(t, admin, route, map[string]any{"compose": composeFile("one")})
	require.Equal(t, eventDone, done.name, done.data)

	h.createHook(admin, route, map[string]any{"name": "CI"})

	admin.post(route+"/hooks", map[string]any{"name": "CI"}).problem(http.StatusConflict)
	admin.post(route+"/hooks", map[string]any{"name": "   "}).problem(http.StatusBadRequest)
	admin.post(route+"/hooks", map[string]any{"name": "Other", "channel_ids": []string{uuid.NewString()}}).
		problem(http.StatusBadRequest)
	admin.post(h.composeRoute("/"+uniqueName("ghost")+"/hooks"), map[string]any{"name": "CI"}).
		problem(http.StatusNotFound)
	admin.post(route+"/hooks/"+uuid.NewString()+"/rotate", nil).problem(http.StatusNotFound)
	admin.get(route + "/runs/" + uuid.NewString()).problem(http.StatusNotFound)

	// Seeing a project is enough to see its hooks and runs; changing hooks
	// takes deploying.
	_, viewer := h.member(admin, "viewer@example.com", "server.view", "compose.view")
	viewer.get(route + "/hooks").expect(http.StatusOK)
	viewer.get(route + "/runs").expect(http.StatusOK)
	viewer.post(route+"/hooks", map[string]any{"name": "Mine"}).problem(http.StatusForbidden)

	_, deployer := h.member(admin, "deployer@example.com", "server.view", "compose.view", "compose.deploy")

	var mine openapi.ComposeHook

	deployer.post(route+"/hooks", map[string]any{"name": "Mine"}).expect(http.StatusCreated).decode(&struct {
		Hook *openapi.ComposeHook `json:"hook"`
	}{Hook: &mine})

	// Choosing channels takes seeing them: deploying is given per group,
	// and alert channels belong to all of Kaze.
	var channel openapi.AlertChannel

	admin.post("/alert-channels", map[string]any{"name": "Ops", "kind": "webhook", "url": newWebhookCatcher(t).server.URL}).
		expect(http.StatusCreated).decode(&channel)

	chosen := []string{channel.Id.String()}
	mineRoute := route + "/hooks/" + mine.Id.String()

	deployer.post(route+"/hooks", map[string]any{"name": "Told", "channel_ids": chosen}).problem(http.StatusForbidden)
	deployer.patch(mineRoute, map[string]any{"channel_ids": chosen}).problem(http.StatusForbidden)
	deployer.patch(mineRoute, map[string]any{"channel_ids": []string{}}).problem(http.StatusForbidden)
	// Without channels in the request nothing is chosen.
	deployer.post(route+"/hooks", map[string]any{"name": "Quiet", "channel_ids": []string{}}).expect(http.StatusCreated)
	deployer.patch(mineRoute, map[string]any{"name": "Renamed"}).expect(http.StatusOK)

	_, watcher := h.member(admin, "watcher@example.com", "server.view", "compose.view", "compose.deploy", "alert.view")

	var told openapi.ComposeHook

	watcher.patch(mineRoute, map[string]any{"channel_ids": chosen}).expect(http.StatusOK).decode(&told)
	require.Len(t, told.Channels, 1)

	// A rename by someone who may not see channels keeps them.
	deployer.patch(mineRoute, map[string]any{"name": "Mine"}).expect(http.StatusOK).decode(&told)
	assert.Len(t, told.Channels, 1)

	_, outsider := h.member(admin, "outsider@example.com")
	outsider.get(route + "/hooks").problem(http.StatusForbidden)
	outsider.get(route + "/runs").problem(http.StatusForbidden)
}

func TestComposeHooks_RunsKazeStoppedDuringEndWhenItStarts(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	project := uniqueName("p")
	h.downLater(project)
	route := h.composeRoute("/" + project)

	_, done := deploy(t, admin, route, map[string]any{"compose": composeFile("one")})
	require.Equal(t, eventDone, done.name, done.data)

	// A run that was running when Kaze stopped.
	var runID uuid.UUID

	err := h.pool.QueryRow(t.Context(), `
		INSERT INTO compose_runs (id, project_id, action, started_at)
		SELECT $1, id, 'pull', now() FROM projects WHERE server_id = $2 AND name = $3
		RETURNING id`, uuid.New(), h.server.ID, project).Scan(&runID)
	require.NoError(t, err)

	ended, err := h.api.compose.EndInterrupted(t.Context())
	require.NoError(t, err)
	assert.GreaterOrEqual(t, ended, int64(1))

	var run openapi.ComposeRunOutput

	admin.get(route + "/runs/" + runID.String()).expect(http.StatusOK).decode(&run)
	require.NotNil(t, run.Run.EndedAt)
	assert.Nil(t, run.Run.ExitCode)
	require.NotNil(t, run.Run.Error)
	assert.Contains(t, *run.Run.Error, "Kaze stopped")
}
