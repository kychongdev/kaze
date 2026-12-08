// Package terminal opens shells on managed servers and keeps the record of
// who had one, where and when.
//
// What is typed and shown in a shell is never stored or logged.
package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// Kind says where a shell ran.
type Kind string

// The kinds of terminal session. The values are stored in the database.
const (
	// KindHost is a shell on the server itself.
	KindHost Kind = "host"
	// KindExec is a shell inside a container.
	KindExec Kind = "exec"
)

// outputChunk is how much shell output is read from the stream at once.
const outputChunk = 32 << 10

// ErrInvalidSize is returned by Open for a terminal size that is not
// between 1 and tunnel.MaxTerminalSide on both sides.
var ErrInvalidSize = errors.New("terminal: invalid size")

// Opener starts a shell on a server and returns the stream that carries
// it. The hub of connected agents is the one in production.
type Opener interface {
	OpenTerminal(ctx context.Context, serverID uuid.UUID, size tunnel.TerminalHeader) (net.Conn, error)
}

// Service opens host terminals and records terminal sessions. Create one
// with New. It is safe for use by several goroutines.
type Service struct {
	opener  Opener
	queries *store.Queries
	now     func() time.Time
}

// Option changes how a Service behaves.
type Option func(*Service)

// WithClock replaces the clock. Tests use it to move time forward.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		s.now = now
	}
}

// New returns a Service that reaches servers through opener.
func New(pool *pgxpool.Pool, opener Opener, opts ...Option) *Service {
	s := &Service{opener: opener, queries: store.New(pool), now: time.Now}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// Open starts a shell on the server itself, in a terminal of the given
// size. The caller must Close the session.
//
// Errors of the opener are returned as they are: see hub.OpenTerminal.
func (s *Service) Open(ctx context.Context, serverID uuid.UUID, cols, rows uint) (*Session, error) {
	if cols < 1 || cols > tunnel.MaxTerminalSide || rows < 1 || rows > tunnel.MaxTerminalSide {
		return nil, ErrInvalidSize
	}

	size := tunnel.TerminalHeader{Cols: uint16(cols), Rows: uint16(rows)} // #nosec G115 -- checked against MaxTerminalSide above

	stream, err := s.opener.OpenTerminal(ctx, serverID, size)
	if err != nil {
		return nil, err //nolint:wrapcheck // callers match the opener's errors
	}

	return &Session{stream: stream, buffer: make([]byte, outputChunk)}, nil
}

// Record describes a terminal session for the record of who had a shell.
type Record struct {
	UserID    uuid.UUID
	UserEmail string
	ServerID  uuid.UUID
	// ServerName is kept with the record, so it still says where after the
	// server is removed.
	ServerName string
	Kind       Kind
	// ContainerID is set for KindExec.
	ContainerID string
	// ClientIP is where the user connected from, when known.
	ClientIP *netip.Addr
}

// Begin writes down that a session has started and returns the ID to end it
// with.
func (s *Service) Begin(ctx context.Context, record Record) (uuid.UUID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("generating terminal session id: %w", err)
	}

	err = s.queries.CreateTerminalSession(ctx, store.CreateTerminalSessionParams{
		ID:          id,
		UserID:      &record.UserID,
		UserEmail:   record.UserEmail,
		ServerID:    &record.ServerID,
		ServerName:  record.ServerName,
		Kind:        string(record.Kind),
		ContainerID: record.ContainerID,
		ClientIp:    record.ClientIP,
		StartedAt:   s.now(),
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("recording terminal session: %w", err)
	}

	return id, nil
}

// End writes down that a session is over. Ending one twice is fine.
func (s *Service) End(ctx context.Context, id uuid.UUID) error {
	err := s.queries.EndTerminalSession(ctx, store.EndTerminalSessionParams{ID: id, Now: new(s.now())})
	if err != nil {
		return fmt.Errorf("ending terminal session %s: %w", id, err)
	}

	return nil
}

// EndOpen ends every session that still looks open and returns how many
// there were. It is for the start of the server: every terminal runs
// through this process, so none can have survived a restart.
func (s *Service) EndOpen(ctx context.Context) (int64, error) {
	ended, err := s.queries.EndOpenTerminalSessions(ctx, new(s.now()))
	if err != nil {
		return 0, fmt.Errorf("ending terminal sessions left open: %w", err)
	}

	return ended, nil
}

// Session is a shell running on a server. Read gives what it prints and
// Write sends what the user types. One goroutine may read while another
// writes and resizes.
type Session struct {
	stream net.Conn

	// buffer and pending belong to the reader.
	buffer  []byte
	pending []byte

	// writeMu keeps the frames of Write and Resize whole.
	writeMu sync.Mutex

	hasExited atomic.Bool
	exitCode  atomic.Int32
}

// Read reads what the shell printed. It returns io.EOF when the shell has
// ended, after which ExitCode is known, and another error when the stream
// broke or was closed first.
func (s *Session) Read(output []byte) (int, error) {
	for len(s.pending) == 0 {
		if s.hasExited.Load() {
			return 0, io.EOF
		}

		frame, err := tunnel.ReadFrame(s.stream, s.buffer)
		if err != nil {
			if errors.Is(err, io.EOF) {
				// The stream ended without an exit frame: the agent or
				// the connection went away under the shell.
				return 0, io.ErrUnexpectedEOF
			}

			return 0, fmt.Errorf("reading terminal: %w", err)
		}

		switch frame.Kind {
		case tunnel.FrameData:
			s.pending = frame.Data
		case tunnel.FrameExit:
			s.exitCode.Store(frame.Code)
			s.hasExited.Store(true)
		case tunnel.FrameResize:
			// Only Kaze sends this one; an agent that does is ignored.
		}
	}

	count := copy(output, s.pending)
	s.pending = s.pending[count:]

	return count, nil
}

// Write sends input to the shell, as if typed.
func (s *Session) Write(input []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if err := tunnel.WriteData(s.stream, input); err != nil {
		return 0, fmt.Errorf("writing to terminal: %w", err)
	}

	return len(input), nil
}

// Resize tells the shell its terminal has a new size.
func (s *Session) Resize(_ context.Context, cols, rows uint) error {
	if cols < 1 || cols > tunnel.MaxTerminalSide || rows < 1 || rows > tunnel.MaxTerminalSide {
		return ErrInvalidSize
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if err := tunnel.WriteResize(s.stream, uint16(cols), uint16(rows)); err != nil { // #nosec G115 -- checked against MaxTerminalSide above
		return fmt.Errorf("resizing terminal: %w", err)
	}

	return nil
}

// ErrStillRunning is returned by ExitCode while the shell has not ended.
var ErrStillRunning = errors.New("terminal: the shell is still running")

// ExitCode returns the shell's exit code. Call it after Read returned
// io.EOF.
func (s *Session) ExitCode(context.Context) (int, error) {
	if !s.hasExited.Load() {
		return 0, ErrStillRunning
	}

	return int(s.exitCode.Load()), nil
}

// Close ends the session. A shell that is still running loses its terminal,
// which makes it exit.
func (s *Session) Close() error {
	if err := s.stream.Close(); err != nil {
		return fmt.Errorf("closing terminal stream: %w", err)
	}

	return nil
}
