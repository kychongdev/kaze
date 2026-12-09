package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// waitFor is how long a test waits for something that should happen
	// at once.
	waitFor = 10 * time.Second

	testCredential = "test-credential-of-this-agent"
	testVersion    = "1.2.3-test"

	// Test agents retry quickly, so a reconnect does not slow a test down.
	testMinBackoff = 10 * time.Millisecond
	testMaxBackoff = 80 * time.Millisecond
)

// syncBuffer collects log output from the agent's goroutine.
type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.String()
}

// fakeKaze is the server side of the agent's connection.
type fakeKaze struct {
	t      *testing.T
	server *httptest.Server
	// sessions receives the tunnel of every agent connection that got in.
	sessions chan *tunnel.Session
	// headers receives the request headers of every connection attempt.
	headers chan http.Header
	// refuse, when not nil, answers a connection attempt instead of
	// accepting it.
	refuse atomic.Pointer[http.HandlerFunc]
	// attempts counts the connection attempts.
	attempts atomic.Int64
}

func newFakeKaze(t *testing.T) *fakeKaze {
	t.Helper()

	kaze := &fakeKaze{
		t:        t,
		sessions: make(chan *tunnel.Session, 16),
		headers:  make(chan http.Header, 64),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+connectPath, kaze.handleConnect)

	kaze.server = httptest.NewServer(mux)
	t.Cleanup(kaze.server.Close)

	return kaze
}

func (k *fakeKaze) handleConnect(w http.ResponseWriter, r *http.Request) {
	k.attempts.Add(1)

	select {
	case k.headers <- r.Header.Clone():
	default:
	}

	if refuse := k.refuse.Load(); refuse != nil {
		(*refuse)(w, r)

		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}

	defer func() { _ = conn.CloseNow() }()

	session, err := tunnel.NewServer(websocket.NetConn(r.Context(), conn, websocket.MessageBinary), slog.New(slog.DiscardHandler))
	if err != nil {
		return
	}

	k.sessions <- session

	// The handler holds the connection until the tunnel is over.
	<-session.Done()
}

// nextSession waits for the next agent connection.
func (k *fakeKaze) nextSession() *tunnel.Session {
	k.t.Helper()

	select {
	case session := <-k.sessions:
		k.t.Cleanup(func() { _ = session.Close() })

		return session
	case <-time.After(waitFor):
		require.FailNow(k.t, "the agent did not connect")

		return nil
	}
}

func (k *fakeKaze) answerWith(handler http.HandlerFunc) {
	k.refuse.Store(&handler)
}

// fakeDaemon stands in for the Docker daemon: it answers every connection
// with greeting, then echoes what it reads until the client is done.
func fakeDaemon(t *testing.T, greeting string) (host string) {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var conns sync.WaitGroup

	t.Cleanup(func() {
		_ = listener.Close()

		conns.Wait()
	})

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			conns.Go(func() {
				defer func() { _ = conn.Close() }()

				_, _ = io.WriteString(conn, greeting)
				_, _ = io.Copy(conn, conn)
			})
		}
	}()

	return "tcp://" + listener.Addr().String()
}

// startAgent runs an agent against the fake Kaze until the test ends or
// the returned function is called. It returns what the agent logs.
func startAgent(
	t *testing.T,
	kaze *fakeKaze,
	dockerHost string,
	changes ...func(*Config),
) (logs *syncBuffer, stop func() error) {
	t.Helper()

	return startAgentWith(t, kaze, dockerHost, nil, changes...)
}

// startAgentWith is startAgent with options for the agent.
func startAgentWith(
	t *testing.T,
	kaze *fakeKaze,
	dockerHost string,
	opts []Option,
	changes ...func(*Config),
) (logs *syncBuffer, stop func() error) {
	t.Helper()

	logs = &syncBuffer{}

	cfg := Config{ServerURL: kaze.server.URL, ServerID: uuid.New(), Credential: testCredential, DockerHost: dockerHost}
	for _, change := range changes {
		change(&cfg)
	}

	runner, err := New(
		cfg,
		testVersion,
		slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		append([]Option{WithBackoff(testMinBackoff, testMaxBackoff)}, opts...)...,
	)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)

	go func() { done <- runner.Run(ctx) }()

	var once sync.Once

	var runErr error

	stop = func() error {
		t.Helper()

		once.Do(func() {
			cancel()

			select {
			case runErr = <-done:
			case <-time.After(waitFor):
				require.FailNow(t, "the agent did not stop")
			}
		})

		return runErr
	}

	t.Cleanup(func() { _ = stop() })

	return logs, stop
}

func TestAgent_PipesDockerStreams(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	logs, _ := startAgent(t, kaze, fakeDaemon(t, "daemon says hi;"))

	session := kaze.nextSession()

	// The agent proves who it is and says what it speaks.
	headers := <-kaze.headers
	assert.Equal(t, "Bearer "+testCredential, headers.Get("Authorization"))
	assert.Equal(t, strconv.Itoa(tunnel.ProtocolVersion), headers.Get(tunnel.HeaderProtocol))
	assert.Equal(t, testVersion, headers.Get(tunnel.HeaderAgentVersion))

	conn, err := session.Open(t.Context(), tunnel.StreamDocker, nil)
	require.NoError(t, err)

	// Bytes go both ways between the stream and the daemon, untouched.
	greeting := make([]byte, len("daemon says hi;"))
	_, err = io.ReadFull(conn, greeting)
	require.NoError(t, err)
	assert.Equal(t, "daemon says hi;", string(greeting))

	payload := bytes.Repeat([]byte("docker bytes "), 50_000)
	echoed := make([]byte, len(payload))

	var reader sync.WaitGroup

	reader.Go(func() {
		_, err := io.ReadFull(conn, echoed)
		assert.NoError(t, err)
	})

	_, err = conn.Write(payload)
	require.NoError(t, err)
	reader.Wait()
	assert.True(t, bytes.Equal(payload, echoed))

	require.NoError(t, conn.Close())

	// Several streams at once each get a connection of their own.
	var streams sync.WaitGroup

	for i := range 8 {
		streams.Go(func() {
			// This is not the test's own goroutine, so failures are
			// reported with Errorf and the goroutine returns by itself.
			conn, err := session.Open(t.Context(), tunnel.StreamDocker, nil)
			if err != nil {
				t.Errorf("opening stream %d: %v", i, err)

				return
			}

			defer func() { _ = conn.Close() }()

			message := "stream " + strconv.Itoa(i)
			reply := make([]byte, len("daemon says hi;")+len(message))

			if _, err = io.WriteString(conn, message); err != nil {
				t.Errorf("writing to stream %d: %v", i, err)

				return
			}

			if _, err = io.ReadFull(conn, reply); err != nil {
				t.Errorf("reading from stream %d: %v", i, err)

				return
			}

			assert.Equal(t, "daemon says hi;"+message, string(reply))
		})
	}

	streams.Wait()

	// security: the credential never ends up in the agent's log.
	assert.NotContains(t, logs.String(), testCredential)
}

func TestAgent_StreamEndsWhenTheDaemonHangsUp(t *testing.T) {
	t.Parallel()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	// A daemon that answers and closes the connection at once.
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			_, _ = io.WriteString(conn, "bye")
			_ = conn.Close()
		}
	}()

	kaze := newFakeKaze(t)
	startAgent(t, kaze, "tcp://"+listener.Addr().String())

	conn, err := kaze.nextSession().Open(t.Context(), tunnel.StreamDocker, nil)
	require.NoError(t, err)

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(waitFor)))

	// Kaze's side sees everything the daemon sent, and then the end.
	all, err := io.ReadAll(conn)
	require.NoError(t, err)
	assert.Equal(t, "bye", string(all))
}

func TestAgent_RefusesWhenDockerIsNotRunning(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	// Port 1 on this machine: nothing listens there.
	logs, _ := startAgent(t, kaze, "tcp://127.0.0.1:1")

	session := kaze.nextSession()

	_, err := session.Open(t.Context(), tunnel.StreamDocker, nil)

	refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.Equal(t, "Docker is not reachable on this server. Is it running?", refused.Reason)
	assert.NotContains(t, refused.Reason, "127.0.0.1", "the reason says nothing about the server's inside")
	assert.Contains(t, logs.String(), "the docker daemon is not reachable")

	// The agent stays connected: Docker may come back.
	assert.False(t, session.IsClosed())
}

func TestAgent_RefusesStreamsItDoesNotServe(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	startAgent(t, kaze, fakeDaemon(t, ""))

	session := kaze.nextSession()

	tests := []struct {
		kind     tunnel.StreamType
		expected string
	}{
		{kind: tunnel.StreamMetrics, expected: "opens metrics streams itself"},
		{kind: tunnel.StreamType(77), expected: "does not know this kind of stream"},
	}

	for _, test := range tests {
		_, err := session.Open(t.Context(), test.kind, map[string]any{"cols": 80})

		refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
		require.True(t, isRefused, "%s: got %v", test.kind, err)
		assert.Contains(t, refused.Reason, test.expected)
	}

	// A refused stream leaves the others alone.
	conn, err := session.Open(t.Context(), tunnel.StreamDocker, nil)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

func TestAgent_Reconnects(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	logs, _ := startAgent(t, kaze, fakeDaemon(t, "up;"))

	for range 3 {
		session := kaze.nextSession()

		conn, err := session.Open(t.Context(), tunnel.StreamDocker, nil)
		require.NoError(t, err)

		greeting := make([]byte, 3)
		_, err = io.ReadFull(conn, greeting)
		require.NoError(t, err)

		// Kaze drops the connection, as on a restart or a network break.
		require.NoError(t, session.Close())
	}

	kaze.nextSession()
	assert.Contains(t, logs.String(), "not connected to kaze")
}

func TestAgent_KeepsTryingWhileKazeIsDown(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	kaze.answerWith(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	})

	logs, _ := startAgent(t, kaze, fakeDaemon(t, ""))

	require.Eventually(t, func() bool { return kaze.attempts.Load() >= 4 }, waitFor, 5*time.Millisecond)
	assert.Contains(t, logs.String(), "502")

	// Kaze is back: the agent gets in on its next try.
	kaze.refuse.Store(nil)
	kaze.nextSession()
}

func TestAgent_CredentialRefused(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	kaze.answerWith(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"status":401,"detail":"The agent credential is not valid."}`)
	})

	logs, stop := startAgent(t, kaze, fakeDaemon(t, ""))

	// The agent says what to do about it, and keeps trying: the credential
	// may be replaced under it by a new enrollment.
	require.Eventually(t, func() bool { return kaze.attempts.Load() >= 2 }, waitFor, 5*time.Millisecond)
	assert.Contains(t, logs.String(), "kaze agent enroll --force")
	assert.NotContains(t, logs.String(), testCredential)

	require.NoError(t, stop())
}

func TestAgent_Outdated(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	kaze.answerWith(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(tunnel.HeaderProtocol, "9")
		w.WriteHeader(http.StatusUpgradeRequired)
	})

	logs, _ := startAgent(t, kaze, fakeDaemon(t, ""))

	require.Eventually(t, func() bool { return kaze.attempts.Load() >= 2 }, waitFor, 5*time.Millisecond)
	assert.Contains(t, logs.String(), "too old for kaze")
	assert.Contains(t, logs.String(), "kaze protocol 9")
}

func TestAgent_NewerThanKaze(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	kaze.answerWith(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(tunnel.HeaderProtocol, "0")
		w.WriteHeader(http.StatusUpgradeRequired)
	})

	logs, _ := startAgent(t, kaze, fakeDaemon(t, ""))

	require.Eventually(t, func() bool { return kaze.attempts.Load() >= 2 }, waitFor, 5*time.Millisecond)
	assert.Contains(t, logs.String(), "newer than kaze; upgrade kaze")
	assert.Contains(t, logs.String(), "kaze protocol 0")
}

func TestAgent_StopsWhenCancelled(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	logs, stop := startAgent(t, kaze, fakeDaemon(t, ""))

	session := kaze.nextSession()

	conn, err := session.Open(t.Context(), tunnel.StreamDocker, nil)
	require.NoError(t, err)

	// A clean stop is not an error, and it takes the tunnel with it.
	require.NoError(t, stop())

	select {
	case <-session.Done():
	case <-time.After(waitFor):
		require.FailNow(t, "the tunnel was left open")
	}

	_, err = conn.Write([]byte("x"))
	require.Error(t, err)
	assert.Contains(t, logs.String(), "agent stopped")
}

func TestAgent_StopsWhileWaitingToRetry(t *testing.T) {
	t.Parallel()

	logs := &syncBuffer{}

	// Port 1 on this machine: nothing listens there.
	runner, err := New(
		Config{ServerURL: "http://127.0.0.1:1", ServerID: uuid.New(), Credential: testCredential},
		testVersion,
		slog.New(slog.NewTextHandler(logs, nil)),
		WithBackoff(time.Hour, time.Hour),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- runner.Run(ctx) }()

	require.Eventually(t, func() bool { return bytes.Contains([]byte(logs.String()), []byte("retry_in")) },
		waitFor, 5*time.Millisecond)

	cancel()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitFor):
		require.FailNow(t, "the agent kept waiting for its retry after it was told to stop")
	}
}

func TestNew_InvalidConfig(t *testing.T) {
	t.Parallel()

	valid := Config{ServerURL: "https://kaze.example.com", ServerID: uuid.New(), Credential: testCredential}

	tests := []struct {
		name   string
		change func(*Config)
	}{
		{name: "no address", change: func(c *Config) { c.ServerURL = "" }},
		{name: "plain http to another machine", change: func(c *Config) { c.ServerURL = "http://kaze.example.com" }},
		{name: "no server id", change: func(c *Config) { c.ServerID = uuid.Nil }},
		{name: "no credential", change: func(c *Config) { c.Credential = "" }},
		{name: "bad docker host", change: func(c *Config) { c.DockerHost = "/var/run/docker.sock" }},
		{name: "ca file that does not exist", change: func(c *Config) { c.CAFile = "/does/not/exist.pem" }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg := valid
			test.change(&cfg)

			_, err := New(cfg, testVersion, slog.New(slog.DiscardHandler))
			require.Error(t, err)
			assert.NotContains(t, err.Error(), testCredential)
		})
	}

	_, err := New(valid, testVersion, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
}

func TestAgent_Backoff(t *testing.T) {
	t.Parallel()

	runner := &Agent{minBackoff: time.Second, maxBackoff: time.Minute}

	// The wait doubles after each failure and never passes the longest
	// one. Up to half of it is random.
	expected := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 32 * time.Second, time.Minute, time.Minute, time.Minute,
	}

	for failures, full := range expected {
		for range 200 {
			wait := runner.backoff(failures)
			require.LessOrEqual(t, wait, full, "after %d failures", failures)
			require.GreaterOrEqual(t, wait, full/2, "after %d failures", failures)
		}
	}

	// It is spread out, not the same value every time.
	seen := map[time.Duration]bool{}
	for range 50 {
		seen[runner.backoff(3)] = true
	}

	assert.Greater(t, len(seen), 10)

	// Very many failures do not overflow into a negative wait.
	assert.Positive(t, runner.backoff(10_000))
}

func TestPipe(t *testing.T) {
	t.Parallel()

	t.Run("ends when one side ends", func(t *testing.T) {
		t.Parallel()

		leftOuter, leftInner := net.Pipe()
		rightOuter, rightInner := net.Pipe()
		done := make(chan struct{})

		go func() {
			pipe(t.Context(), leftInner, rightInner)
			close(done)
		}()

		go func() { _, _ = io.WriteString(leftOuter, "across") }()

		received := make([]byte, 6)
		_, err := io.ReadFull(rightOuter, received)
		require.NoError(t, err)
		assert.Equal(t, "across", string(received))

		require.NoError(t, leftOuter.Close())

		select {
		case <-done:
		case <-time.After(waitFor):
			require.FailNow(t, "pipe did not return")
		}

		// The other side was closed too.
		_, err = rightOuter.Read(make([]byte, 1))
		require.ErrorIs(t, err, io.EOF)
	})

	t.Run("ends when cancelled", func(t *testing.T) {
		t.Parallel()

		_, leftInner := net.Pipe()
		_, rightInner := net.Pipe()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})

		go func() {
			pipe(ctx, leftInner, rightInner)
			close(done)
		}()

		cancel()

		select {
		case <-done:
		case <-time.After(waitFor):
			require.FailNow(t, "pipe did not return")
		}
	})
}
