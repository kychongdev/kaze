//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/terminal"
)

// attachRoute reconnects to a kept shell.
func attachRoute(serverID, id uuid.UUID) string {
	return terminalsRoute(serverID) + "/" + id.String() + "/attach"
}

// openKept opens a host terminal and returns it once the server said its ID.
func openKept(t *testing.T, browser *client, serverID uuid.UUID) (*shellClient, uuid.UUID) {
	t.Helper()

	return openKeptAt(t, browser, terminalRoute(serverID))
}

// openKeptAt opens a kept terminal at the route, which may carry a query.
func openKeptAt(t *testing.T, browser *client, route string) (*shellClient, uuid.UUID) {
	t.Helper()

	conn, status, err := browser.dialExec(route, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, status)

	term := &shellClient{t: t, conn: conn}

	return term, term.id()
}

// listTerminals returns the open terminals the browser is shown.
func listTerminals(browser *client, serverID uuid.UUID, isEveryone bool) []openapi.OpenTerminal {
	var terminals []openapi.OpenTerminal

	browser.get(terminalsRoute(serverID) + "?everyone=" + strconv.FormatBool(isEveryone)).
		expect(http.StatusOK).decode(&terminals)

	return terminals
}

// readReplayed reads until the server said that the kept output is through,
// and returns that output.
func (term *shellClient) readReplayed() string {
	term.t.Helper()

	ctx, cancel := context.WithTimeout(term.t.Context(), waitFor)
	defer cancel()

	for term.replayedAt == nil {
		kind, data, err := term.conn.Read(ctx)
		require.NoError(term.t, err, "waiting for the replayed message, got so far: %q", term.output.String())

		if kind == websocket.MessageBinary {
			term.output.Write(data)

			continue
		}

		var message execMessage

		require.NoError(term.t, json.Unmarshal(data, &message))
		require.True(term.t, term.note(message), "unexpected text message: %s", data)
	}

	return term.output.String()[:*term.replayedAt]
}

// readMessage reads until the next text message that says how the terminal
// ended, and returns it.
func (term *shellClient) readMessage() execMessage {
	term.t.Helper()

	ctx, cancel := context.WithTimeout(term.t.Context(), waitFor)
	defer cancel()

	for {
		kind, data, err := term.conn.Read(ctx)
		require.NoError(term.t, err, "waiting for a message")

		if kind == websocket.MessageBinary {
			term.output.Write(data)

			continue
		}

		var message execMessage

		require.NoError(term.t, json.Unmarshal(data, &message))

		if term.note(message) {
			continue
		}

		return message
	}
}

func TestKeptTerminal_SurvivesAReload(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	term, id := openKept(t, admin, h.server.ID)
	term.send("export KEPT=marker; echo before-$((20+1))\n")
	term.readUntil("before-21")

	// The browser reloads: the connection is gone, the shell is not.
	require.NoError(t, term.conn.Close(websocket.StatusGoingAway, ""))

	require.Eventually(t, func() bool {
		terminals := listTerminals(admin, h.server.ID, false)

		return len(terminals) == 1 && !terminals[0].IsAttached
	}, waitFor, waitCheck)

	terminals := listTerminals(admin, h.server.ID, false)
	assert.Equal(t, id, terminals[0].Id)
	assert.Equal(t, openapi.Host, terminals[0].Kind)
	assert.False(t, terminals[0].LastActivityAt.Before(terminals[0].StartedAt))

	var server openapi.Server

	admin.get("/servers/" + h.server.ID.String()).expect(http.StatusOK).decode(&server)
	assert.True(t, server.KeepsTerminals)
	assert.Equal(t, 1, server.OpenTerminals)

	conn, status, err := admin.dialExec(attachRoute(h.server.ID, id)+"?cols=90&rows=20", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, status)

	// What the shell printed before is replayed, and the browser is told
	// where that ends: its terminal must not answer old output.
	again := &shellClient{t: t, conn: conn}
	assert.Equal(t, id, again.id())
	assert.Contains(t, again.readReplayed(), "before-21")

	// It is the same shell.
	again.send("echo after-$KEPT; stty size\n")
	again.readUntil("after-marker")
	again.readUntil("20 90")
	assert.NotContains(t, again.readReplayed(), "after-marker")

	reconnect := h.awaitAudit(admin, "terminal.reconnect", openapi.Ok)
	assert.Equal(t, "terminal:"+id.String(), reconnect.Target)
	assert.NotNil(t, reconnect.Ip)

	again.send("exit 3\n")

	exit := again.readExit()
	assert.Equal(t, execMessageExit, exit.Type)
	require.NotNil(t, exit.Code)
	assert.Equal(t, 3, *exit.Code)

	h.awaitEnded(h.server.ID, 1)
	assert.Empty(t, listTerminals(admin, h.server.ID, false))

	_, status, err = admin.dialExec(attachRoute(h.server.ID, id), nil)
	require.Error(t, err)
	assert.Equal(t, http.StatusNotFound, status)
}

func TestKeptTerminal_OneWindowAtATime(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	first, id := openKept(t, admin, h.server.ID)

	conn, _, err := admin.dialExec(attachRoute(h.server.ID, id), nil)
	require.NoError(t, err)

	second := &shellClient{t: t, conn: conn}
	second.id()

	assert.Equal(t, execMessageTakenOver, first.readMessage().Type)
	assert.Equal(t, websocket.StatusNormalClosure, first.readClose())

	second.send("echo still-$((1+1))\n")
	second.readUntil("still-2")
	assert.Nil(t, h.sessionsOf(h.server.ID)[0].EndedAt)
}

func TestKeptTerminal_AtMostFivePerUserAndServer(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	_, other := h.member(admin, "other@example.com", "terminal.open")

	ids := make([]uuid.UUID, 0, terminal.MaxShellsPerUser)

	for range terminal.MaxShellsPerUser {
		term, id := openKept(t, admin, h.server.ID)
		require.NoError(t, term.conn.Close(websocket.StatusGoingAway, ""))

		ids = append(ids, id)
	}

	_, status, err := admin.dialExec(terminalRoute(h.server.ID), nil)
	require.Error(t, err)
	assert.Equal(t, http.StatusConflict, status)

	// The limit is each user's.
	openKept(t, other, h.server.ID)

	// Closing one makes room.
	admin.delete(terminalsRoute(h.server.ID) + "/" + ids[0].String()).expect(http.StatusNoContent)
	openKept(t, admin, h.server.ID)

	failed := h.awaitAudit(admin, "terminal.open", openapi.Error)
	assert.Equal(t, "Close one of your open terminals on this server first.", failed.Detail["error"])
}

func TestKeptTerminal_OnlyTheOwnerReconnects(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	_, owner := h.member(admin, "owner@example.com", "server.view", "terminal.open")
	_, other := h.member(admin, "other@example.com", "server.view", "terminal.open")

	term, id := openKept(t, owner, h.server.ID)

	// Another user does not see it, cannot reconnect to it or end it.
	assert.Empty(t, listTerminals(other, h.server.ID, false))
	other.get(terminalsRoute(h.server.ID) + "?everyone=true").problem(http.StatusForbidden)

	_, status, err := other.dialExec(attachRoute(h.server.ID, id), nil)
	require.Error(t, err)
	assert.Equal(t, http.StatusNotFound, status)

	other.delete(terminalsRoute(h.server.ID) + "/" + id.String()).problem(http.StatusNotFound)

	// Nor does a superadmin reconnect, though they see whose it is.
	_, status, err = admin.dialExec(attachRoute(h.server.ID, id), nil)
	require.Error(t, err)
	assert.Equal(t, http.StatusNotFound, status)

	assert.Empty(t, listTerminals(admin, h.server.ID, false))

	everyone := listTerminals(admin, h.server.ID, true)
	require.Len(t, everyone, 1)
	assert.Equal(t, "owner@example.com", everyone[0].UserEmail)
	assert.True(t, everyone[0].IsAttached)

	// A superadmin may end it. The owner's window is told.
	admin.delete(terminalsRoute(h.server.ID) + "/" + id.String()).expect(http.StatusNoContent)

	assert.Equal(t, execMessageEnded, term.readMessage().Type)
	h.awaitEnded(h.server.ID, 1)

	ended := h.awaitAudit(admin, "terminal.end", openapi.Ok)
	assert.Equal(t, "terminal:"+id.String(), ended.Target)
	assert.Equal(t, "owner@example.com", ended.Detail["owner"])
}

func TestKeptTerminal_EndsWhenAccessIsLost(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	revoked, revokedBrowser := h.member(admin, "revoked@example.com", "terminal.open")
	disabled, disabledBrowser := h.member(admin, "disabled@example.com", "terminal.open")

	first, _ := openKept(t, revokedBrowser, h.server.ID)
	second, _ := openKept(t, disabledBrowser, h.server.ID)

	h.setAccess(admin, revoked, h.local("server.view"))
	assert.Equal(t, execMessageEnded, first.readMessage().Type)

	admin.patch("/users/"+disabled.id.String(), map[string]any{"disabled": true}).expect(http.StatusOK)
	assert.Equal(t, execMessageEnded, second.readMessage().Type)

	h.awaitEnded(h.server.ID, 2)
}

func TestKeptTerminal_InAContainer(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	name := h.runContainer(admin, nil)

	conn, _, err := admin.dialExec(h.dockerRoute("/containers/"+name+"/exec"), nil)
	require.NoError(t, err)

	term := &shellClient{t: t, conn: conn}
	id := term.id()

	require.NoError(t, conn.Close(websocket.StatusGoingAway, ""))

	terminals := listTerminals(admin, h.server.ID, false)
	require.Len(t, terminals, 1)
	assert.Equal(t, openapi.Exec, terminals[0].Kind)
	assert.Equal(t, name, terminals[0].ContainerId)

	conn, _, err = admin.dialExec(attachRoute(h.server.ID, id), nil)
	require.NoError(t, err)

	term = &shellClient{t: t, conn: conn}
	term.send("echo inside-$((3+4))\n")
	term.readUntil("inside-7")

	// Stopping the container ends the shells inside it.
	admin.post(h.dockerRoute("/containers/"+name+"/stop?timeout=1"), nil).expect(http.StatusNoContent)

	term.readExit()
	h.awaitEnded(h.server.ID, 1)
}

func TestKeptTerminal_AgentRestart(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	term, id := openKept(t, admin, h.server.ID)
	require.NoError(t, term.conn.Close(websocket.StatusGoingAway, ""))

	// An agent that stops ends its shells. Once it is back, Kaze sees
	// that the shell is gone.
	h.stopAgent()
	h.awaitStatus(h.server.ID, hub.StatusOffline)

	// Meanwhile Kaze cannot know, and says why nothing can be done: the
	// server is offline, not that its agent is too old.
	_, status, err := admin.dialExec(attachRoute(h.server.ID, id), nil)
	require.Error(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, status)

	detail := admin.delete(terminalsRoute(h.server.ID) + "/" + id.String()).problem(http.StatusServiceUnavailable)
	assert.Equal(t, "The server is offline.", detail)
	assert.Len(t, h.sessionsOf(h.server.ID), 1)
	assert.Nil(t, h.sessionsOf(h.server.ID)[0].EndedAt, "the record stays open")

	h.stopAgent = h.startAgent(h.agentConfig)
	h.awaitStatus(h.server.ID, hub.StatusOnline)

	h.awaitEnded(h.server.ID, 1)
}

func TestKeptTerminal_IdleMinutes(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	for _, minutes := range []string{"0", "1441"} {
		_, status, err := admin.dialExec(terminalRoute(h.server.ID)+"?idle_minutes="+minutes, nil)
		require.Error(t, err)
		assert.Equal(t, http.StatusBadRequest, status, "idle_minutes=%s", minutes)
	}

	asked, _ := openKeptAt(t, admin, terminalRoute(h.server.ID)+"?idle_minutes=90")
	require.NoError(t, asked.conn.Close(websocket.StatusNormalClosure, ""))

	byDefault, _ := openKept(t, admin, h.server.ID)
	require.NoError(t, byDefault.conn.Close(websocket.StatusNormalClosure, ""))

	var minutes []any

	require.Eventually(t, func() bool {
		minutes = minutes[:0]

		for _, entry := range h.auditEntries(admin, "terminal.open") {
			minutes = append(minutes, entry.Detail["idle_minutes"])
		}

		return len(minutes) == 2
	}, waitFor, waitCheck)

	// Without asking it is KAZE_TERMINAL_IDLE, which the server also tells
	// the dashboard.
	assert.Equal(t, []any{"30", "90"}, minutes, "newest first")

	var server openapi.Server

	admin.get("/servers/" + h.server.ID.String()).expect(http.StatusOK).decode(&server)
	assert.Equal(t, 30, server.TerminalIdleMinutes)
}

func TestKeptTerminal_EndsAfterADay(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	term, id := openKept(t, admin, h.server.ID)
	require.NotNil(t, term.opened.ExpiresAt)
	assert.WithinDuration(t, time.Now().Add(terminal.MaxAge), *term.opened.ExpiresAt, time.Minute)

	listed := listTerminals(admin, h.server.ID, false)
	require.Len(t, listed, 1)
	assert.Equal(t, listed[0].StartedAt.Add(terminal.MaxAge), listed[0].ExpiresAt)

	require.NoError(t, term.conn.Close(websocket.StatusNormalClosure, ""))

	// As if it was opened a day ago, then reconnected to.
	_, err := h.pool.Exec(t.Context(),
		"UPDATE terminal_sessions SET started_at = started_at - interval '25 hours' WHERE id = $1", id)
	require.NoError(t, err)

	conn, status, err := admin.dialExec(attachRoute(h.server.ID, id), nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, status)

	again := &shellClient{t: t, conn: conn}
	again.readReplayed()

	// Busy or not, the check ends it.
	h.api.terminal.Sweep(t.Context())
	assert.Equal(t, execMessageExpired, again.readMessage().Type)

	h.awaitEnded(h.server.ID, 1)
}
