package hub

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// waitFor is how long a test waits for something that should happen at once.
const waitFor = 10 * time.Second

// fakeAPIVersion is the Docker API version the fake daemon reports.
const fakeAPIVersion = "1.50"

// streamListener hands tunnel streams to an http.Server as if they were
// accepted network connections.
type streamListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newStreamListener() *streamListener {
	return &streamListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *streamListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *streamListener) Close() error {
	l.once.Do(func() { close(l.done) })

	return nil
}

func (l *streamListener) Addr() net.Addr {
	return &net.UnixAddr{Name: "fake-docker", Net: "unix"}
}

// trackedConn tells its owner when the HTTP server is done with it.
type trackedConn struct {
	net.Conn

	closed chan struct{}
	once   sync.Once
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { close(c.closed) })

	return c.Conn.Close() //nolint:wrapcheck // a test double passes the error on as it is
}

// fakeAgent is the agent's end of a tunnel. It serves docker streams from a
// tiny HTTP server that answers like a Docker daemon's ping.
type fakeAgent struct {
	session *tunnel.Session
	// requests counts the HTTP requests the fake daemon answered.
	requests atomic.Int64
	// done is closed when the agent's side of the tunnel has ended.
	done chan struct{}
}

// connect starts a fake agent of the current protocol version and serves
// its tunnel through the hub. It returns the agent and a function that
// waits for hub.Serve to return.
func connect(
	ctx context.Context,
	t *testing.T,
	agents *Hub,
	serverID uuid.UUID,
	onReady func(context.Context),
) (*fakeAgent, func() error) {
	t.Helper()

	return connectSpeaking(ctx, t, agents, serverID, tunnel.ProtocolVersion, onReady)
}

// connectSpeaking is connect for an agent that speaks the given protocol
// version.
func connectSpeaking(
	ctx context.Context,
	t *testing.T,
	agents *Hub,
	serverID uuid.UUID,
	protocol int,
	onReady func(context.Context),
) (*fakeAgent, func() error) {
	t.Helper()

	kazeSide, agentSide := net.Pipe()

	session, err := tunnel.NewClient(agentSide, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	agent := &fakeAgent{session: session, done: make(chan struct{})}
	listener := newStreamListener()

	daemon := &http.Server{
		ReadHeaderTimeout: waitFor,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			agent.requests.Add(1)
			w.Header().Set("Api-Version", fakeAPIVersion)
			w.Header().Set("Ostype", "linux")
			_, _ = io.WriteString(w, "OK")
		}),
	}

	go func() { _ = daemon.Serve(listener) }()

	go func() {
		defer close(agent.done)

		_ = session.Serve(context.WithoutCancel(ctx), func(ctx context.Context, stream *tunnel.Incoming) {
			if stream.Type != tunnel.StreamDocker {
				_ = stream.Refuse("not served by the fake agent")

				return
			}

			conn, err := stream.Accept()
			if err != nil {
				return
			}

			tracked := &trackedConn{Conn: conn, closed: make(chan struct{})}

			select {
			case listener.conns <- tracked:
			case <-ctx.Done():
				return
			}

			// The stream is closed when this handler returns, so it stays
			// until the HTTP server has let go of the connection.
			select {
			case <-tracked.closed:
			case <-ctx.Done():
			}
		})
	}()

	t.Cleanup(func() {
		_ = session.Close()
		_ = daemon.Close()
	})

	served := make(chan error, 1)

	go func() { served <- agents.Serve(ctx, serverID, protocol, kazeSide, onReady) }()

	wait := func() error {
		t.Helper()

		select {
		case err := <-served:
			return err
		case <-time.After(waitFor):
			require.FailNow(t, "hub.Serve did not return")

			return nil
		}
	}

	return agent, wait
}

func newHub(t *testing.T, opts ...Option) *Hub {
	t.Helper()

	agents := New(slog.New(slog.DiscardHandler), opts...)
	t.Cleanup(agents.Close)

	return agents
}

func awaitStatus(t *testing.T, agents *Hub, serverID uuid.UUID, expected Status) {
	t.Helper()

	require.Eventually(t, func() bool { return agents.Status(serverID) == expected }, waitFor, 5*time.Millisecond,
		"the server did not become %v", expected)
}

// ping makes one Docker call for the server through the hub.
func ping(t *testing.T, agents *Hub, serverID uuid.UUID) (client.PingResult, error) {
	t.Helper()

	dockerClient, err := agents.Client(t.Context(), serverID)
	if err != nil {
		return client.PingResult{}, err
	}

	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()

	return dockerClient.Ping(ctx, client.PingOptions{}) //nolint:wrapcheck // the test looks at the client's own error
}

func TestHub_ServesDockerThroughTheTunnel(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()

	assert.Equal(t, StatusOffline, agents.Status(serverID))

	_, err := agents.Client(t.Context(), serverID)
	require.ErrorIs(t, err, docker.ErrOffline)

	agent, wait := connect(t.Context(), t, agents, serverID, nil)
	awaitStatus(t, agents, serverID, StatusOnline)
	assert.Equal(t, StatusOffline, agents.Status(uuid.New()), "only that server is online")

	// The Docker client's request travels through a tunnel stream to the
	// fake daemon behind the agent.
	result, err := ping(t, agents, serverID)
	require.NoError(t, err)
	assert.Equal(t, fakeAPIVersion, result.APIVersion)
	assert.Positive(t, agent.requests.Load())

	// The agent goes away: the server is offline from that moment.
	require.NoError(t, agent.session.Close())
	require.ErrorIs(t, wait(), tunnel.ErrClosed)
	assert.Equal(t, StatusOffline, agents.Status(serverID))

	_, err = agents.Client(t.Context(), serverID)
	require.ErrorIs(t, err, docker.ErrOffline)
}

func TestHub_NewConnectionReplacesTheOldOne(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()

	first, waitFirst := connect(t.Context(), t, agents, serverID, nil)
	awaitStatus(t, agents, serverID, StatusOnline)

	_, err := ping(t, agents, serverID)
	require.NoError(t, err)

	servedByFirst := first.requests.Load()

	second, waitSecond := connect(t.Context(), t, agents, serverID, nil)

	// The first session is ended, and its end does not take the second
	// one's place in the hub away.
	require.Error(t, waitFirst())

	select {
	case <-first.done:
	case <-time.After(waitFor):
		require.FailNow(t, "the replaced agent was not disconnected")
	}

	assert.Equal(t, StatusOnline, agents.Status(serverID))

	_, err = ping(t, agents, serverID)
	require.NoError(t, err)
	assert.Positive(t, second.requests.Load(), "the new connection serves the server now")
	assert.Equal(t, servedByFirst, first.requests.Load())

	require.NoError(t, second.session.Close())
	require.Error(t, waitSecond())
	assert.Equal(t, StatusOffline, agents.Status(serverID))
}

func TestHub_Disconnect(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()
	other := uuid.New()

	agent, wait := connect(t.Context(), t, agents, serverID, nil)
	_, waitOther := connect(t.Context(), t, agents, other, nil)

	awaitStatus(t, agents, serverID, StatusOnline)
	awaitStatus(t, agents, other, StatusOnline)

	agents.Disconnect(serverID)
	agents.Disconnect(uuid.New()) // a server that is not connected: nothing happens

	require.Error(t, wait())
	assert.Equal(t, StatusOffline, agents.Status(serverID))
	assert.Equal(t, StatusOnline, agents.Status(other), "other servers stay connected")

	select {
	case <-agent.done:
	case <-time.After(waitFor):
		require.FailNow(t, "the agent's connection was not closed")
	}

	agents.Disconnect(other)
	require.Error(t, waitOther())
}

func TestHub_ServeEndsWhenCancelled(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()
	ctx, cancel := context.WithCancel(t.Context())

	_, wait := connect(ctx, t, agents, serverID, nil)
	awaitStatus(t, agents, serverID, StatusOnline)

	cancel()

	require.ErrorIs(t, wait(), context.Canceled)
	assert.Equal(t, StatusOffline, agents.Status(serverID))
}

func TestHub_OnReady(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()

	var (
		wasOnline atomic.Bool
		pingErr   atomic.Value
		finished  atomic.Bool
	)

	started := make(chan struct{})

	agent, wait := connect(t.Context(), t, agents, serverID, func(ctx context.Context) {
		// The server can be reached from inside the callback already.
		wasOnline.Store(agents.Status(serverID) == StatusOnline)

		if _, err := ping(t, agents, serverID); err != nil {
			pingErr.Store(err)
		}

		close(started)

		// Its context ends with the session.
		<-ctx.Done()
		finished.Store(true)
	})

	select {
	case <-started:
	case <-time.After(waitFor):
		require.FailNow(t, "onReady was not called")
	}

	assert.True(t, wasOnline.Load())
	assert.Nil(t, pingErr.Load())

	require.NoError(t, agent.session.Close())
	require.Error(t, wait())
	assert.True(t, finished.Load(), "Serve waits for onReady before it returns")
}

func TestHub_Outdated(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()

	agents.MarkOutdated(serverID)
	assert.Equal(t, StatusOutdated, agents.Status(serverID))

	_, err := agents.Client(t.Context(), serverID)
	require.ErrorIs(t, err, docker.ErrOffline, "an outdated agent is not connected")

	// A proper connection clears it.
	agent, wait := connect(t.Context(), t, agents, serverID, nil)
	awaitStatus(t, agents, serverID, StatusOnline)

	// A stray old agent of a server that is online does not change that.
	agents.MarkOutdated(serverID)
	assert.Equal(t, StatusOnline, agents.Status(serverID))

	require.NoError(t, agent.session.Close())
	require.Error(t, wait())
	assert.Equal(t, StatusOffline, agents.Status(serverID))

	agents.MarkOutdated(serverID)
	agents.Disconnect(serverID)
	assert.Equal(t, StatusOffline, agents.Status(serverID), "a removed server is forgotten")
}

func TestHub_Protocol(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()

	_, isConnected := agents.Protocol(serverID)
	assert.False(t, isConnected)

	// The hub keeps the version each agent speaks, while it is connected.
	const older = 7

	agent, wait := connectSpeaking(t.Context(), t, agents, serverID, older, nil)
	awaitStatus(t, agents, serverID, StatusOnline)

	version, isConnected := agents.Protocol(serverID)
	assert.True(t, isConnected)
	assert.Equal(t, older, version)

	// A new connection of the same server brings its own version.
	_, waitNewer := connect(t.Context(), t, agents, serverID, nil)
	require.Error(t, wait(), "the older session was replaced")

	version, _ = agents.Protocol(serverID)
	assert.Equal(t, tunnel.ProtocolVersion, version)

	require.NoError(t, agent.session.Close())
	agents.Disconnect(serverID)
	require.Error(t, waitNewer())

	_, isConnected = agents.Protocol(serverID)
	assert.False(t, isConnected)
}

// localConnector is a docker.Connector that counts how often it is asked.
type localConnector struct {
	calls atomic.Int64
	err   error
}

func (c *localConnector) Client(context.Context, uuid.UUID) (*client.Client, error) {
	c.calls.Add(1)

	return nil, c.err
}

func TestHub_OpenTerminal_NeedsAnAgent(t *testing.T) {
	t.Parallel()

	localID := uuid.New()
	agents := newHub(t, WithLocal(localID, &localConnector{}))
	size := tunnel.TerminalHeader{Cols: 80, Rows: 24}

	_, err := agents.OpenTerminal(t.Context(), uuid.New(), size)
	require.ErrorIs(t, err, docker.ErrOffline)

	// The development server is reached without an agent, and only an
	// agent can start a shell.
	_, err = agents.OpenTerminal(t.Context(), localID, size)
	require.ErrorIs(t, err, ErrNoAgent)
}

func TestHub_OpenTerminal_PassesTheAgentsRefusalOn(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()

	connect(t.Context(), t, agents, serverID, nil)
	awaitStatus(t, agents, serverID, StatusOnline)

	// The fake agent serves docker streams only, like an agent from before
	// the host terminal existed.
	_, err := agents.OpenTerminal(t.Context(), serverID, tunnel.TerminalHeader{Cols: 80, Rows: 24})

	_, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)
}

func TestHub_Local(t *testing.T) {
	t.Parallel()

	localID := uuid.New()
	errLocal := errors.New("asked the local connector")
	local := &localConnector{err: errLocal}
	agents := newHub(t, WithLocal(localID, local))

	// The development server needs no agent to be online.
	assert.Equal(t, StatusOnline, agents.Status(localID))

	_, err := agents.Client(t.Context(), localID)
	require.ErrorIs(t, err, errLocal)
	assert.Equal(t, int64(1), local.calls.Load())

	// Every other server still needs its agent.
	other := uuid.New()
	assert.Equal(t, StatusOffline, agents.Status(other))

	_, err = agents.Client(t.Context(), other)
	require.ErrorIs(t, err, docker.ErrOffline)
	assert.Equal(t, int64(1), local.calls.Load())

	// An agent that does connect for the local server takes over.
	agent, wait := connect(t.Context(), t, agents, localID, nil)

	require.Eventually(t, func() bool {
		_, err := ping(t, agents, localID)

		return err == nil
	}, waitFor, 5*time.Millisecond)
	assert.Positive(t, agent.requests.Load())

	require.NoError(t, agent.session.Close())
	require.Error(t, wait())
	assert.Equal(t, StatusOnline, agents.Status(localID))
}

func TestHub_Close(t *testing.T) {
	t.Parallel()

	agents := New(slog.New(slog.DiscardHandler))
	first := uuid.New()
	second := uuid.New()

	_, waitFirst := connect(t.Context(), t, agents, first, nil)
	_, waitSecond := connect(t.Context(), t, agents, second, nil)

	awaitStatus(t, agents, first, StatusOnline)
	awaitStatus(t, agents, second, StatusOnline)

	closed := make(chan struct{})

	go func() {
		agents.Close()
		close(closed)
	}()

	require.Error(t, waitFirst())
	require.Error(t, waitSecond())

	select {
	case <-closed:
	case <-time.After(waitFor):
		require.FailNow(t, "Close did not return")
	}

	assert.Equal(t, StatusOffline, agents.Status(first))

	// An agent that comes back during shutdown is turned away, and its
	// connection is closed.
	kazeSide, agentSide := net.Pipe()

	gone := make(chan error, 1)

	go func() {
		_, err := agentSide.Read(make([]byte, 1))
		gone <- err
	}()

	err := agents.Serve(t.Context(), first, tunnel.ProtocolVersion, kazeSide, nil)
	require.ErrorIs(t, err, ErrShutdown)

	select {
	case err := <-gone:
		require.Error(t, err)
	case <-time.After(waitFor):
		require.FailNow(t, "the connection was left open")
	}

	agents.Close() // closing twice is fine
}

func TestHub_StreamsFromAgentsAreRefused(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()

	agent, wait := connect(t.Context(), t, agents, serverID, nil)
	awaitStatus(t, agents, serverID, StatusOnline)

	// A hub without a metrics handler serves nothing an agent opens; the
	// agent must be told so instead of being left to wait.
	for _, kind := range []tunnel.StreamType{tunnel.StreamMetrics, tunnel.StreamDocker} {
		_, err := agent.session.Open(t.Context(), kind, nil)

		refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
		require.True(t, isRefused, "got %v", err)
		assert.Contains(t, refused.Reason, kind.String())
	}

	assert.Equal(t, StatusOnline, agents.Status(serverID), "a refused stream does not end the session")

	require.NoError(t, agent.session.Close())
	require.Error(t, wait())
}

func TestHub_HandsMetricsStreamsOver(t *testing.T) {
	t.Parallel()

	type received struct {
		serverID uuid.UUID
		line     string
	}

	lines := make(chan received, 1)

	agents := newHub(t, WithMetrics(func(_ context.Context, serverID uuid.UUID, stream net.Conn) error {
		line, err := bufio.NewReader(stream).ReadString('\n')
		lines <- received{serverID: serverID, line: line}

		return err
	}))
	serverID := uuid.New()

	agent, _ := connect(t.Context(), t, agents, serverID, nil)
	awaitStatus(t, agents, serverID, StatusOnline)

	stream, err := agent.session.Open(t.Context(), tunnel.StreamMetrics, nil)
	require.NoError(t, err)

	_, err = io.WriteString(stream, "a sample\n")
	require.NoError(t, err)

	select {
	case got := <-lines:
		assert.Equal(t, received{serverID: serverID, line: "a sample\n"}, got)
	case <-time.After(waitFor):
		require.FailNow(t, "the metrics stream was not handed over")
	}

	// Other kinds of stream are still refused.
	_, err = agent.session.Open(t.Context(), tunnel.StreamDocker, nil)

	_, isRefused := errors.AsType[*tunnel.RefusedError](err)
	assert.True(t, isRefused, "got %v", err)
}

func TestHub_OneMetricsStreamPerAgent(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	agents := newHub(t, WithMetrics(func(context.Context, uuid.UUID, net.Conn) error {
		<-release

		return nil
	}))
	serverID := uuid.New()

	agent, _ := connect(t.Context(), t, agents, serverID, nil)
	awaitStatus(t, agents, serverID, StatusOnline)

	first, err := agent.session.Open(t.Context(), tunnel.StreamMetrics, nil)
	require.NoError(t, err)

	// security: an agent that was broken into must not be able to make
	// Kaze serve any number of streams.
	for range 3 {
		_, err = agent.session.Open(t.Context(), tunnel.StreamMetrics, nil)

		refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
		require.True(t, isRefused, "got %v", err)
		assert.Equal(t, ReasonOneMetricsStream, refused.Reason)
	}

	// Once the first has ended, the agent may open one again.
	close(release)
	require.NoError(t, first.Close())

	require.Eventually(t, func() bool {
		stream, err := agent.session.Open(t.Context(), tunnel.StreamMetrics, nil)
		if err != nil {
			return false
		}

		return stream.Close() == nil
	}, waitFor, 5*time.Millisecond)
}

func TestHub_DockerCallFailsCleanlyWhenTheAgentRefuses(t *testing.T) {
	t.Parallel()

	agents := newHub(t)
	serverID := uuid.New()
	kazeSide, agentSide := net.Pipe()

	session, err := tunnel.NewClient(agentSide, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	// An agent whose Docker daemon is not running.
	go func() {
		_ = session.Serve(context.WithoutCancel(t.Context()), func(_ context.Context, stream *tunnel.Incoming) {
			_ = stream.Refuse("Docker is not reachable on this server.")
		})
	}()

	go func() {
		_ = agents.Serve(context.WithoutCancel(t.Context()), serverID, tunnel.ProtocolVersion, kazeSide, nil)
	}()

	awaitStatus(t, agents, serverID, StatusOnline)

	// The Docker client reports it as a daemon that did not answer, which
	// the API turns into "503", not into an internal error.
	_, err = docker.New(agents).ListContainers(t.Context(), serverID, false)

	dockerErr, isDockerErr := errors.AsType[*docker.Error](err)
	require.True(t, isDockerErr, "got %v", err)
	assert.Equal(t, docker.KindUnavailable, dockerErr.Kind)
}
