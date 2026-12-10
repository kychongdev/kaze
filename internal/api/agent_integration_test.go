//go:build integration

package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/agent"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	routeEnroll  = "/agent/enroll"
	routeConnect = "/agent/connect"
)

// dialAgent makes the request an agent connects with, by hand. It returns
// the WebSocket when Kaze let the agent in, and the status and headers of
// the answer either way.
func (h *harness) dialAgent(credential string, protocol int) (conn *websocket.Conn, status int, header http.Header) {
	h.t.Helper()

	request := http.Header{}
	request.Set(tunnel.HeaderProtocol, strconv.Itoa(protocol))
	request.Set(tunnel.HeaderAgentVersion, "by-hand")

	if credential != "" {
		request.Set("Authorization", "Bearer "+credential)
	}

	target := "ws" + strings.TrimPrefix(h.baseURL, "http") + BasePath + routeConnect

	//nolint:bodyclose // the library owns the body: it is the connection on success and closed on failure
	conn, reply, err := websocket.Dial(h.t.Context(), target, &websocket.DialOptions{HTTPHeader: request})
	if reply != nil {
		status = reply.StatusCode
		header = reply.Header
	}

	if err != nil {
		require.NotNil(h.t, reply, "the request did not reach the API: %v", err)

		return nil, status, header
	}

	h.t.Cleanup(func() { _ = conn.CloseNow() })

	return conn, status, header
}

// connectByHand connects as an agent whose Docker is not running: it
// refuses every stream. It returns the agent's end of the tunnel.
func (h *harness) connectByHand(credential string) *tunnel.Session {
	h.t.Helper()

	conn, status, _ := h.dialAgent(credential, tunnel.ProtocolVersion)
	require.Equal(h.t, http.StatusSwitchingProtocols, status)

	ctx := context.WithoutCancel(h.t.Context())

	session, err := tunnel.NewClient(websocket.NetConn(ctx, conn, websocket.MessageBinary), h.logger)
	require.NoError(h.t, err)

	served := make(chan struct{})

	go func() {
		defer close(served)

		_ = session.Serve(ctx, func(_ context.Context, stream *tunnel.Incoming) {
			_ = stream.Refuse("Docker is not reachable on this server.")
		})
	}()

	h.t.Cleanup(func() {
		_ = session.Close()

		<-served
	})

	return session
}

// serverByName returns one server from the list the client may see.
func (h *harness) serverByName(browser *client, name string) (openapi.Server, bool) {
	h.t.Helper()

	var servers []openapi.Server

	browser.get("/servers").expect(http.StatusOK).decode(&servers)

	index := slices.IndexFunc(servers, func(server openapi.Server) bool { return server.Name == name })
	if index < 0 {
		return openapi.Server{}, false
	}

	return servers[index], true
}

func TestAgent_Enroll(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	tokensRoute := "/groups/" + h.group.ID.String() + "/enrollment-tokens"

	// Seeing servers is not adding them.
	_, viewer := h.member(admin, "viewer@example.com", "server.view")
	viewer.post(tokensRoute, map[string]any{"server_name": "web-1"}).problem(http.StatusForbidden)

	var other openapi.Group

	admin.post("/groups", map[string]any{"name": "Other"}).expect(http.StatusCreated).decode(&other)

	outsider := h.createUser(admin, "outsider@example.com", false)
	h.setAccess(admin, outsider, []grant{{groupID: other.Id, permission: "server.enroll"}})
	assert.Equal(t, "No such group.", h.login(outsider).post(tokensRoute, map[string]any{"server_name": "web-1"}).problem(http.StatusNotFound))

	admin.post(tokensRoute, map[string]any{"server_name": ""}).problem(http.StatusBadRequest)
	admin.post(tokensRoute, map[string]any{"server_name": "local"}).problem(http.StatusConflict)
	admin.post("/groups/"+uuid.NewString()+"/enrollment-tokens", map[string]any{"server_name": "web-1"}).
		problem(http.StatusNotFound)

	var token openapi.EnrollmentToken

	admin.post(tokensRoute, map[string]any{"server_name": "web-1", "kaze_host": true}).
		expect(http.StatusCreated).decode(&token)
	require.NotEmpty(t, token.Token)
	assert.Equal(t, "web-1", token.ServerName)
	assert.Equal(t, h.group.ID, token.GroupId)
	assert.Nil(t, token.ServerId)
	assert.WithinDuration(t, h.clock.Now().Add(time.Hour), token.ExpiresAt, time.Minute)

	// A token is a promise, not a server.
	_, isListed := h.serverByName(admin, "web-1")
	require.False(t, isListed)

	// Wrong tokens are turned away, in the same words whatever is wrong
	// with them.
	visitor := h.newClient()
	wrong := strings.Repeat("x", 43)

	assert.Equal(
		t,
		"This enrollment token is not valid or has expired.",
		visitor.post(routeEnroll, map[string]any{"token": wrong}).problem(http.StatusUnauthorized),
	)
	visitor.post(routeEnroll, map[string]any{"token": "short"}).problem(http.StatusBadRequest)
	visitor.post(routeEnroll, map[string]any{}).problem(http.StatusBadRequest)

	// The agent's own enrollment, through the real endpoint.
	cfg := h.enrollWith(token.Token, false)
	assert.Equal(t, h.baseURL, cfg.ServerURL)
	assert.NotEmpty(t, cfg.Credential)
	assert.NotEqual(t, token.Token, cfg.Credential)

	enrolled, isListed := h.serverByName(admin, "web-1")
	require.True(t, isListed)
	assert.Equal(t, cfg.ServerID, enrolled.Id)
	assert.Equal(t, h.group.ID, enrolled.GroupId)
	assert.Equal(t, openapi.ServerStatusOffline, enrolled.Status, "enrolled, but its agent is not running yet")
	assert.True(t, enrolled.IsKazeHost)
	assert.Equal(t, "test", enrolled.AgentVersion)
	assert.NotEmpty(t, enrolled.Arch)
	assert.Nil(t, enrolled.LastSeenAt)

	serverRoute := "/servers/" + enrolled.Id.String()
	assert.Equal(t, "The server is offline.", admin.get(serverRoute+"/docker/info").problem(http.StatusServiceUnavailable))

	// The token worked once.
	visitor.post(routeEnroll, map[string]any{"token": token.Token}).problem(http.StatusUnauthorized)

	// The agent starts: the server is online, and Kaze learns from its
	// Docker what kind of machine it is.
	h.startAgent(cfg)
	h.awaitStatus(cfg.ServerID, hub.StatusOnline)

	require.Eventually(t, func() bool {
		server, _ := h.serverByName(admin, "web-1")

		return server.Status == openapi.ServerStatusOnline && server.DockerVersion != "" && server.LastSeenAt != nil
	}, waitFor, waitCheck)

	admin.get(serverRoute + "/docker/info").expect(http.StatusOK)
	viewer.get(serverRoute).expect(http.StatusOK)

	// Who made the token is in the audit log; the token is not.
	created := h.auditEntries(admin, "server.enrollment_token")
	require.Len(t, created, 4)
	assert.Equal(t, openapi.Ok, created[0].Result)
	assert.Equal(t, "group:"+h.group.ID.String(), created[0].Target)
	assert.Equal(t, "web-1", created[0].Detail["server_name"])
	assert.Equal(t, true, created[0].Detail["kaze_host"])
	assert.Equal(t, openapi.Denied, created[len(created)-1].Result)

	// A server that joined is in the audit log, with no user: nobody was
	// logged in. Wrong tokens are not, or anyone could fill the log.
	joined := h.auditEntries(admin, "server.enroll")
	require.Len(t, joined, 1)
	assert.Equal(t, openapi.Ok, joined[0].Result)
	assert.Empty(t, joined[0].UserEmail)
	assert.Equal(t, "server:"+cfg.ServerID.String(), joined[0].Target)
	assert.Equal(t, "web-1", joined[0].Detail["name"])
	assert.Equal(t, true, joined[0].Detail["new_server"])
	require.NotNil(t, joined[0].ServerId)
	assert.Equal(t, cfg.ServerID, *joined[0].ServerId)
	require.NotNil(t, joined[0].GroupId)
	assert.Equal(t, h.group.ID, *joined[0].GroupId)

	everything := string(admin.get("/audit?limit=500").body)
	assert.NotContains(t, everything, token.Token)
	assert.NotContains(t, everything, cfg.Credential)
}

func TestAgent_EnrollNameTakenInTheMeantime(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	tokensRoute := "/groups/" + h.group.ID.String() + "/enrollment-tokens"

	var first, second openapi.EnrollmentToken

	admin.post(tokensRoute, map[string]any{"server_name": "web-1"}).expect(http.StatusCreated).decode(&first)
	admin.post(tokensRoute, map[string]any{"server_name": "web-1"}).expect(http.StatusCreated).decode(&second)

	h.enrollWith(first.Token, false)

	// The agent is told why, in words it can show its operator.
	_, err := agent.Enroll(t.Context(), agent.EnrollParams{
		ServerURL:  h.baseURL,
		Token:      second.Token,
		ConfigPath: t.TempDir() + "/agent.json",
	})

	refused, isRefused := errors.AsType[*agent.RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.Equal(t, http.StatusConflict, refused.Status)
	assert.Equal(t, "Another server already has this name.", refused.Detail)

	failed := h.auditEntries(admin, "server.enroll")
	require.Len(t, failed, 2)
	assert.Equal(t, openapi.Error, failed[0].Result)
}

func TestAgent_ConnectNeedsACredential(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	const refused = "The agent credential is not valid. Enroll the server again."

	// No credential, a made-up one, and a logged-in superadmin: none of
	// them is an agent.
	reply := h.newClient().get(routeConnect)
	assert.Equal(t, refused, reply.problem(http.StatusUnauthorized))
	assert.Equal(t, "Bearer", reply.header.Get("WWW-Authenticate"))

	assert.Equal(t, refused, admin.get(routeConnect).problem(http.StatusUnauthorized))

	_, status, _ := h.dialAgent(strings.Repeat("x", 43), tunnel.ProtocolVersion)
	assert.Equal(t, http.StatusUnauthorized, status)

	_, status, _ = h.dialAgent(strings.Repeat("x", 5000), tunnel.ProtocolVersion)
	assert.Equal(t, http.StatusUnauthorized, status)

	// Other ways to write the header are not accepted either.
	for _, value := range []string{h.agentConfig.Credential, "Basic " + h.agentConfig.Credential, "Bearer ", "bearer " + h.agentConfig.Credential} {
		reply := h.newClient().do(http.MethodGet, routeConnect, nil, http.Header{"Authorization": []string{value}})
		reply.problem(http.StatusUnauthorized)
	}

	// The right credential, but not as a WebSocket.
	reply = h.newClient().do(http.MethodGet, routeConnect, nil, http.Header{
		"Authorization": []string{"Bearer " + h.agentConfig.Credential},
	})
	assert.Equal(t, "This endpoint needs a WebSocket connection.", reply.problem(http.StatusUpgradeRequired))

	// A credential opens the agent's endpoint and nothing else.
	reply = h.newClient().do(http.MethodGet, "/servers", nil, http.Header{
		"Authorization": []string{"Bearer " + h.agentConfig.Credential},
	})
	reply.problem(http.StatusUnauthorized)

	// None of this was written to the audit log, and the local server's
	// agent was not disturbed.
	assert.NotContains(t, string(admin.get("/audit?limit=500").body), "ConnectAgent")
	assert.Equal(t, hub.StatusOnline, h.hub.Status(h.server.ID))
}

func TestAgent_OutdatedProtocol(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	old := h.enrollServer("old")

	// An agent that speaks a version Kaze does not, older or newer, is
	// turned away and told which version Kaze speaks. Version 0 does not
	// exist: the spec refuses it like any other bad header.
	refused := []int{tunnel.ProtocolVersion + 1}
	if tunnel.MinProtocolVersion > 1 {
		refused = append(refused, tunnel.MinProtocolVersion-1)
	}

	for _, protocol := range refused {
		_, status, header := h.dialAgent(old.Credential, protocol)
		require.Equal(t, http.StatusUpgradeRequired, status, "protocol %d", protocol)
		assert.Equal(t, strconv.Itoa(tunnel.ProtocolVersion), header.Get(tunnel.HeaderProtocol))
	}

	// The dashboard can say why the server is not online.
	server, isListed := h.serverByName(admin, "old")
	require.True(t, isListed)
	assert.Equal(t, openapi.ServerStatusAgentOutdated, server.Status)
	admin.get("/servers/" + server.Id.String() + "/docker/info").problem(http.StatusServiceUnavailable)

	// Once a compatible agent connects it is an ordinary server again.
	h.startAgent(old)
	h.awaitStatus(old.ServerID, hub.StatusOnline)

	server, _ = h.serverByName(admin, "old")
	assert.Equal(t, openapi.ServerStatusOnline, server.Status)

	// The hub knows which version it speaks.
	protocol, isConnected := h.hub.Protocol(old.ServerID)
	assert.True(t, isConnected)
	assert.Equal(t, tunnel.ProtocolVersion, protocol)
}

func TestAgent_ReconnectAndReplace(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	serverRoute := "/servers/" + h.server.ID.String()

	var before openapi.Server

	admin.get(serverRoute).expect(http.StatusOK).decode(&before)
	require.Equal(t, openapi.ServerStatusOnline, before.Status)
	require.NotNil(t, before.LastSeenAt)

	// The agent goes away: the server is offline at once, and "last seen"
	// is the moment it left.
	h.stopAgent()
	h.awaitStatus(h.server.ID, hub.StatusOffline)

	var offline openapi.Server

	require.Eventually(t, func() bool {
		admin.get(serverRoute).expect(http.StatusOK).decode(&offline)

		return offline.Status == openapi.ServerStatusOffline && offline.LastSeenAt != nil && offline.LastSeenAt.After(*before.LastSeenAt)
	}, waitFor, waitCheck)

	assert.Equal(t, "The server is offline.", admin.get(serverRoute+"/docker/containers").problem(http.StatusServiceUnavailable))

	// An agent whose Docker is not running is online all the same. Docker
	// calls say so instead of failing in some odd way.
	first := h.connectByHand(h.agentConfig.Credential)
	h.awaitStatus(h.server.ID, hub.StatusOnline)

	detail := admin.get(serverRoute + "/docker/containers").problem(http.StatusServiceUnavailable)
	assert.Equal(t, "Docker: the Docker daemon did not answer.", detail)

	// A second connection of the same server takes over, so an agent that
	// comes back is never locked out by its own dead connection.
	second := h.connectByHand(h.agentConfig.Credential)

	select {
	case <-first.Done():
	case <-time.After(waitFor):
		require.FailNow(t, "the replaced connection was left open")
	}

	assert.Equal(t, hub.StatusOnline, h.hub.Status(h.server.ID))
	assert.False(t, second.IsClosed())

	// The real agent returns and Docker works again.
	h.startAgent(h.agentConfig)

	require.Eventually(t, func() bool {
		return admin.get(serverRoute+"/docker/containers").status == http.StatusOK
	}, waitFor, waitCheck)
}

func TestAgent_RotateCredential(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	serverRoute := "/servers/" + h.server.ID.String()
	rotateRoute := serverRoute + "/rotate-credential"

	_, viewer := h.member(admin, "viewer@example.com", "server.view")
	viewer.post(rotateRoute, nil).problem(http.StatusForbidden)
	assert.Equal(t, hub.StatusOnline, h.hub.Status(h.server.ID), "a refused request changes nothing")

	var token openapi.EnrollmentToken

	admin.post(rotateRoute, nil).expect(http.StatusOK).decode(&token)
	require.NotEmpty(t, token.Token)
	require.NotNil(t, token.ServerId)
	assert.Equal(t, h.server.ID, *token.ServerId)
	assert.Equal(t, "local", token.ServerName)

	// The agent is cut off at once and cannot come back with what it has.
	h.awaitStatus(h.server.ID, hub.StatusOffline)
	admin.get(serverRoute + "/docker/info").problem(http.StatusServiceUnavailable)

	_, status, _ := h.dialAgent(h.agentConfig.Credential, tunnel.ProtocolVersion)
	assert.Equal(t, http.StatusUnauthorized, status)

	h.stopAgent()

	// Enrolling again with the token brings the same server back, with a
	// credential of its own.
	renewed := h.enrollWith(token.Token, true)
	assert.Equal(t, h.server.ID, renewed.ServerID)
	assert.NotEqual(t, h.agentConfig.Credential, renewed.Credential)

	h.startAgent(renewed)
	h.awaitStatus(h.server.ID, hub.StatusOnline)
	admin.get(serverRoute + "/docker/info").expect(http.StatusOK)

	var servers []openapi.Server

	admin.get("/servers").expect(http.StatusOK).decode(&servers)
	assert.Len(t, servers, 1)

	_, status, _ = h.dialAgent(h.agentConfig.Credential, tunnel.ProtocolVersion)
	assert.Equal(t, http.StatusUnauthorized, status, "the old credential stays dead")

	rotated := h.auditEntries(admin, "server.rotate_credential")
	require.Len(t, rotated, 2)
	assert.Equal(t, openapi.Ok, rotated[0].Result)
	assert.Equal(t, "server:"+h.server.ID.String(), rotated[0].Target)
	assert.Equal(t, openapi.Denied, rotated[1].Result)

	joined := h.auditEntries(admin, "server.enroll")
	require.Len(t, joined, 1)
	assert.Equal(t, false, joined[0].Detail["new_server"])

	everything := string(admin.get("/audit?limit=500").body)
	assert.NotContains(t, everything, token.Token)
	assert.NotContains(t, everything, renewed.Credential)
}

func TestAgent_RemovedServerIsDisconnected(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	admin.delete("/servers/" + h.server.ID.String()).expect(http.StatusNoContent)

	// Its agent is disconnected and its credential is worth nothing.
	h.awaitStatus(h.server.ID, hub.StatusOffline)

	_, status, _ := h.dialAgent(h.agentConfig.Credential, tunnel.ProtocolVersion)
	assert.Equal(t, http.StatusUnauthorized, status)

	var servers []openapi.Server

	admin.get("/servers").expect(http.StatusOK).decode(&servers)
	assert.Empty(t, servers)
}

func TestAgent_EnrollIsRateLimited(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	visitor := h.newClient()
	wrong := map[string]any{"token": strings.Repeat("x", 43)}

	for range defaultAuthRateLimit {
		visitor.post(routeEnroll, wrong).problem(http.StatusUnauthorized)
	}

	visitor.post(routeEnroll, wrong).problem(http.StatusTooManyRequests)
}

// Kaze stops: every agent is disconnected and none gets back in, so the
// process can end.
func TestAgent_HubShutdown(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	h.hub.Close()
	assert.Equal(t, hub.StatusOffline, h.hub.Status(h.server.ID))

	// The agent keeps trying and is turned away each time: the hub takes
	// no new sessions.
	time.Sleep(5 * agentMaxBackoff)
	assert.Equal(t, hub.StatusOffline, h.hub.Status(h.server.ID))
}
