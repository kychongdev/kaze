//go:build integration

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/terminal"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// terminalRoute is the host terminal of a server.
func terminalRoute(serverID uuid.UUID) string {
	return "/servers/" + serverID.String() + "/terminal"
}

// terminalsRoute is the list of a server's open terminals.
func terminalsRoute(serverID uuid.UUID) string {
	return "/servers/" + serverID.String() + "/terminals"
}

// sessionsOf returns the terminal session records of a server, newest
// first.
func (h *harness) sessionsOf(serverID uuid.UUID) []store.TerminalSession {
	h.t.Helper()

	// The test's own context may be over when this runs from a clean-up.
	sessions, err := store.New(h.pool).ListTerminalSessionsOfServer(
		context.WithoutCancel(h.t.Context()),
		store.ListTerminalSessionsOfServerParams{ServerID: &serverID, MaxRows: 100},
	)
	require.NoError(h.t, err)

	return sessions
}

// awaitEnded waits until every terminal session of the server is recorded
// as over, and returns them.
func (h *harness) awaitEnded(serverID uuid.UUID, count int) []store.TerminalSession {
	h.t.Helper()

	var sessions []store.TerminalSession

	require.Eventually(h.t, func() bool {
		sessions = h.sessionsOf(serverID)
		if len(sessions) != count {
			return false
		}

		for _, session := range sessions {
			if session.EndedAt == nil {
				return false
			}
		}

		return true
	}, waitFor, waitCheck, "terminal sessions: %+v", sessions)

	return sessions
}

func TestTerminal_Host(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	who, admin := h.superadmin()
	route := terminalRoute(h.server.ID)

	conn, status, err := admin.dialExec(route+"?cols=100&rows=30", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, status)

	// The session is in the audit log and in the record of sessions as soon
	// as it is open, not only when it ends.
	opened := h.awaitAudit(admin, "terminal.open", openapi.Ok)
	assert.Equal(t, "server:"+h.server.ID.String(), opened.Target)

	sessions := h.sessionsOf(h.server.ID)
	require.Len(t, sessions, 1)
	assert.Equal(t, "host", sessions[0].Kind)
	assert.Equal(t, who.email, sessions[0].UserEmail)
	assert.Equal(t, "local", sessions[0].ServerName)
	assert.Empty(t, sessions[0].ContainerID)
	assert.NotNil(t, sessions[0].ClientIp)
	assert.Nil(t, sessions[0].EndedAt, "the session is still open")

	term := &shellClient{t: t, conn: conn}
	assert.Equal(t, sessions[0].ID, term.id(), "the shell's ID is its record's")
	require.NotNil(t, term.opened.Kept)
	assert.True(t, *term.opened.Kept, "the test agent keeps shells")

	// The terminal echoes what is typed, so the marker is computed by the
	// shell: "marker-42" can only come from the command having run.
	term.send("echo marker-$((40+2)); stty size\n")
	term.readUntil("marker-42")
	term.readUntil("30 100")

	term.control(`{"type":"resize","cols":132,"rows":43}`)
	term.send("stty size\n")
	term.readUntil("43 132")

	// The shell is a real login on the server, not one inside a container.
	term.send("echo home-is-$HOME-term-is-$TERM\n")
	term.readUntil("-term-is-xterm-256color")
	assert.NotContains(t, term.output.String(), "home-is--term", "HOME is set")

	term.send("exit 7\n")

	exit := term.readExit()
	assert.Equal(t, "exit", exit.Type)
	require.NotNil(t, exit.Code)
	assert.Equal(t, 7, *exit.Code)
	assert.Equal(t, websocket.StatusNormalClosure, term.readClose())

	ended := h.awaitEnded(h.server.ID, 1)
	assert.False(t, ended[0].EndedAt.Before(ended[0].StartedAt))

	// A message that is not part of the protocol ends the connection. The
	// agent keeps the shell, which is then closed from the list.
	conn, _, err = admin.dialExec(route, nil)
	require.NoError(t, err)

	term = &shellClient{t: t, conn: conn}
	second := term.id()

	term.control(`{"type":"resize","cols":0,"rows":43}`)
	assert.Equal(t, websocket.StatusUnsupportedData, term.readClose())

	admin.delete(terminalsRoute(h.server.ID) + "/" + second.String()).expect(http.StatusNoContent)
	h.awaitEnded(h.server.ID, 2)
}

func TestTerminal_WhoMayOpenIt(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	route := terminalRoute(h.server.ID)

	// Only a WebSocket request from the dashboard itself gets a terminal.
	assert.Equal(t, "This endpoint needs a WebSocket connection.", admin.get(route).problem(http.StatusUpgradeRequired))

	_, status, err := admin.dialExec(route, http.Header{"Origin": []string{"https://evil.example"}})
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, status)

	_, status, err = h.newClient().dialExec(route, nil)
	require.Error(t, err)
	require.Equal(t, http.StatusUnauthorized, status)

	// A shell in a container is not a shell on the server: each has its own
	// permission.
	_, operator := h.member(admin, "operator@example.com", "server.view", "container.exec")

	_, status, err = operator.dialExec(route, nil)
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, status)

	_, trusted := h.member(admin, "trusted@example.com", "terminal.open")

	conn, status, err := trusted.dialExec(route, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, status)
	require.NoError(t, conn.Close(websocket.StatusNormalClosure, ""))

	// Nobody got a shell without it being written down, and nothing is
	// written down for those who got none. The agent keeps the one shell.
	sessions := h.sessionsOf(h.server.ID)
	require.Len(t, sessions, 1)
	assert.Equal(t, "trusted@example.com", sessions[0].UserEmail)
	assert.Nil(t, sessions[0].EndedAt)

	assert.NotEmpty(t, h.auditEntries(admin, "terminal.open"))
	h.awaitAudit(admin, "terminal.open", openapi.Denied)
}

func TestTerminal_ServerThatCannotOpenOne(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	// The owner of a server can turn its terminal off in the agent's own
	// config. Kaze cannot turn it back on.
	closedConfig := h.enrollServer("closed")
	closedConfig.NoTerminal = true

	stop := h.startAgent(closedConfig)
	defer stop()

	h.awaitStatus(closedConfig.ServerID, hub.StatusOnline)

	_, status, err := admin.dialExec(terminalRoute(closedConfig.ServerID), nil)
	require.Error(t, err)
	require.Equal(t, http.StatusConflict, status)

	// A server whose agent is not connected.
	offline := h.enrollServer("offline")

	_, status, err = admin.dialExec(terminalRoute(offline.ServerID), nil)
	require.Error(t, err)
	require.Equal(t, http.StatusServiceUnavailable, status)

	_, status, err = admin.dialExec("/servers/"+uuid.NewString()+"/terminal", nil)
	require.Error(t, err)
	require.Equal(t, http.StatusNotFound, status)

	assert.Empty(t, h.sessionsOf(closedConfig.ServerID))
	assert.Empty(t, h.sessionsOf(offline.ServerID))

	failed := h.awaitAudit(admin, "terminal.open", openapi.Error)
	assert.NotEmpty(t, failed.Target)
}

func TestTerminal_ClosesWhenIdle(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	// Set before any terminal is open, so nothing reads it meanwhile.
	h.api.terminalIdle = 2 * time.Second

	_, admin := h.superadmin()

	conn, _, err := admin.dialExec(terminalRoute(h.server.ID), nil)
	require.NoError(t, err)

	term := &shellClient{t: t, conn: conn}

	started := time.Now()
	message := term.readExit()

	assert.Equal(t, execMessageIdle, message.Type)
	assert.Nil(t, message.Code)
	assert.Equal(t, websocket.StatusNormalClosure, term.readClose())
	assert.Less(t, time.Since(started), waitFor)

	// The user was warned first, half way with so short a limit.
	require.Len(t, term.warnings, 1)
	assert.Equal(t, 1, term.warnings[0].Seconds)

	h.awaitEnded(h.server.ID, 1)
}

// An agent from before kept shells does no timing: Kaze does it.
func TestTerminal_OldAgentClosesWhenIdle(t *testing.T) {
	t.Parallel()

	if tunnel.MinProtocolVersion >= tunnel.ProtocolKeepsShells {
		t.Skip("every agent Kaze speaks to keeps shells")
	}

	h := newHarness(t)
	h.api.terminalIdle = 2 * time.Second

	_, admin := h.superadmin()
	old := h.enrollServer("old")

	agentConn, status, _ := h.dialAgent(old.Credential, tunnel.MinProtocolVersion)
	require.Equal(t, http.StatusSwitchingProtocols, status)

	ctx := context.WithoutCancel(t.Context())

	session, err := tunnel.NewClient(websocket.NetConn(ctx, agentConn, websocket.MessageBinary), h.logger)
	require.NoError(t, err)

	served := make(chan struct{})

	go func() {
		defer close(served)

		_ = session.Serve(ctx, func(_ context.Context, stream *tunnel.Incoming) {
			if stream.Type != tunnel.StreamTerminal {
				_ = stream.Refuse("This test's agent only opens terminals.")

				return
			}

			shell, err := stream.Accept()
			if err != nil {
				return
			}

			// A shell that prints nothing, until Kaze hangs up.
			_, _ = io.Copy(io.Discard, shell)
			_ = shell.Close()
		})
	}()

	t.Cleanup(func() {
		_ = session.Close()

		<-served
	})

	h.awaitStatus(old.ServerID, hub.StatusOnline)

	conn, _, err := admin.dialExec(terminalRoute(old.ServerID), nil)
	require.NoError(t, err)

	term := &shellClient{t: t, conn: conn}
	message := term.readExit()

	assert.Equal(t, execMessageIdle, message.Type)
	require.Len(t, term.warnings, 1)
	assert.Equal(t, 1, term.warnings[0].Seconds)

	require.NotNil(t, term.opened)
	require.NotNil(t, term.opened.Kept)
	assert.False(t, *term.opened.Kept, "this agent does not keep the shell")
	assert.Nil(t, term.replayedAt, "and has kept no output")
}

func TestTerminal_InputKeepsItOpen(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.api.terminalIdle = 2 * time.Second

	_, admin := h.superadmin()

	conn, _, err := admin.dialExec(terminalRoute(h.server.ID), nil)
	require.NoError(t, err)

	term := &shellClient{t: t, conn: conn}

	// Typing every half second, for longer than the limit.
	for round := range 6 {
		time.Sleep(500 * time.Millisecond)
		term.send("echo round-" + string(rune('a'+round)) + "-done\n")
	}

	term.readUntil("round-f-done")
	term.send("exit\n")

	exit := term.readExit()
	assert.Equal(t, execMessageExit, exit.Type)
}

// A long build that prints as it goes is not cut off.
func TestTerminal_OutputKeepsItOpen(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.api.terminalIdle = 2 * time.Second

	_, admin := h.superadmin()

	conn, _, err := admin.dialExec(terminalRoute(h.server.ID), nil)
	require.NoError(t, err)

	term := &shellClient{t: t, conn: conn}

	// Prints for twice the limit, then ends by itself.
	term.send("for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do echo tick-$i; sleep 0.2; done; exit\n")

	exit := term.readExit()
	assert.Equal(t, execMessageExit, exit.Type, "the terminal was closed while it printed")
	assert.Contains(t, term.output.String(), "tick-20")
	assert.Empty(t, term.warnings)
}

func TestDocker_ExecIsRecordedAsASession(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	who, admin := h.superadmin()
	name := h.runContainer(admin, nil)

	conn, _, err := admin.dialExec(h.dockerRoute("/containers/"+name+"/exec"), nil)
	require.NoError(t, err)

	term := &shellClient{t: t, conn: conn}
	term.send("exit\n")
	term.readExit()

	sessions := h.awaitEnded(h.server.ID, 1)
	assert.Equal(t, "exec", sessions[0].Kind)
	assert.Equal(t, name, sessions[0].ContainerID)
	assert.Equal(t, who.email, sessions[0].UserEmail)

	raw, err := json.Marshal(sessions[0])
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "exit", "what was typed is not part of the record")
}

func TestTerminal_RecordOutlivesTheUserAndARestart(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	who, trusted := h.member(admin, "leaver@example.com", "terminal.open")

	conn, _, err := trusted.dialExec(terminalRoute(h.server.ID), nil)
	require.NoError(t, err)

	term := &shellClient{t: t, conn: conn}
	term.id()

	// Kaze stops while the shell is open. The agent keeps the shell, so
	// the next start leaves its record open.
	restarted := terminal.New(h.pool, h.hub)

	orphans, err := restarted.EndOrphans(t.Context())
	require.NoError(t, err)
	assert.Zero(t, orphans)

	require.NoError(t, conn.Close(websocket.StatusNormalClosure, ""))
	require.Len(t, h.sessionsOf(h.server.ID), 1)
	assert.Nil(t, h.sessionsOf(h.server.ID)[0].EndedAt)

	// Deleting the account ends the shell at once, and the record still
	// says whose it was.
	admin.delete("/users/" + who.id.String()).expect(http.StatusNoContent)

	sessions := h.awaitEnded(h.server.ID, 1)
	assert.Nil(t, sessions[0].UserID)
	assert.Equal(t, "leaver@example.com", sessions[0].UserEmail)
	assert.False(t, sessions[0].EndedAt.Before(sessions[0].StartedAt))
}
