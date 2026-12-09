package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// shellWriteTimeout is how long one write to an attached stream may
	// take. A Kaze that stopped reading is detached, and the shell goes on.
	shellWriteTimeout = 10 * time.Second
	// shellEndWait is how long a request to end a shell waits until it is
	// gone: the hang-up grace, the kill and the last output.
	shellEndWait = hangupGrace + 2*exitWait + time.Second
)

// errTooManyShells is returned by shellKeeper.add when the agent keeps as
// many shells as it may.
var errTooManyShells = errors.New("agent: too many shells")

// errShellsClosed is returned by shellKeeper.add once the agent is
// stopping.
var errShellsClosed = errors.New("agent: shells are closed")

// errShellExists is returned by shellKeeper.add for an ID that is in use.
var errShellExists = errors.New("agent: a shell with this id exists")

// shellProcess is the program behind a kept shell: a shell on this server
// in a pseudo-terminal, or one inside a container through Docker.
type shellProcess interface {
	// Read gives what the shell prints. It fails once the shell is gone,
	// also when programs it started still run, and once End was called.
	Read(p []byte) (int, error)
	// Write sends what the user types.
	Write(p []byte) (int, error)
	// Resize gives the terminal a new size.
	Resize(cols, rows uint16) error
	// ExitCode returns the shell's exit code once Read failed. hasCode is
	// false when it is not known.
	ExitCode() (code int32, hasCode bool)
	// End hangs the shell up, and kills it when it does not leave. It
	// returns once the shell is gone or there is nothing more to try.
	End()
	// Close frees what is left once the shell is gone.
	Close()
}

// shellKeeper holds the shells this agent keeps running between streams.
// It is safe for use by several goroutines.
type shellKeeper struct {
	logger *slog.Logger

	mu       sync.Mutex
	shells   map[string]*keptShell
	isClosed bool
	// running counts the goroutines of the shells.
	running sync.WaitGroup
}

func newShellKeeper(logger *slog.Logger) *shellKeeper {
	return &shellKeeper{logger: logger, shells: map[string]*keptShell{}}
}

// shellOptions is what a new shell is started with.
type shellOptions struct {
	id        string
	container string
	idle      time.Duration
	warn      time.Duration
	// detachedIdle is the limit while no stream is attached.
	detachedIdle time.Duration
}

// add starts keeping a shell whose process has started, and runs it until
// it ends. The caller attaches the first stream.
func (k *shellKeeper) add(options shellOptions, process shellProcess) (*keptShell, error) {
	now := time.Now()

	shell := &keptShell{
		keeper:    k,
		id:        options.id,
		container: options.container,
		startedAt: now,
		process:   process,
		idle:      options.idle,
		warn:      options.warn,
		// A limit longer than the attached one is never what Kaze meant.
		detachedIdle: min(cmp.Or(options.detachedIdle, options.idle), options.idle),
		activity:     make(chan struct{}, 1),
		done:         make(chan struct{}),
	}
	shell.lastActivity.Store(now.UnixNano())

	k.mu.Lock()
	defer k.mu.Unlock()

	switch {
	case k.isClosed:
		return nil, errShellsClosed
	case k.shells[options.id] != nil:
		return nil, errShellExists
	case len(k.shells) >= tunnel.MaxShellsPerAgent:
		return nil, errTooManyShells
	}

	k.shells[options.id] = shell

	k.running.Go(shell.run)
	k.running.Go(shell.watchIdle)

	return shell, nil
}

func (k *shellKeeper) get(id string) *keptShell {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.shells[id]
}

func (k *shellKeeper) remove(shell *keptShell) {
	k.mu.Lock()
	defer k.mu.Unlock()

	if k.shells[shell.id] == shell {
		delete(k.shells, shell.id)
	}
}

// list describes the shells that are running.
func (k *shellKeeper) list() []tunnel.ShellInfo {
	k.mu.Lock()

	shells := make([]*keptShell, 0, len(k.shells))
	for _, shell := range k.shells {
		shells = append(shells, shell)
	}

	k.mu.Unlock()

	infos := make([]tunnel.ShellInfo, 0, len(shells))

	for _, shell := range shells {
		infos = append(infos, shell.info())
	}

	return infos
}

// closeAll ends every shell, telling attached streams that the agent is
// stopping, refuses new ones and waits until they are gone.
func (k *shellKeeper) closeAll() {
	k.mu.Lock()
	k.isClosed = true

	shells := make([]*keptShell, 0, len(k.shells))
	for _, shell := range k.shells {
		shells = append(shells, shell)
	}

	k.mu.Unlock()

	for _, shell := range shells {
		shell.end(tunnel.ClosedAgentStopping)
	}

	k.running.Wait()
}

// keptShell is one shell the agent keeps. At most one stream is attached
// to it at a time; while none is, its output is only kept.
type keptShell struct {
	keeper    *shellKeeper
	id        string
	container string
	startedAt time.Time
	process   shellProcess
	idle      time.Duration
	warn      time.Duration
	// detachedIdle is the limit while no stream is attached. It is at most
	// idle.
	detachedIdle time.Duration

	// lastActivity is when something was last typed or printed, in Unix
	// nanoseconds.
	lastActivity atomic.Int64
	// activity nudges the idle watch: something happened, or a stream
	// attached or went away.
	activity chan struct{}
	// done is closed once the shell is gone and its stream told so.
	done    chan struct{}
	endOnce sync.Once

	// mu orders the output: what is kept, sent to a stream that attaches,
	// and what follows, all go out in the order printed.
	mu sync.Mutex
	// history is the latest output, at most tunnel.MaxShellHistoryBytes.
	history []byte
	// attached is the stream that is attached; nil when none is.
	attached net.Conn
	// endReason is set when the shell is ended on purpose; zero when it
	// exits by itself.
	endReason tunnel.ClosedReason
	isDone    bool
}

func (s *keptShell) info() tunnel.ShellInfo {
	s.mu.Lock()
	isAttached := s.attached != nil
	s.mu.Unlock()

	return tunnel.ShellInfo{
		ID:             s.id,
		Container:      s.container,
		StartedAt:      s.startedAt.UTC(),
		LastActivityAt: time.Unix(0, s.lastActivity.Load()).UTC(),
		IsAttached:     isAttached,
	}
}

// touch records activity: typing, output, or a stream attaching.
func (s *keptShell) touch() {
	s.lastActivity.Store(time.Now().UnixNano())
	s.nudge()
}

// nudge has the idle watch look again, without counting as activity.
func (s *keptShell) nudge() {
	select {
	case s.activity <- struct{}{}:
	default:
	}
}

// run passes the shell's output on until the shell is gone, then tells the
// attached stream how it ended and forgets the shell.
func (s *keptShell) run() {
	buffer := make([]byte, terminalChunk)

	for {
		count, err := s.process.Read(buffer)
		if count > 0 {
			s.touch()
			s.output(buffer[:count])
		}

		// On Linux a terminal whose shell has ended fails with EIO, not
		// EOF. Either way there is nothing more to read.
		if err != nil {
			break
		}
	}

	s.mu.Lock()
	reason := s.endReason
	s.mu.Unlock()

	code, hasCode := int32(-1), false
	if reason == 0 {
		code, hasCode = s.process.ExitCode()
	}

	s.mu.Lock()
	s.isDone = true

	if s.attached != nil {
		switch {
		case reason != 0:
			s.writeLocked(func(conn net.Conn) error { return tunnel.WriteClosed(conn, reason) })
		case hasCode:
			s.writeLocked(func(conn net.Conn) error { return tunnel.WriteExit(conn, code) })
		default:
			// Gone without a word: the stream ends without an exit frame.
		}

		if s.attached != nil {
			_ = s.attached.Close()
			s.attached = nil
		}
	}

	s.mu.Unlock()

	s.keeper.remove(s)
	// A shell that ended by itself may leave programs in the background
	// holding its terminal; End takes care of them.
	s.endOnce.Do(s.process.End)
	s.process.Close()
	close(s.done)

	s.keeper.logger.Info("shell ended",
		slog.String("shell", s.id),
		slog.Bool("in_container", s.container != ""),
		slog.Bool("exited", hasCode),
		slog.Int("exit_code", int(code)),
		slog.Int("reason", int(reason)),
	)
}

// output keeps what the shell printed and sends it to the attached stream.
func (s *keptShell) output(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.history = append(s.history, data...)
	if over := len(s.history) - tunnel.MaxShellHistoryBytes; over > 0 {
		// Dropping a little more than needed copies less often.
		drop := min(len(s.history), over+tunnel.MaxShellHistoryBytes/8)
		s.history = append(s.history[:0], s.history[drop:]...)
	}

	s.writeLocked(func(conn net.Conn) error { return tunnel.WriteData(conn, data) })
}

// writeLocked writes to the attached stream, if any, and detaches it when
// the write fails. s.mu is held.
func (s *keptShell) writeLocked(write func(conn net.Conn) error) {
	conn := s.attached
	if conn == nil {
		return
	}

	_ = conn.SetWriteDeadline(time.Now().Add(shellWriteTimeout))

	if err := write(conn); err != nil {
		_ = conn.Close()
		s.attached = nil
		s.nudge()

		return
	}

	_ = conn.SetWriteDeadline(time.Time{})
}

// attach makes conn the shell's stream: it sends the kept output and says
// where it ends, then passes on what follows and applies what Kaze sends,
// until the stream ends, another one attaches or the shell is gone. It
// reports false when the shell was already gone.
func (s *keptShell) attach(conn net.Conn, cols, rows uint16) bool {
	s.mu.Lock()

	if s.isDone {
		s.mu.Unlock()

		return false
	}

	if s.attached != nil {
		previous := s.attached
		s.writeLocked(func(conn net.Conn) error { return tunnel.WriteClosed(conn, tunnel.ClosedTakenOver) })

		_ = previous.Close()
	}

	s.attached = conn

	history := s.history
	s.writeLocked(func(conn net.Conn) error { return tunnel.WriteData(conn, history) })
	// Output waits for s.mu, so everything after this frame is new.
	s.writeLocked(func(conn net.Conn) error { return tunnel.WriteReplayed(conn) })

	isAttached := s.attached == conn
	s.mu.Unlock()

	if !isAttached {
		return true
	}

	// A resize can fail when the shell has just ended. The terminal keeps
	// its old size then, which harms nothing.
	_ = s.process.Resize(cols, rows)
	s.touch()

	s.readInput(conn)

	s.mu.Lock()
	if s.attached == conn {
		s.attached = nil
		s.nudge()
	}
	s.mu.Unlock()

	_ = conn.Close()

	return true
}

// readInput applies the frames Kaze sends until the stream ends or sends
// something that is not in the protocol.
func (s *keptShell) readInput(conn net.Conn) {
	buffer := make([]byte, terminalChunk)

	for {
		frame, err := tunnel.ReadFrame(conn, buffer)
		if err != nil {
			return
		}

		switch frame.Kind {
		case tunnel.FrameData:
			s.touch()

			if _, err := s.process.Write(frame.Data); err != nil {
				return
			}
		case tunnel.FrameResize:
			s.touch()
			_ = s.process.Resize(frame.Cols, frame.Rows)
		case tunnel.FrameExit, tunnel.FrameIdleWarning, tunnel.FrameClosed, tunnel.FrameReplayed:
			// Only the agent sends these.
			return
		}
	}
}

// end ends the shell for the given reason. It returns at once; done is
// closed when the shell is gone.
func (s *keptShell) end(reason tunnel.ClosedReason) {
	s.mu.Lock()
	if s.endReason == 0 && !s.isDone {
		s.endReason = reason
	}
	s.mu.Unlock()

	s.keeper.running.Go(func() { s.endOnce.Do(s.process.End) })
}

// watchIdle ends the shell once nothing was typed or printed for s.idle
// while a stream is attached, or for s.detachedIdle while none is. A while
// before the attached limit, it warns the stream; nobody is there to warn
// while none is attached. Any activity starts the wait over.
func (s *keptShell) watchIdle() {
	timer := time.NewTimer(0)
	defer timer.Stop()

	// warnedAt is the lastActivity the warning was sent for; a new
	// activity needs a new warning.
	var warnedAt int64

	for {
		select {
		case <-s.done:
			return
		case <-s.activity:
		case <-timer.C:
		}

		last := s.lastActivity.Load()
		idleFor := time.Since(time.Unix(0, last))

		s.mu.Lock()
		isAttached := s.attached != nil
		s.mu.Unlock()

		var wait time.Duration

		switch {
		case !isAttached && idleFor >= s.detachedIdle, idleFor >= s.idle:
			s.end(tunnel.ClosedIdle)

			return
		case !isAttached:
			wait = s.detachedIdle - idleFor
		case idleFor < s.idle-s.warn:
			wait = s.idle - s.warn - idleFor
		default:
			if warnedAt != last {
				warnedAt = last
				seconds := uint32((s.idle - idleFor).Round(time.Second) / time.Second) // #nosec G115 -- at most the limit Kaze sent, a uint32

				s.mu.Lock()
				s.writeLocked(func(conn net.Conn) error { return tunnel.WriteIdleWarning(conn, seconds) })
				s.mu.Unlock()
			}

			wait = s.idle - idleFor
		}

		// The timer has fired or is stopped here, so Reset needs no drain
		// (Go 1.23 timers).
		timer.Reset(wait)
	}
}

// serveShell serves a shell stream: opening, attaching to, ending or
// listing the shells the agent keeps.
//
// security: opening a shell on the server needs what a terminal stream
// needs, and no_terminal turns it off the same way. A shell in a container
// is what Kaze's Docker streams could start anyway.
func (a *Agent) serveShell(ctx context.Context, stream *tunnel.Incoming) {
	var header tunnel.ShellHeader
	if err := json.Unmarshal(stream.Header, &header); err != nil {
		a.refuse(ctx, stream, "The shell request is not one this agent understands. Upgrade the agent.")

		return
	}

	if err := header.Validate(); err != nil {
		a.refuse(ctx, stream, "The shell request is not valid: "+strings.TrimPrefix(err.Error(), tunnel.ErrInvalidShell.Error()+": ")+".")

		return
	}

	switch header.Action {
	case tunnel.ShellList:
		a.listShells(ctx, stream)
	case tunnel.ShellEnd:
		a.endShell(stream, header.ID)
	case tunnel.ShellAttach:
		a.attachShell(ctx, stream, header)
	case tunnel.ShellOpen:
		a.openShell(ctx, stream, header)
	}
}

func (a *Agent) listShells(ctx context.Context, stream *tunnel.Incoming) {
	conn, err := stream.Accept()
	if err != nil {
		return
	}

	if err := tunnel.WriteShellList(conn, a.shells.list()); err != nil {
		a.logger.DebugContext(ctx, "sending the shell list", slog.Any("error", err))
	}
}

// endShell ends a shell and answers once it is gone. A shell that is not
// there is fine: it is gone.
func (a *Agent) endShell(stream *tunnel.Incoming, id string) {
	shell := a.shells.get(id)

	if _, err := stream.Accept(); err != nil {
		return
	}

	if shell != nil {
		shell.end(tunnel.ClosedEnded)
		waitWithin(shell.done, shellEndWait)
	}
}

func (a *Agent) attachShell(ctx context.Context, stream *tunnel.Incoming, header tunnel.ShellHeader) {
	shell := a.shells.get(header.ID)
	if shell == nil {
		a.refuse(ctx, stream, "This terminal has ended.")

		return
	}

	conn, err := stream.Accept()
	if err != nil {
		return
	}

	if !shell.attach(conn, header.Cols, header.Rows) {
		_ = conn.Close()
	}
}

// openShell starts a shell and attaches the stream to it.
func (a *Agent) openShell(ctx context.Context, stream *tunnel.Incoming, header tunnel.ShellHeader) {
	if header.Container == "" && a.cfg.NoTerminal {
		a.refuse(ctx, stream, "The host terminal is turned off on this server (no_terminal in the agent's config).")

		return
	}

	if a.shells.get(header.ID) != nil {
		a.refuse(ctx, stream, "A terminal with this ID is open already.")

		return
	}

	var (
		process shellProcess
		reason  string
	)

	if header.Container == "" {
		process, reason = a.startHostShell(ctx, header.Cols, header.Rows)
	} else {
		process, reason = a.startContainerShell(ctx, header)
	}

	if process == nil {
		a.refuse(ctx, stream, reason)

		return
	}

	shell, err := a.shells.add(shellOptions{
		id:           header.ID,
		container:    header.Container,
		idle:         time.Duration(header.IdleSeconds) * time.Second,
		warn:         time.Duration(header.WarnSeconds) * time.Second,
		detachedIdle: time.Duration(header.DetachedIdleSeconds) * time.Second,
	}, process)
	if err != nil {
		process.End()
		process.Close()

		switch {
		case errors.Is(err, errTooManyShells):
			a.refuse(ctx, stream, "This server has too many open terminals. Close some first.")
		case errors.Is(err, errShellExists):
			a.refuse(ctx, stream, "A terminal with this ID is open already.")
		default:
			a.refuse(ctx, stream, "The agent is stopping. Try again in a minute.")
		}

		return
	}

	conn, err := stream.Accept()
	if err != nil {
		// Kaze never learns of this shell; it must not run unseen.
		a.logger.DebugContext(ctx, "accepting shell stream", slog.Any("error", err))
		shell.end(tunnel.ClosedEnded)

		return
	}

	// What is typed and shown is never logged, only that a shell ran.
	a.logger.InfoContext(ctx, "shell opened",
		slog.String("shell", header.ID),
		slog.Bool("in_container", header.Container != ""),
	)

	shell.attach(conn, header.Cols, header.Rows)
}
