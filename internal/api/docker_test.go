package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/identity"
)

// TestLoadSpec_DockerOperations pins down who may call the operations that
// control servers. A change here is a security decision.
func TestLoadSpec_DockerOperations(t *testing.T) {
	t.Parallel()

	_, operations, err := loadSpec(t.Context())
	require.NoError(t, err)

	// Everything about a server, its Docker daemon or a registry login
	// needs a permission in the server's group. None of it is open to
	// everyone who is logged in.
	scoped := 0

	for id, op := range operations {
		isScoped := strings.HasPrefix(op.route, serverRoutePrefix) ||
			strings.Contains(op.route, "/registries") ||
			op.route == "/servers" || op.route == "/ports"
		if !isScoped {
			continue
		}

		scoped++

		assert.Equal(t, accessPermission, op.access, "%s must need a permission", id)
		assert.NotEmpty(t, op.permissions, "%s names no permission", id)
	}

	assert.Greater(t, scoped, 40, "the Docker operations are missing from the spec")

	tests := []struct {
		id          string
		permission  access.Permission
		auditAction string
	}{
		{id: "ExecContainer", permission: access.ContainerExec, auditAction: "container.exec"},
		{id: "CreateContainer", permission: access.ContainerCreate, auditAction: "container.create"},
		{id: "RecreateContainer", permission: access.ContainerEdit, auditAction: "container.recreate"},
		{id: "RemoveContainer", permission: access.ContainerRemove, auditAction: "container.remove"},
		{id: "StreamContainerLogs", permission: access.ContainerLogs},
		{id: "InspectContainer", permission: access.ContainerView},
		{id: "PullImage", permission: access.ImagePull, auditAction: "image.pull"},
		{id: "RemoveImage", permission: access.ImageRemove, auditAction: "image.remove"},
		{id: "PruneDocker", permission: access.SystemPrune, auditAction: "docker.prune"},
		{id: "PruneVolumes", permission: access.SystemPrune, auditAction: "volume.prune"},
		{id: "RemoveVolume", permission: access.VolumeRemove, auditAction: "volume.remove"},
		{id: "ListRegistries", permission: access.RegistryView},
		{id: "CreateRegistry", permission: access.RegistryManage, auditAction: "registry.create"},
		{id: "UpdateRegistry", permission: access.RegistryManage, auditAction: "registry.update"},
		{id: "DeleteRegistry", permission: access.RegistryManage, auditAction: "registry.delete"},
		{id: "DeleteServer", permission: access.ServerRemove, auditAction: "server.remove"},
		{id: "CreateEnrollmentToken", permission: access.ServerEnroll, auditAction: "server.enrollment_token"},
		{id: "RotateAgentCredential", permission: access.ServerEnroll, auditAction: "server.rotate_credential"},
		{id: "ListPublishedPorts", permission: access.ContainerView},
	}

	for _, test := range tests {
		t.Run(test.id, func(t *testing.T) {
			t.Parallel()

			op, isKnown := operations[test.id]
			require.True(t, isKnown, "not in the spec")
			assert.Equal(t, []access.Permission{test.permission}, op.permissions)
			assert.Equal(t, test.auditAction, op.auditAction)
		})
	}
}

// TestLoadSpec_AgentOperations pins down the two operations a server's
// agent calls. Neither is for users.
func TestLoadSpec_AgentOperations(t *testing.T) {
	t.Parallel()

	_, operations, err := loadSpec(t.Context())
	require.NoError(t, err)

	// Enrolling needs no login, because the server that joins has none
	// yet. Every server that joined is in the audit log.
	enroll, isKnown := operations["EnrollAgent"]
	require.True(t, isKnown)
	assert.Equal(t, accessPublic, enroll.access)
	assert.Equal(t, "server.enroll", enroll.auditAction)
	assert.True(t, credentialOperations["EnrollAgent"], "guessing tokens must be slowed down like guessing passwords")

	// The tunnel is opened with the agent's credential, never by a user.
	connect, isKnown := operations["ConnectAgent"]
	require.True(t, isKnown)
	assert.Equal(t, accessAgent, connect.access)
	assert.Empty(t, connect.permissions)
	assert.Equal(t, "/agent/connect", connect.route)
}

// No user gets through the user check of an agent operation, whatever
// they are. The agent's credential is checked somewhere else.
func TestIsAllowed_AgentOperationsAreNotForUsers(t *testing.T) {
	t.Parallel()

	server := &Server{}
	op := &operation{id: "ConnectAgent", access: accessAgent}

	for _, user := range []identity.User{{}, {IsSuperadmin: true}} {
		isAllowed, err := server.isAllowed(t.Context(), user, op)
		require.NoError(t, err)
		assert.False(t, isAllowed)
	}

	isAllowed, err := server.isAllowed(t.Context(), identity.User{IsSuperadmin: true}, &operation{access: accessUnknown})
	require.NoError(t, err)
	assert.False(t, isAllowed)
}

func TestCheckUpgrade(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		upgrade  string
		origin   string
		expected int
	}{
		{name: "a client that is not a browser", upgrade: "websocket"},
		{name: "the dashboard itself", upgrade: "WebSocket", origin: "https://kaze.example.com"},
		{name: "host names ignore case", upgrade: "websocket", origin: "https://KAZE.example.com"},
		{name: "not a websocket request", expected: http.StatusUpgradeRequired},
		{name: "another upgrade", upgrade: "h2c", expected: http.StatusUpgradeRequired},
		{name: "another site", upgrade: "websocket", origin: "https://evil.example", expected: http.StatusForbidden},
		{name: "another port", upgrade: "websocket", origin: "https://kaze.example.com:8443", expected: http.StatusForbidden},
		{
			name:     "a site that only starts the same",
			upgrade:  "websocket",
			origin:   "https://kaze.example.com.evil.example",
			expected: http.StatusForbidden,
		},
		{name: "a sandboxed page", upgrade: "websocket", origin: "null", expected: http.StatusForbidden},
		{name: "not an origin", upgrade: "websocket", origin: "://", expected: http.StatusForbidden},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://kaze.example.com/exec", nil)
			if test.upgrade != "" {
				request.Header.Set("Upgrade", test.upgrade)
			}

			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}

			err := checkUpgrade(request)
			if test.expected == 0 {
				require.NoError(t, err)

				return
			}

			status, detail, isKnown := problemFor(err)
			assert.True(t, isKnown)
			assert.Equal(t, test.expected, status)
			assert.NotEmpty(t, detail)
		})
	}

	t.Run("no request at all", func(t *testing.T) {
		t.Parallel()

		require.Error(t, checkUpgrade(nil))
	})
}

func TestApplyControl_Refuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		message string
	}{
		{name: "not json", message: "resize"},
		{name: "empty", message: ""},
		{name: "unknown type", message: `{"type":"signal","cols":80,"rows":24}`},
		{name: "exit is for the server to send", message: `{"type":"exit","code":0}`},
		{name: "no size", message: `{"type":"resize"}`},
		{name: "zero columns", message: `{"type":"resize","cols":0,"rows":24}`},
		{name: "negative rows", message: `{"type":"resize","cols":80,"rows":-1}`},
		{name: "too wide", message: `{"type":"resize","cols":1001,"rows":24}`},
		{name: "too tall", message: `{"type":"resize","cols":80,"rows":100000}`},
		{name: "not a number", message: `{"type":"resize","cols":"80","rows":24}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			// A refused message never reaches the session, so none is needed.
			assert.False(t, applyControl(t.Context(), nil, []byte(test.message)))
		})
	}
}

func TestToTerminalSide(t *testing.T) {
	t.Parallel()

	assert.Equal(t, uint(132), toTerminalSide(132))
	assert.Equal(t, uint(1), toTerminalSide(1))
	assert.Equal(t, uint(maxTerminalSide), toTerminalSide(maxTerminalSide))
	assert.Equal(t, uint(defaultTerminalCols), toTerminalSide(0))
	assert.Equal(t, uint(defaultTerminalCols), toTerminalSide(-5))
	assert.Equal(t, uint(defaultTerminalCols), toTerminalSide(maxTerminalSide+1))
}

func TestPortName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		port     docker.Port
		expected string
	}{
		{
			name:     "fixed port on every address",
			port:     docker.Port{ContainerPort: 80, Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 8080},
			expected: "0.0.0.0:8080->80/tcp",
		},
		{
			name:     "no address means every address",
			port:     docker.Port{ContainerPort: 53, Protocol: "udp"},
			expected: "0.0.0.0:any->53/udp",
		},
		{
			name:     "ipv6",
			port:     docker.Port{ContainerPort: 443, Protocol: "tcp", HostIP: "::", HostPort: 443},
			expected: ":::443->443/tcp",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, test.expected, portName(test.port))
		})
	}
}

func TestChangedFields(t *testing.T) {
	t.Parallel()

	assert.Empty(t, changedFields(docker.Edit{}))
	assert.NotNil(t, changedFields(docker.Edit{}), "the audit log shows an empty list, not null")

	image := "nginx:2"
	env := []string{"SECRET=value"}

	assert.Equal(t, []string{"image", "env"}, changedFields(docker.Edit{Image: &image, Env: &env}))
	assert.Equal(
		t,
		[]string{"image", "env", "ports", "mounts", "restart_policy"},
		changedFields(docker.Edit{
			Image:   &image,
			Env:     &env,
			Ports:   &[]docker.Port{},
			Mounts:  &[]docker.Mount{},
			Restart: &docker.RestartPolicy{},
		}),
	)
}

func newStreamServer() *Server {
	return &Server{logger: slog.New(slog.DiscardHandler)}
}

func TestStream_SendsMessages(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()

	response := newStreamServer().stream(t.Context(), func(send sendFunc) error {
		if err := send("log", map[string]string{"text": "line one\nstill line one"}); err != nil {
			return err
		}

		return send(eventEnd, struct{}{})
	})
	require.NoError(t, response.serve(recorder))

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	assert.Equal(t, "no", recorder.Header().Get("X-Accel-Buffering"))
	assert.True(t, recorder.Flushed)
	// A line break inside a value must not end the message: JSON keeps it
	// on one line.
	assert.Equal(
		t,
		"event: log\ndata: {\"text\":\"line one\\nstill line one\"}\n\nevent: end\ndata: {}\n\n",
		recorder.Body.String(),
	)
}

func TestStream_FailureBeforeTheFirstMessage(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	missing := &docker.Error{Kind: docker.KindNotFound, Message: "no such container"}

	response := newStreamServer().stream(t.Context(), func(sendFunc) error { return missing })

	// Nothing was sent yet, so the error goes back to be answered like any
	// other failed request.
	require.ErrorIs(t, response.serve(recorder), missing)
	assert.Empty(t, recorder.Body.String())
	assert.Empty(t, recorder.Header().Get("Content-Type"))
}

func TestStream_FailureAfterTheFirstMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected string
	}{
		{
			name:     "an error the user can act on",
			err:      &docker.Error{Kind: docker.KindNotFound, Message: "no such container"},
			expected: `{"type":"about:blank","title":"Not Found","status":404,"detail":"Docker: no such container."}`,
		},
		{
			// What went wrong inside the server is logged, not sent.
			name:     "an internal error",
			err:      errors.New("dial tcp 10.0.0.5:5432: connection refused"),
			expected: `{"type":"about:blank","title":"Internal Server Error","status":500}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			recorder := httptest.NewRecorder()

			response := newStreamServer().stream(t.Context(), func(send sendFunc) error {
				if err := send("progress", struct{}{}); err != nil {
					return err
				}

				return test.err
			})
			require.NoError(t, response.serve(recorder))

			assert.Equal(t, "event: progress\ndata: {}\n\nevent: error\ndata: "+test.expected+"\n\n", recorder.Body.String())
		})
	}
}

func TestStream_CancelledRequestGetsNoErrorMessage(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	recorder := httptest.NewRecorder()

	response := newStreamServer().stream(ctx, func(send sendFunc) error {
		if err := send("stats", struct{}{}); err != nil {
			return err
		}

		cancel()

		return ctx.Err()
	})
	require.NoError(t, response.serve(recorder))

	assert.Equal(t, "event: stats\ndata: {}\n\n", recorder.Body.String())
}

// brokenWriter is a client that has gone away: every write fails.
type brokenWriter struct {
	header http.Header
}

func (w *brokenWriter) Header() http.Header { return w.header }

func (w *brokenWriter) WriteHeader(int) {}

func (w *brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestStream_ClientThatWentAway(t *testing.T) {
	t.Parallel()

	var sendErr error

	response := newStreamServer().stream(t.Context(), func(send sendFunc) error {
		sendErr = send("log", struct{}{})

		return sendErr
	})

	// The work is told, so it can stop. Nobody is left to answer.
	require.NoError(t, response.serve(&brokenWriter{header: http.Header{}}))
	require.Error(t, sendErr)
}

func TestStream_UnencodableMessage(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	out := &eventWriter{w: recorder, controller: http.NewResponseController(recorder)}

	require.Error(t, out.send("log", make(chan int)))
	assert.False(t, out.hasStarted(), "a message that cannot be written must not open the stream")
	assert.False(t, out.isClientGone())
}

func TestEventWriter_Ping(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	out := &eventWriter{w: recorder, controller: http.NewResponseController(recorder)}

	require.NoError(t, out.ping())
	require.NoError(t, out.ping())

	// A ping is a comment: it opens the stream but is no message.
	assert.True(t, out.hasStarted())
	assert.Equal(t, ": ping\n\n: ping\n\n", recorder.Body.String())
	assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
}

func TestProblemFor_Docker(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected int
	}{
		{name: "not found", err: &docker.Error{Kind: docker.KindNotFound, Message: "x"}, expected: http.StatusNotFound},
		{name: "conflict", err: &docker.Error{Kind: docker.KindConflict, Message: "x"}, expected: http.StatusConflict},
		{name: "invalid", err: &docker.Error{Kind: docker.KindInvalid, Message: "x"}, expected: http.StatusBadRequest},
		{
			name:     "daemon not reachable",
			err:      &docker.Error{Kind: docker.KindUnavailable, Message: "x"},
			expected: http.StatusServiceUnavailable,
		},
		{name: "daemon failed", err: &docker.Error{Kind: docker.KindFailed, Message: "x"}, expected: http.StatusBadGateway},
		{name: "offline", err: docker.ErrOffline, expected: http.StatusServiceUnavailable},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			status, detail, isKnown := problemFor(test.err)
			assert.True(t, isKnown)
			assert.Equal(t, test.expected, status)
			assert.NotEmpty(t, detail)
		})
	}

	t.Run("a kind without a status is a server fault", func(t *testing.T) {
		t.Parallel()

		status, detail, isKnown := problemFor(&docker.Error{Kind: docker.KindUnknown, Message: "secret detail"})
		assert.False(t, isKnown)
		assert.Equal(t, http.StatusInternalServerError, status)
		assert.Empty(t, detail)
	})
}
