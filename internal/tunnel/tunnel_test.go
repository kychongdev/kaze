package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitFor is how long a test waits for something that should happen at once.
const waitFor = 10 * time.Second

// newPair returns the two ends of one tunnel, joined in memory: kaze is the
// control plane's side and agent the agent's.
func newPair(t *testing.T) (kaze, agent *Session) {
	t.Helper()

	left, right := net.Pipe()
	logger := slog.New(slog.DiscardHandler)

	kaze, err := NewServer(left, logger)
	require.NoError(t, err)

	agent, err = NewClient(right, logger)
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = kaze.Close()
		_ = agent.Close()
	})

	return kaze, agent
}

// serve runs a session's Serve in the background and returns a function
// that waits for it to return and gives its error.
func serve(ctx context.Context, t *testing.T, session *Session, handle Handler) (wait func() error) {
	t.Helper()

	done := make(chan error, 1)

	go func() { done <- session.Serve(ctx, handle) }()

	return func() error {
		t.Helper()

		select {
		case err := <-done:
			return err
		case <-time.After(waitFor):
			require.FailNow(t, "Serve did not return")

			return nil
		}
	}
}

// echo accepts every stream and sends back what it reads.
func echo(_ context.Context, stream *Incoming) {
	conn, err := stream.Accept()
	if err != nil {
		return
	}

	_, _ = io.Copy(conn, conn)
}

func TestSession_OpenAndServe(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)

	type header struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}

	seen := make(chan *Incoming, 1)

	serve(t.Context(), t, agent, func(ctx context.Context, stream *Incoming) {
		seen <- stream

		echo(ctx, stream)
	})

	conn, err := kaze.Open(t.Context(), StreamTerminal, header{Cols: 120, Rows: 40})
	require.NoError(t, err)

	incoming := <-seen
	assert.Equal(t, StreamTerminal, incoming.Type)
	assert.JSONEq(t, `{"cols":120,"rows":40}`, string(incoming.Header))

	// The stream carries bytes both ways once it is open.
	_, err = conn.Write([]byte("hello through the tunnel"))
	require.NoError(t, err)

	reply := make([]byte, len("hello through the tunnel"))
	_, err = io.ReadFull(conn, reply)
	require.NoError(t, err)
	assert.Equal(t, "hello through the tunnel", string(reply))

	require.NoError(t, conn.Close())
}

func TestSession_EitherSideCanOpen(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)

	serve(t.Context(), t, kaze, echo)
	serve(t.Context(), t, agent, echo)

	for _, opener := range []*Session{kaze, agent} {
		conn, err := opener.Open(t.Context(), StreamMetrics, nil)
		require.NoError(t, err)

		_, err = conn.Write([]byte("ping"))
		require.NoError(t, err)

		reply := make([]byte, 4)
		_, err = io.ReadFull(conn, reply)
		require.NoError(t, err)
		assert.Equal(t, "ping", string(reply))
	}
}

func TestSession_NoHeader(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)
	seen := make(chan *Incoming, 1)

	serve(t.Context(), t, agent, func(ctx context.Context, stream *Incoming) {
		seen <- stream

		echo(ctx, stream)
	})

	_, err := kaze.Open(t.Context(), StreamDocker, nil)
	require.NoError(t, err)

	incoming := <-seen
	assert.Equal(t, StreamDocker, incoming.Type)
	assert.Empty(t, incoming.Header)
}

func TestSession_Refuse(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)

	// The handler does not check what Refuse returns: the test can end,
	// and close the session, while the last answer is still being sent.
	serve(t.Context(), t, agent, func(_ context.Context, stream *Incoming) {
		_ = stream.Refuse("Docker is not reachable on this server.")
	})

	_, err := kaze.Open(t.Context(), StreamDocker, nil)

	refused, isRefused := errors.AsType[*RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.Equal(t, "Docker is not reachable on this server.", refused.Reason)
	require.NotErrorIs(t, err, ErrClosed, "a refused stream leaves the session open")

	// The session is still good for the next stream.
	_, err = kaze.Open(t.Context(), StreamDocker, nil)
	_, isRefused = errors.AsType[*RefusedError](err)
	assert.True(t, isRefused)
}

func TestSession_RefuseCutsLongReasons(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)
	// Multi-byte characters, so a cut in the wrong place would split one.
	long := strings.Repeat("é", maxReasonBytes)

	serve(t.Context(), t, agent, func(_ context.Context, stream *Incoming) {
		_ = stream.Refuse(long)
	})

	_, err := kaze.Open(t.Context(), StreamDocker, nil)

	refused, isRefused := errors.AsType[*RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.LessOrEqual(t, len(refused.Reason), maxReasonBytes)
	assert.NotEmpty(t, refused.Reason)
	assert.Equal(t, strings.Repeat("é", len(refused.Reason)/2), refused.Reason, "no half character at the end")
}

func TestSession_ManyStreamsAtOnce(t *testing.T) {
	t.Parallel()

	const streams = 40

	kaze, agent := newPair(t)

	serve(t.Context(), t, agent, echo)

	var workers sync.WaitGroup

	for i := range streams {
		workers.Go(func() {
			// This is not the test's own goroutine, so failures are
			// reported with Errorf and the goroutine returns by itself.
			conn, err := kaze.Open(t.Context(), StreamDocker, nil)
			if err != nil {
				t.Errorf("opening stream %d: %v", i, err)

				return
			}

			defer func() { assert.NoError(t, conn.Close()) }()

			// Big enough to need several frames and window updates, and
			// different for every stream.
			sent := bytes.Repeat(fmt.Appendf(nil, "%03d", i), 100_000)
			received := make([]byte, len(sent))

			var reader sync.WaitGroup

			reader.Go(func() {
				if _, err := io.ReadFull(conn, received); err != nil {
					t.Errorf("reading from stream %d: %v", i, err)
				}
			})

			if _, err = conn.Write(sent); err != nil {
				t.Errorf("writing to stream %d: %v", i, err)
			}

			reader.Wait()
			assert.True(t, bytes.Equal(sent, received), "stream %d got other bytes back", i)
		})
	}

	workers.Wait()
}

// A stream that is closed must let go of a reader that is waiting on it.
// yamux alone would keep that reader waiting for the other side.
func TestSession_CloseEndsAWaitingRead(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)
	release := make(chan struct{})

	// This side accepts the stream and then neither sends nor closes.
	serve(t.Context(), t, agent, func(_ context.Context, stream *Incoming) {
		_, _ = stream.Accept()

		<-release
	})
	t.Cleanup(func() { close(release) })

	conn, err := kaze.Open(t.Context(), StreamDocker, nil)
	require.NoError(t, err)

	readErr := make(chan error, 1)

	go func() {
		_, err := conn.Read(make([]byte, 1))
		readErr <- err
	}()

	// Give the reader time to block.
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, conn.Close())
	require.NoError(t, conn.Close(), "closing twice is fine")

	select {
	case err := <-readErr:
		require.ErrorIs(t, err, net.ErrClosed)
	case <-time.After(waitFor):
		require.FailNow(t, "the read kept waiting after Close")
	}

	_, err = conn.Write([]byte("x"))
	require.Error(t, err)
}

func TestSession_OpenAfterClose(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)

	serve(t.Context(), t, agent, echo)
	require.NoError(t, kaze.Close())
	require.NoError(t, kaze.Close(), "closing twice is fine")

	_, err := kaze.Open(t.Context(), StreamDocker, nil)
	require.ErrorIs(t, err, ErrClosed)
	assert.True(t, kaze.IsClosed())

	select {
	case <-kaze.Done():
	case <-time.After(waitFor):
		require.FailNow(t, "Done was not closed")
	}
}

func TestSession_ServeEndsWhenTheOtherSideGoesAway(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)
	wait := serve(t.Context(), t, agent, echo)

	conn, err := kaze.Open(t.Context(), StreamDocker, nil)
	require.NoError(t, err)

	require.NoError(t, kaze.Close())

	require.ErrorIs(t, wait(), ErrClosed)
	assert.True(t, agent.IsClosed())

	// A stream of a session that is gone fails instead of hanging.
	_, err = conn.Write([]byte("anyone there?"))
	require.Error(t, err)

	_, err = kaze.Open(t.Context(), StreamDocker, nil)
	require.ErrorIs(t, err, ErrClosed)
}

func TestSession_ServeEndsWhenCancelled(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)
	ctx, cancel := context.WithCancel(t.Context())

	handlerDone := make(chan struct{})

	wait := serve(ctx, t, agent, func(ctx context.Context, stream *Incoming) {
		defer close(handlerDone)

		// The test cancels as soon as the stream is open, which can be
		// before this side has finished answering. Then there is nothing
		// left to read from.
		conn, err := stream.Accept()
		if err != nil {
			return
		}

		// Blocks until the session is closed under it.
		_, _ = io.Copy(io.Discard, conn)

		assert.Error(t, ctx.Err(), "the handler's context ends with Serve")
	})

	_, err := kaze.Open(t.Context(), StreamDocker, nil)
	require.NoError(t, err)

	cancel()

	require.ErrorIs(t, wait(), context.Canceled)

	// Serve waited for the handler before it returned.
	select {
	case <-handlerDone:
	default:
		require.FailNow(t, "Serve returned while a handler was still running")
	}

	assert.True(t, agent.IsClosed())
}

func TestSession_OpenStopsWaitingWhenCancelled(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)
	release := make(chan struct{})

	// This side never answers the stream.
	serve(t.Context(), t, agent, func(context.Context, *Incoming) { <-release })
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	started := time.Now()

	_, err := kaze.Open(ctx, StreamDocker, nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(started), waitFor)
	assert.False(t, kaze.IsClosed(), "giving up on one stream leaves the session open")
}

func TestSession_StreamWithoutPreambleIsDropped(t *testing.T) {
	t.Parallel()

	kaze, agent := newPair(t)
	handled := make(chan StreamType, 2)

	serve(t.Context(), t, agent, func(ctx context.Context, stream *Incoming) {
		handled <- stream.Type

		echo(ctx, stream)
	})

	// A raw stream that sends garbage instead of a preamble.
	raw, err := kaze.mux.OpenStream()
	require.NoError(t, err)

	garbage := []byte{byte(StreamDocker)}
	garbage = binary.BigEndian.AppendUint32(garbage, maxHeaderBytes+1)
	_, err = raw.Write(garbage)
	require.NoError(t, err)

	// The other side closes it without calling the handler.
	_, err = io.ReadAll(raw)
	require.NoError(t, err)

	_, err = kaze.Open(t.Context(), StreamTCP, nil)
	require.NoError(t, err)
	assert.Equal(t, StreamTCP, <-handled, "only the proper stream reached the handler")
}

func TestPreamble(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		kind     StreamType
		header   any
		expected string
	}{
		{name: "no header", kind: StreamDocker},
		{name: "object", kind: StreamTCP, header: map[string]any{"container_id": "abc", "port": 80}, expected: `{"container_id":"abc","port":80}`},
		{name: "empty object", kind: StreamCommand, header: struct{}{}, expected: `{}`},
		{name: "unknown type passes through", kind: StreamType(200), header: []int{1}, expected: `[1]`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var wire bytes.Buffer

			require.NoError(t, writePreamble(&wire, test.kind, test.header))

			kind, header, err := readPreamble(&wire)
			require.NoError(t, err)
			assert.Equal(t, test.kind, kind)
			assert.Zero(t, wire.Len(), "nothing of the preamble is left unread")

			if test.expected == "" {
				assert.Empty(t, header)

				return
			}

			assert.JSONEq(t, test.expected, string(header))
		})
	}
}

func TestPreamble_Invalid(t *testing.T) {
	t.Parallel()

	preamble := func(length uint32, body string) []byte {
		raw := []byte{byte(StreamDocker)}
		raw = binary.BigEndian.AppendUint32(raw, length)

		return append(raw, body...)
	}

	tests := []struct {
		name string
		wire []byte
	}{
		{name: "nothing", wire: nil},
		{name: "cut inside the length", wire: []byte{byte(StreamDocker), 0, 0}},
		{name: "header longer than allowed", wire: preamble(maxHeaderBytes+1, "")},
		{name: "header shorter than announced", wire: preamble(10, `{"a":1}`)},
		{name: "header is not json", wire: preamble(5, `hello`)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := readPreamble(bytes.NewReader(test.wire))
			require.Error(t, err)
		})
	}

	t.Run("header that cannot be encoded", func(t *testing.T) {
		t.Parallel()

		require.Error(t, writePreamble(io.Discard, StreamDocker, make(chan int)))
	})

	t.Run("header too large to send", func(t *testing.T) {
		t.Parallel()

		err := writePreamble(io.Discard, StreamDocker, strings.Repeat("x", maxHeaderBytes))
		require.ErrorIs(t, err, errProtocol)
	})
}

func TestReadReply(t *testing.T) {
	t.Parallel()

	refusal := func(length uint32, reason string) []byte {
		raw := []byte{replyRefused}
		raw = binary.BigEndian.AppendUint32(raw, length)

		return append(raw, reason...)
	}

	require.NoError(t, readReply(bytes.NewReader([]byte{replyAccepted})))

	refused, isRefused := errors.AsType[*RefusedError](readReply(bytes.NewReader(refusal(2, "no"))))
	require.True(t, isRefused)
	assert.Equal(t, "no", refused.Reason)
	assert.Contains(t, refused.Error(), "no")

	invalid := map[string][]byte{
		"nothing":                 nil,
		"unknown status":          {7},
		"refusal without reason":  {replyRefused},
		"reason longer than said": refusal(10, "short"),
		"reason too long":         refusal(maxReasonBytes+1, ""),
	}

	for name, wire := range invalid {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := readReply(bytes.NewReader(wire))
			require.Error(t, err)

			_, isRefused := errors.AsType[*RefusedError](err)
			assert.False(t, isRefused)
		})
	}
}

func TestStreamType_String(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "docker", StreamDocker.String())
	assert.Equal(t, "terminal", StreamTerminal.String())
	assert.Equal(t, "tcp", StreamTCP.String())
	assert.Equal(t, "command", StreamCommand.String())
	assert.Equal(t, "metrics", StreamMetrics.String())
	assert.Equal(t, "upgrade", StreamUpgrade.String())
	assert.Equal(t, "shell", StreamShell.String())
	assert.Equal(t, "reboot", StreamReboot.String())
	assert.Equal(t, "unknown(0)", StreamType(0).String())
	assert.Equal(t, "unknown(99)", StreamType(99).String())
}

// The numbers of the stream types are what agents and servers of different
// builds agree on. Changing one breaks every agent in the field.
func TestStreamType_ValuesAreFixed(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 4, ProtocolVersion)
	assert.Equal(t, 2, ProtocolKeepsShells)
	assert.Equal(t, 3, ProtocolReboots)
	assert.Equal(t, 4, ProtocolBackups)
	assert.Equal(t, StreamReboot, StreamType(8))
	assert.Equal(t, StreamBackup, StreamType(9))
	assert.Equal(t, StreamRestore, StreamType(10))
	assert.Equal(t, StreamDocker, StreamType(1))
	assert.Equal(t, StreamTerminal, StreamType(2))
	assert.Equal(t, StreamTCP, StreamType(3))
	assert.Equal(t, StreamCommand, StreamType(4))
	assert.Equal(t, StreamMetrics, StreamType(5))
	assert.Equal(t, StreamUpgrade, StreamType(6))
	assert.Equal(t, StreamShell, StreamType(7))

	assert.Equal(t, FrameIdleWarning, FrameKind(4))
	assert.Equal(t, FrameClosed, FrameKind(5))
	assert.Equal(t, FrameReplayed, FrameKind(6))
	assert.Equal(t, []ClosedReason{1, 2, 3, 4}, []ClosedReason{ClosedIdle, ClosedEnded, ClosedTakenOver, ClosedAgentStopping})
	assert.Equal(t, OutputInstalled, OutputKind(4))
}

func TestIncoming_HeaderDecodes(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	require.NoError(t, writePreamble(&wire, StreamTCP, map[string]any{"port": 8080}))

	_, raw, err := readPreamble(&wire)
	require.NoError(t, err)

	var header struct {
		Port int `json:"port"`
	}

	require.NoError(t, json.Unmarshal(raw, &header))
	assert.Equal(t, 8080, header.Port)
}
