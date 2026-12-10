// Package tunnel carries many independent streams over the one connection
// an agent keeps open to Kaze.
//
// The agent dials out, so servers need no open port. Once the connection is
// up either side can open a stream, and every stream begins by saying what
// it is for. The package knows nothing about WebSockets or Docker: it works
// on any connection, and what a stream does is up to the caller.
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
)

// ProtocolVersion is the version of everything in this package: the stream
// types, how a stream starts and what flows inside each type. An agent
// speaks exactly its own version.
//
// Kaze speaks every version from MinProtocolVersion up to ProtocolVersion,
// so an agent of an older release still connects and can be upgraded from
// the dashboard. A feature that needs a newer version checks the version
// of the agent first (hub.Hub.Protocol) and keeps the old behaviour with an
// older one.
//
// Raise it when a stream type starts to carry something an older agent
// cannot read, or Kaze cannot read from one. Two things never change in a
// way an older agent cannot follow, because upgrading an agent depends on
// them: how a stream starts, and the upgrade stream.
const ProtocolVersion = 4

// MinProtocolVersion is the oldest version Kaze still speaks. Raising it
// turns the agents below it away, and they must be replaced by hand; it is
// done on purpose, in a release whose notes say so.
const MinProtocolVersion = 1

// The protocol versions that brought something an older agent does not
// have. A feature checks the agent's version against its own constant.
const (
	// ProtocolKeepsShells brought StreamShell, the terminal frames
	// FrameIdleWarning, FrameClosed and FrameReplayed, and OutputInstalled
	// on command streams.
	ProtocolKeepsShells = 2
	// ProtocolReboots brought StreamReboot.
	ProtocolReboots = 3
	// ProtocolBackups brought StreamBackup and StreamRestore.
	ProtocolBackups = 4
)

// SupportsProtocol reports whether Kaze speaks the given version of an
// agent.
func SupportsProtocol(version int) bool {
	return version >= MinProtocolVersion && version <= ProtocolVersion
}

// Request headers an agent sends when it connects.
const (
	// HeaderProtocol carries the agent's ProtocolVersion.
	HeaderProtocol = "X-Kaze-Protocol"
	// HeaderAgentVersion carries the version of the agent binary.
	HeaderAgentVersion = "X-Kaze-Agent-Version"
)

const (
	// keepAliveInterval is how often each side pings the other. A side
	// that gets no answer closes the session, which is how a server that
	// lost power or network is noticed.
	keepAliveInterval = 30 * time.Second
	// writeTimeout is how long a write to the connection, or the answer to
	// a ping, may take before the connection is given up.
	writeTimeout = 10 * time.Second
	// handshakeTimeout bounds the first messages of a stream.
	handshakeTimeout = 15 * time.Second
)

// ErrClosed is returned when the session has ended, by either side or
// because the connection was lost.
var ErrClosed = errors.New("tunnel: session is closed")

// RefusedError is returned by Open when the other side would not serve the
// stream. Reason is the other side's explanation.
type RefusedError struct {
	Reason string
}

func (e *RefusedError) Error() string {
	return "tunnel: stream refused: " + e.Reason
}

// Handler serves one stream the other side opened. It must call Accept or
// Refuse on the stream, and the stream is closed when it returns.
type Handler func(ctx context.Context, stream *Incoming)

// Session is one live connection between an agent and Kaze. It is safe for
// use by several goroutines.
type Session struct {
	mux *yamux.Session
}

// NewServer wraps the connection an agent made, on Kaze's side. The session
// owns conn from here on and closes it.
func NewServer(conn io.ReadWriteCloser, logger *slog.Logger) (*Session, error) {
	mux, err := yamux.Server(conn, config(logger))
	if err != nil {
		return nil, fmt.Errorf("starting tunnel session: %w", err)
	}

	return &Session{mux: mux}, nil
}

// NewClient wraps the connection an agent made, on the agent's side. The
// session owns conn from here on and closes it.
func NewClient(conn io.ReadWriteCloser, logger *slog.Logger) (*Session, error) {
	mux, err := yamux.Client(conn, config(logger))
	if err != nil {
		return nil, fmt.Errorf("starting tunnel session: %w", err)
	}

	return &Session{mux: mux}, nil
}

func config(logger *slog.Logger) *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.KeepAliveInterval = keepAliveInterval
	cfg.ConnectionWriteTimeout = writeTimeout
	cfg.LogOutput = nil
	// yamux reports protocol errors and lost connections here. They are
	// expected whenever a server goes away, so they are debug output.
	cfg.Logger = slog.NewLogLogger(logger.Handler(), slog.LevelDebug)

	return cfg
}

// Open starts a stream of the given type. header is sent as JSON and may be
// nil for types that need none. The stream is ready for data when Open
// returns.
//
// It returns a *RefusedError when the other side will not serve the stream
// and an error wrapping ErrClosed when the session has ended.
func (s *Session) Open(ctx context.Context, kind StreamType, header any) (net.Conn, error) {
	raw, err := s.mux.OpenStream()
	if err != nil {
		return nil, s.wrap(err, "opening stream")
	}

	stream := &conn{Stream: raw}

	// A cancelled caller must not wait for the other side's answer.
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })

	err = startStream(stream, kind, header)

	if !stop() {
		// The stream was closed by the cancellation.
		return nil, fmt.Errorf("opening %s stream: %w", kind, context.Cause(ctx))
	}

	if err != nil {
		_ = stream.Close()

		if _, isRefused := errors.AsType[*RefusedError](err); isRefused {
			return nil, err
		}

		return nil, s.wrap(err, "opening "+kind.String()+" stream")
	}

	return stream, nil
}

// startStream sends the preamble and waits for the other side's answer.
func startStream(stream net.Conn, kind StreamType, header any) error {
	if err := stream.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return fmt.Errorf("setting handshake deadline: %w", err)
	}

	if err := writePreamble(stream, kind, header); err != nil {
		return err
	}

	if err := readReply(stream); err != nil {
		return err
	}

	if err := stream.SetDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clearing handshake deadline: %w", err)
	}

	return nil
}

// Serve hands every stream the other side opens to handle, each in its own
// goroutine, until the session ends or ctx is cancelled. It closes the
// session, waits for the handlers and then returns why the session ended:
// the context's error, or an error wrapping ErrClosed.
func (s *Session) Serve(ctx context.Context, handle Handler) error {
	var handlers sync.WaitGroup

	// Handlers are told to stop through this context, and their streams
	// fail once the session is closed.
	ctx, cancel := context.WithCancel(ctx)

	defer func() {
		cancel()

		_ = s.mux.Close()

		handlers.Wait()
	}()

	for {
		raw, err := s.mux.AcceptStreamWithContext(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("serving tunnel: %w", context.Cause(ctx))
			}

			return s.wrap(err, "accepting stream")
		}

		stream := &conn{Stream: raw}

		handlers.Go(func() {
			defer func() { _ = stream.Close() }()

			incoming, err := readIncoming(stream)
			if err != nil {
				// A stream that does not say what it is for is dropped.
				return
			}

			handle(ctx, incoming)
		})
	}
}

// Done is closed when the session has ended.
func (s *Session) Done() <-chan struct{} {
	return s.mux.CloseChan()
}

// IsClosed reports whether the session has ended.
func (s *Session) IsClosed() bool {
	return s.mux.IsClosed()
}

// Close ends the session and every stream in it. Closing twice is fine.
func (s *Session) Close() error {
	if err := s.mux.Close(); err != nil {
		return fmt.Errorf("closing tunnel session: %w", err)
	}

	return nil
}

// wrap marks errors that mean "the session is gone" with ErrClosed.
func (s *Session) wrap(err error, doing string) error {
	isGone := s.mux.IsClosed() ||
		errors.Is(err, yamux.ErrSessionShutdown) ||
		errors.Is(err, yamux.ErrRemoteGoAway) ||
		errors.Is(err, io.EOF)
	if isGone {
		return fmt.Errorf("%s: %w", doing, ErrClosed)
	}

	return fmt.Errorf("%s: %w", doing, err)
}

// conn is one stream of a session. It makes Close behave the way callers
// expect of a connection.
//
// A yamux stream that is closed only stops sending: a Read that is waiting
// keeps waiting until the other side closes too. The HTTP client that
// talks to Docker through these streams, and the code that copies between
// a stream and a socket, both close a connection to make its reader
// return. So Close here ends reading as well.
type conn struct {
	*yamux.Stream

	isClosed atomic.Bool
}

// Close ends the stream in both directions. Closing twice is fine.
func (c *conn) Close() error {
	c.isClosed.Store(true)

	err := c.Stream.Close()

	// A deadline in the past wakes a Read that is waiting right now.
	_ = c.SetReadDeadline(time.Unix(1, 0))

	if err != nil {
		return fmt.Errorf("closing stream: %w", err)
	}

	return nil
}

// Read reads from the stream. After Close it fails with net.ErrClosed.
func (c *conn) Read(buffer []byte) (int, error) {
	n, err := c.Stream.Read(buffer)
	if err != nil && c.isClosed.Load() {
		return n, net.ErrClosed
	}

	// Returned as it is: callers such as io.Copy compare it with io.EOF.
	return n, err
}
