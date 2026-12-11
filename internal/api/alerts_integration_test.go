//go:build integration

package api

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
)

// webhookCatcher counts the posts it gets.
type webhookCatcher struct {
	mu     sync.Mutex
	bodies []string
	server *httptest.Server
}

func newWebhookCatcher(t *testing.T) *webhookCatcher {
	t.Helper()

	catcher := &webhookCatcher{}
	catcher.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		catcher.mu.Lock()
		catcher.bodies = append(catcher.bodies, string(body))
		catcher.mu.Unlock()

		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(catcher.server.Close)

	return catcher
}

func (c *webhookCatcher) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.bodies)
}

func TestAlerts_Channels(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	catcher := newWebhookCatcher(t)

	secretURL := catcher.server.URL + "/hooks/very-secret-token"

	var channel openapi.AlertChannel

	admin.post("/alert-channels", map[string]any{"name": "Ops", "kind": "webhook", "url": secretURL}).
		expect(http.StatusCreated).decode(&channel)
	assert.Equal(t, "127.0.0.1", channel.Target)

	var list openapi.AlertChannelList

	admin.get("/alert-channels").expect(http.StatusOK).decode(&list)
	require.Len(t, list.Channels, 1)
	assert.True(t, list.CanManage)
	assert.False(t, list.EmailEnabled, "the harness has no mail server")

	raw := admin.get("/alert-channels").expect(http.StatusOK)
	assert.NotContains(t, string(raw.body), "very-secret-token", "a webhook address is never sent back")

	channelRoute := "/alert-channels/" + channel.Id.String()

	admin.post(channelRoute+"/test", nil).expect(http.StatusNoContent)
	assert.Equal(t, 1, catcher.count())

	admin.post("/alert-channels", map[string]any{"name": "Mail", "kind": "email", "addresses": []string{"ops@example.com"}}).
		problem(http.StatusConflict)

	detail := admin.post("/alert-channels", map[string]any{"name": "Bad", "kind": "telegram", "bot_token": "x", "chat_id": "1"}).
		problem(http.StatusBadRequest)
	assert.Contains(t, detail, "@BotFather")

	admin.patch(channelRoute, map[string]any{"name": "Ops team"}).expect(http.StatusOK)

	// A channel whose receiver is gone says so, without its address.
	catcher.server.Close()

	detail = admin.post(channelRoute+"/test", nil).problem(http.StatusBadGateway)
	assert.Contains(t, detail, "The test did not arrive")
	assert.NotContains(t, detail, "very-secret-token")

	var entries []openapi.AuditEntry

	admin.get("/audit?action=alert_channel.create").expect(http.StatusOK).decode(&entries)
	require.NotEmpty(t, entries)

	for _, entry := range entries {
		encoded, err := json.Marshal(entry.Detail)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), "very-secret-token", "the audit log never holds a webhook address")
	}

	admin.delete(channelRoute).expect(http.StatusNoContent)
	admin.delete(channelRoute).problem(http.StatusNotFound)
}

func TestAlerts_RulesFollowGroups(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var otherGroup openapi.Group

	admin.post("/groups", map[string]any{"name": "other"}).expect(http.StatusCreated).decode(&otherGroup)

	_, ann := h.member(admin, "ann@example.com", "alert.view", "alert.manage")
	_, bob := h.member(admin, "bob@example.com", "alert.view")

	// Channels can be told about any server: managing them needs every
	// group.
	var list openapi.AlertChannelList

	ann.get("/alert-channels").expect(http.StatusOK).decode(&list)
	assert.False(t, list.CanManage)
	ann.post("/alert-channels", map[string]any{"name": "Mine", "kind": "webhook", "url": "https://example.com"}).
		problem(http.StatusForbidden)

	rule := func(name string, scope map[string]any) map[string]any {
		body := map[string]any{
			"name": name, "kind": "cpu", "threshold_pct": 90, "duration_seconds": 300,
			"is_enabled": true, "channel_ids": []any{},
		}
		maps.Copy(body, scope)

		return body
	}

	var mine openapi.AlertRule

	ann.post("/alert-rules", rule("Group CPU", map[string]any{"group_id": h.group.ID})).
		expect(http.StatusCreated).decode(&mine)
	assert.True(t, mine.CanManage)
	require.NotNil(t, mine.ThresholdPct)
	assert.InDelta(t, 90, *mine.ThresholdPct, 0.001)

	ann.post("/alert-rules", rule("Server CPU", map[string]any{"server_id": h.server.ID})).expect(http.StatusCreated)

	detail := ann.post("/alert-rules", rule("All CPU", nil)).problem(http.StatusForbidden)
	assert.Contains(t, detail, "every group")
	ann.post("/alert-rules", rule("Other CPU", map[string]any{"group_id": otherGroup.Id})).problem(http.StatusForbidden)

	// Moving a rule out of her group is not hers to do either.
	ann.put("/alert-rules/"+mine.Id.String(), rule("Group CPU", map[string]any{"group_id": otherGroup.Id})).
		problem(http.StatusForbidden)

	var everywhere, elsewhere openapi.AlertRule

	admin.post("/alert-rules", rule("All CPU", nil)).expect(http.StatusCreated).decode(&everywhere)
	admin.post("/alert-rules", rule("Other CPU", map[string]any{"group_id": otherGroup.Id})).
		expect(http.StatusCreated).decode(&elsewhere)

	var seen []openapi.AlertRule

	ann.get("/alert-rules").expect(http.StatusOK).decode(&seen)

	names := map[string]bool{}
	for _, item := range seen {
		names[item.Name] = item.CanManage
	}

	assert.Equal(t, map[string]bool{"Group CPU": true, "Server CPU": true, "All CPU": false}, names,
		"a rule for every server is shown, a rule for another group is not")

	ann.delete("/alert-rules/" + everywhere.Id.String()).problem(http.StatusForbidden)
	ann.delete("/alert-rules/" + elsewhere.Id.String()).problem(http.StatusNotFound)

	// Bob may look, not change.
	bob.get("/alert-rules").expect(http.StatusOK).decode(&seen)
	assert.Len(t, seen, 3)
	bob.post("/alert-rules", rule("Bob CPU", map[string]any{"group_id": h.group.ID})).problem(http.StatusForbidden)

	detail = ann.post("/alert-rules", map[string]any{
		"name": "Down", "kind": "offline", "duration_seconds": 10, "is_enabled": true, "channel_ids": []any{},
		"group_id": h.group.ID,
	}).problem(http.StatusBadRequest)
	assert.Contains(t, detail, "at least a minute")

	ann.put("/alert-rules/"+mine.Id.String(), rule("Group CPU, longer", map[string]any{"group_id": h.group.ID})).
		expect(http.StatusOK)
	ann.delete("/alert-rules/" + mine.Id.String()).expect(http.StatusNoContent)

	var events []openapi.AlertEvent

	ann.get("/alert-events?open=true").expect(http.StatusOK).decode(&events)
	assert.Empty(t, events)
}

func TestAlerts_ContainerRulesAndWatch(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	_, ann := h.member(admin, "ann@example.com", "alert.view", "alert.manage", "container.view")
	_, bob := h.member(admin, "bob@example.com", "alert.view", "alert.manage")

	rule := func(scope map[string]any) map[string]any {
		body := map[string]any{
			"name": "Crashed", "kind": "container_down", "duration_seconds": 60,
			"is_enabled": true, "channel_ids": []any{}, "server_id": h.server.ID,
		}
		maps.Copy(body, scope)

		return body
	}

	var created openapi.AlertRule

	ann.post("/alert-rules", rule(map[string]any{"container_name": "web"})).expect(http.StatusCreated).decode(&created)
	require.NotNil(t, created.ContainerName)
	assert.Equal(t, "web", *created.ContainerName)

	// Naming a container needs the right to see it; a project, the right
	// to see Compose projects.
	assert.Contains(t, bob.post("/alert-rules", rule(map[string]any{"container_name": "web"})).problem(http.StatusForbidden),
		"containers")
	assert.Contains(t, ann.post("/alert-rules", rule(map[string]any{"project": "shop"})).problem(http.StatusForbidden),
		"Compose")
	bob.post("/alert-rules", rule(nil)).expect(http.StatusCreated)

	ann.post("/alert-rules", map[string]any{
		"name": "Loop", "kind": "container_restarting", "threshold_count": 3, "duration_seconds": 600,
		"is_enabled": true, "channel_ids": []any{}, "group_id": h.group.ID,
	}).expect(http.StatusCreated)
	ann.post("/alert-rules", rule(map[string]any{"container_name": "web", "server_id": nil, "group_id": h.group.ID})).
		problem(http.StatusBadRequest)

	ann.post("/alert-rules", map[string]any{
		"name": "Memory", "kind": "container_memory", "threshold_pct": 90, "duration_seconds": 300,
		"is_enabled": true, "channel_ids": []any{}, "server_id": h.server.ID, "container_name": "web",
	}).expect(http.StatusCreated)
	assert.Contains(t, ann.post("/alert-rules", map[string]any{
		"name": "CPU", "kind": "container_cpu", "duration_seconds": 300,
		"is_enabled": true, "channel_ids": []any{}, "group_id": h.group.ID,
	}).problem(http.StatusBadRequest), "percentage")

	// The harness follows no containers: the server's are not known yet.
	var count openapi.AlertContainerCount

	ann.get("/alert-rules/container-count?server_id=" + h.server.ID.String()).expect(http.StatusOK).decode(&count)
	assert.Equal(t, openapi.AlertContainerCount{Containers: 0, ServersUnknown: 1}, count)
	ann.get("/alert-rules/container-count?group_id=" + uuid.NewString()).expect(http.StatusOK).decode(&count)
	assert.Equal(t, openapi.AlertContainerCount{}, count)

	// Every container is watched until someone switches it off.
	base := "/servers/" + h.server.ID.String() + "/alert-exclusions"

	var exclusions []openapi.AlertExclusion

	ann.get(base).expect(http.StatusOK).decode(&exclusions)
	assert.Empty(t, exclusions)

	ann.put(base, map[string]any{"project": "shop", "is_watched": false}).expect(http.StatusOK).decode(&exclusions)
	require.Len(t, exclusions, 1)
	assert.Equal(t, "shop", *exclusions[0].Project)

	ann.put(base, map[string]any{"container_name": "web", "project": "shop", "is_watched": false}).
		problem(http.StatusBadRequest)

	_, carl := h.member(admin, "carl@example.com", "alert.view")
	carl.get(base).expect(http.StatusOK)
	carl.put(base, map[string]any{"project": "shop", "is_watched": true}).problem(http.StatusForbidden)

	ann.put(base, map[string]any{"project": "shop", "is_watched": true}).expect(http.StatusOK).decode(&exclusions)
	assert.Empty(t, exclusions)

	var entries []openapi.AuditEntry

	admin.get("/audit?action=alert_watch.set").expect(http.StatusOK).decode(&entries)
	assert.Len(t, entries, 4, "the refused one is in the log too")
}
