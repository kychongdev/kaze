// Package terminal opens shells on managed servers and keeps the record of
// who had one, where and when.
//
// An agent of tunnel.ProtocolKeepsShells or later keeps each shell running
// when nobody is attached, so a reload or a lost connection does not end
// it: these are kept shells, and their owner can attach to them again. With
// an older agent, and on the development server, a shell lives as long as
// its stream.
//
// What is typed and shown in a shell is never stored or logged.
package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

// Opener reaches the shells of a server's agent. The hub of connected
// agents is the one in production.
type Opener interface {
	// OpenTerminal starts a shell that lives as long as its stream.
	OpenTerminal(ctx context.Context, serverID uuid.UUID, size tunnel.TerminalHeader) (net.Conn, error)
	// OpenShell opens a stream about the shells the agent keeps.
	OpenShell(ctx context.Context, serverID uuid.UUID, header tunnel.ShellHeader) (net.Conn, error)
	// Protocol returns the tunnel.ProtocolVersion of the server's agent.
	Protocol(serverID uuid.UUID) (version int, isConnected bool)
}

// Allowed reports whether a user may still have a shell of the given kind
// on a server: the account is enabled and holds the permission for the
// server's group. A user that was deleted has no ID.
type Allowed func(ctx context.Context, userID *uuid.UUID, serverID uuid.UUID, kind Kind) (bool, error)

// Service opens terminals and records terminal sessions. Create one with
// New. It is safe for use by several goroutines.
type Service struct {
	opener  Opener
	queries *store.Queries
	now     func() time.Time
	logger  *slog.Logger

	// allowed, when set, is asked by Sweep about each kept shell.
	allowed Allowed

	// serverLocks keeps opening a shell and comparing the records with
	// the agent's list apart, per server: a shell that is being opened is
	// recorded before the agent knows of it.
	serverLocks sync.Map
	// nudge asks Run to sweep now.
	nudge chan struct{}
	// maxAge is how long a terminal may be open; MaxAge but in tests.
	maxAge time.Duration
}

// Option changes how a Service behaves.
type Option func(*Service)

// WithMaxAge replaces MaxAge. Tests use it.
func WithMaxAge(maxAge time.Duration) Option {
	return func(s *Service) {
		s.maxAge = maxAge
	}
}

// WithClock replaces the clock. Tests use it to move time forward.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		s.now = now
	}
}

// WithAllowed makes Sweep end the kept shells whose owner may no longer
// have them.
func WithAllowed(allowed Allowed) Option {
	return func(s *Service) {
		s.allowed = allowed
	}
}

// WithLogger sets where Sweep reports what it ended.
func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// DefaultIdle is how long a terminal may see no activity by default.
const DefaultIdle = 30 * time.Minute

// DefaultDetachedIdle is how long a kept shell may see no activity while
// nobody is connected to it, by default.
const DefaultDetachedIdle = 10 * time.Minute

// MaxAge is how long a terminal may be open, busy or not.
const MaxAge = 24 * time.Hour

// IdleWarning is how long before an idle terminal closes its user is
// warned: a minute, or half the limit when that is shorter.
func IdleWarning(idle time.Duration) time.Duration {
	if warning := time.Minute; warning < idle {
		return warning
	}

	return idle / 2
}

// New returns a Service that reaches servers through opener.
func New(pool *pgxpool.Pool, opener Opener, opts ...Option) *Service {
	s := &Service{
		opener:  opener,
		queries: store.New(pool),
		now:     time.Now,
		logger:  slog.New(slog.DiscardHandler),
		nudge:   make(chan struct{}, 1),
		maxAge:  MaxAge,
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// MaxAge is how long a terminal may be open, busy or not.
func (s *Service) MaxAge() time.Duration {
	return s.maxAge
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

	return newSession(stream, uuid.Nil, false), nil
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

	return id, s.begin(ctx, id, record)
}

func (s *Service) begin(ctx context.Context, id uuid.UUID, record Record) error {
	err := s.queries.CreateTerminalSession(ctx, store.CreateTerminalSessionParams{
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
		return fmt.Errorf("recording terminal session: %w", err)
	}

	return nil
}

// End writes down that a session is over. Ending one twice is fine.
func (s *Service) End(ctx context.Context, id uuid.UUID) error {
	err := s.queries.EndTerminalSession(ctx, store.EndTerminalSessionParams{ID: id, Now: new(s.now())})
	if err != nil {
		return fmt.Errorf("ending terminal session %s: %w", id, err)
	}

	return nil
}

// Session is the stream of a shell running on a server. Read gives what it
// prints and Write sends what the user types. One goroutine may read while
// another writes and resizes.
//
// For a kept shell, closing the session lets go of the shell, which goes on
// running; for another one it ends the shell.
type Session struct {
	stream net.Conn
	// id is the shell's record; uuid.Nil until the caller begins one for a
	// shell that is not kept.
	id     uuid.UUID
	isKept bool
	// onIdleWarning, when set, is told the seconds left when the agent
	// warns that a kept shell is idle.
	onIdleWarning func(seconds int)
	// onReplayed, when set, is called when the agent has sent the output
	// it kept of a kept shell.
	onReplayed func()

	// buffer and pending belong to the reader.
	buffer  []byte
	pending []byte

	// writeMu keeps the frames of Write and Resize whole.
	writeMu sync.Mutex

	hasExited atomic.Bool
	exitCode  atomic.Int32
	// closedReason is set when the agent closed a kept shell's stream
	// without an exit code.
	closedReason atomic.Uint32

	// expiresAt is when a kept shell is ended however busy it is; zero for
	// one that is not kept. now is the service's clock.
	expiresAt time.Time
	now       func() time.Time
}

func newSession(stream net.Conn, id uuid.UUID, isKept bool) *Session {
	return &Session{stream: stream, id: id, isKept: isKept, buffer: make([]byte, outputChunk)}
}

// ID returns the ID of the shell's record. For a kept shell it is also the
// ID to attach to it again with.
func (s *Session) ID() uuid.UUID {
	return s.id
}

// IsKept reports whether the agent keeps the shell running when the
// session is closed.
func (s *Session) IsKept() bool {
	return s.isKept
}

// ExpiresAt is when a kept shell is ended however busy it is. It is zero
// for one that is not kept.
func (s *Session) ExpiresAt() time.Time {
	return s.expiresAt
}

// HasExpired reports whether a kept shell has been open as long as it may.
// A shell ended from elsewhere that has expired was ended for that.
func (s *Session) HasExpired() bool {
	return !s.expiresAt.IsZero() && !s.now().Before(s.expiresAt)
}

// OnIdleWarning sets what is told the seconds left when the agent warns
// that a kept shell is about to be ended for lack of activity. Set it
// before the first Read.
func (s *Session) OnIdleWarning(warn func(seconds int)) {
	s.onIdleWarning = warn
}

// OnReplayed sets what is called once Read has given out everything the
// agent had kept of a kept shell: what Read gives from then on is printed
// now. What a terminal answers to the kept output must not be sent to the
// shell. Set it before the first Read.
func (s *Session) OnReplayed(replayed func()) {
	s.onReplayed = replayed
}

// ClosedError is returned by Read when the agent closed a kept shell's
// stream without the shell having exited by itself.
type ClosedError struct {
	Reason tunnel.ClosedReason
}

func (e *ClosedError) Error() string {
	return fmt.Sprintf("terminal: the agent closed the shell's stream (reason %d)", e.Reason)
}

// HasEnded reports whether the shell is over: it exited, or the agent
// ended it. A kept shell that another stream took over has not ended.
func (s *Session) HasEnded() bool {
	if s.hasExited.Load() {
		return true
	}

	reason := tunnel.ClosedReason(s.closedReason.Load()) // #nosec G115 -- holds one byte
	switch reason {
	case tunnel.ClosedIdle, tunnel.ClosedEnded, tunnel.ClosedAgentStopping:
		return true
	case tunnel.ClosedTakenOver:
		return false
	default:
		return false
	}
}

// Read reads what the shell printed. It returns io.EOF when the shell has
// ended, after which ExitCode is known, and another error when the stream
// broke or was closed first.
func (s *Session) Read(output []byte) (int, error) {
	for len(s.pending) == 0 {
		if s.hasExited.Load() {
			return 0, io.EOF
		}

		if reason := s.closedReason.Load(); reason != 0 {
			return 0, &ClosedError{Reason: tunnel.ClosedReason(reason)} // #nosec G115 -- holds one byte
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

		s.take(frame)
	}

	count := copy(output, s.pending)
	s.pending = s.pending[count:]

	return count, nil
}

// take applies one frame of the agent, for Read.
func (s *Session) take(frame tunnel.Frame) {
	switch frame.Kind {
	case tunnel.FrameData:
		s.pending = frame.Data
	case tunnel.FrameExit:
		s.exitCode.Store(frame.Code)
		s.hasExited.Store(true)
	case tunnel.FrameIdleWarning:
		if s.onIdleWarning != nil {
			s.onIdleWarning(int(frame.Seconds))
		}
	case tunnel.FrameClosed:
		s.closedReason.Store(uint32(frame.Reason))
	case tunnel.FrameReplayed:
		if s.onReplayed != nil {
			s.onReplayed()
		}
	case tunnel.FrameResize:
		// Only Kaze sends this one; an agent that does is ignored.
	}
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
