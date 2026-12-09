package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// DefaultShellUser is the account the host terminal runs as.
	DefaultShellUser = "root"

	// fallbackShell is used for an account without a shell of its own.
	fallbackShell = "/bin/sh"
	// passwdPath lists the accounts of the server and their shells.
	passwdPath = "/etc/passwd"
	// passwdFields is the number of fields of a line in passwdPath; the
	// shell is the last one.
	passwdFields = 7

	// terminalType is what programs in the shell are told the terminal
	// understands. The dashboard's terminal speaks xterm.
	terminalType = "xterm-256color"
	// shellPath is the search path of a new shell. The account's own
	// profile usually sets its own on top.
	shellPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

	// terminalChunk is how much shell output is read at once.
	terminalChunk = 32 << 10
	// exitWait is how long the agent waits for a shell's exit code after
	// its terminal closed, and for its last output after it exited.
	exitWait = time.Second
	// hangupGrace is how long a shell gets to end after its terminal was
	// taken away, before it is killed.
	hangupGrace = 5 * time.Second
)

// shellAccount is the account a host terminal runs as.
type shellAccount struct {
	name   string
	uid    uint32
	gid    uint32
	groups []uint32
	home   string
	shell  string
}

// serveTerminal runs a shell on this server for one stream. The user's
// keys arrive as frames and the shell's output goes back the same way.
//
// security: whoever opens this stream has a shell as shell_user, root by
// default. Kaze only opens it for users with the terminal.open permission,
// and the server's owner can turn it off for good with no_terminal, which
// Kaze cannot change.
func (a *Agent) serveTerminal(ctx context.Context, stream *tunnel.Incoming) {
	if a.cfg.NoTerminal {
		a.refuse(ctx, stream, "The host terminal is turned off on this server (no_terminal in the agent's config).")

		return
	}

	var header tunnel.TerminalHeader
	if err := json.Unmarshal(stream.Header, &header); err != nil || !header.IsValid() {
		a.refuse(ctx, stream, "The terminal size is missing or out of range.")

		return
	}

	account, err := lookupShellAccount(a.cfg.shellUser())
	if err != nil {
		a.logger.WarnContext(ctx, "host terminal refused", slog.Any("error", err))
		a.refuse(ctx, stream, "The agent cannot open a shell as "+a.cfg.shellUser()+" on this server. Its log says why.")

		return
	}

	command := account.command()

	terminal, err := pty.StartWithSize(command, &pty.Winsize{Cols: header.Cols, Rows: header.Rows})
	if err != nil {
		a.logger.WarnContext(ctx, "starting host terminal", slog.Any("error", err))
		a.refuse(ctx, stream, "The shell could not be started on this server. The agent's log says why.")

		return
	}

	exited := make(chan int32, 1)

	go func() { exited <- exitCodeOf(command.Wait()) }()

	kaze, err := stream.Accept()
	if err != nil {
		a.logger.DebugContext(ctx, "accepting terminal stream", slog.Any("error", err))
		endShell(command, terminal, exited)

		return
	}

	// What is typed and shown is never logged, only that a shell ran.
	a.logger.InfoContext(ctx, "host terminal opened", slog.String("user", account.name))

	code, hasCode := runShell(ctx, kaze, terminal, exited)

	_ = kaze.Close()

	if !hasCode {
		endShell(command, terminal, exited)
	}

	_ = terminal.Close()

	a.logger.InfoContext(ctx, "host terminal closed",
		slog.String("user", account.name),
		slog.Bool("shell_exited", hasCode),
		slog.Int("exit_code", int(code)),
	)
}

// runShell copies between the stream and the shell's terminal until the
// shell ends, Kaze goes away or ctx is cancelled. When the shell ended by
// itself it tells Kaze the exit code and reports it.
func runShell(ctx context.Context, kaze io.ReadWriter, terminal *os.File, exited <-chan int32) (code int32, hasCode bool) {
	// The output and the exit frame are written from two goroutines.
	out := &lockedWriter{w: kaze}

	outputDone := make(chan struct{})
	inputDone := make(chan struct{})

	go func() {
		defer close(outputDone)

		copyOutput(out, terminal)
	}()

	go func() {
		defer close(inputDone)

		copyInput(terminal, kaze)
	}()

	select {
	case code = <-exited:
		hasCode = true
	case <-outputDone:
		// The terminal closed. That is almost always the shell ending, and
		// its exit code is about to arrive.
		code, hasCode = receiveWithin(exited, exitWait)
	case <-inputDone:
	case <-ctx.Done():
	}

	if !hasCode {
		return 0, false
	}

	// Give the last output a moment to be sent before the exit code. A
	// program left running in the background can keep the terminal open,
	// so this does not wait for ever.
	waitWithin(outputDone, exitWait)

	_ = tunnel.WriteExit(out, code)

	return code, true
}

// copyOutput sends what the shell prints to Kaze until the terminal closes
// or Kaze is gone.
func copyOutput(kaze io.Writer, terminal io.Reader) {
	buffer := make([]byte, terminalChunk)

	for {
		count, err := terminal.Read(buffer)
		if count > 0 {
			if writeErr := tunnel.WriteData(kaze, buffer[:count]); writeErr != nil {
				return
			}
		}

		// On Linux a terminal whose shell has ended fails with EIO, not
		// EOF. Either way there is nothing more to read.
		if err != nil {
			return
		}
	}
}

// copyInput applies the frames Kaze sends: keys go to the shell and a new
// size to its terminal. It returns when Kaze closes the stream or sends
// something that is not in the protocol.
func copyInput(terminal *os.File, kaze io.Reader) {
	buffer := make([]byte, terminalChunk)

	for {
		frame, err := tunnel.ReadFrame(kaze, buffer)
		if err != nil {
			return
		}

		switch frame.Kind {
		case tunnel.FrameData:
			if _, err := terminal.Write(frame.Data); err != nil {
				return
			}
		case tunnel.FrameResize:
			// A resize can fail when the shell has just ended. The
			// terminal keeps its old size then, which harms nothing.
			_ = pty.Setsize(terminal, &pty.Winsize{Cols: frame.Cols, Rows: frame.Rows})
		case tunnel.FrameExit, tunnel.FrameIdleWarning, tunnel.FrameClosed, tunnel.FrameReplayed:
			// Only the agent sends these.
			return
		}
	}
}

// endShell takes the terminal away from a shell that is still running and
// waits until it is gone, killing it if it does not leave by itself.
func endShell(command *exec.Cmd, terminal *os.File, exited <-chan int32) {
	// Closing the terminal hangs up the programs in it. The signal is sent
	// as well, for a shell that has put itself in the background.
	_ = terminal.Close()

	signalGroup(command, syscall.SIGHUP)

	if _, hasExited := receiveWithin(exited, hangupGrace); hasExited {
		return
	}

	signalGroup(command, syscall.SIGKILL)
	<-exited
}

// signalGroup signals the shell and everything it started. The shell leads
// its own process group, because it was started in a new session.
func signalGroup(command *exec.Cmd, signal syscall.Signal) {
	if command.Process == nil {
		return
	}

	// A negative PID means the whole group. An error means it is gone.
	_ = syscall.Kill(-command.Process.Pid, signal)
}

func exitCodeOf(err error) int32 {
	if err == nil {
		return 0
	}

	if exit, isExit := errors.AsType[*exec.ExitError](err); isExit {
		// -1 for a shell that was ended by a signal.
		return int32(exit.ExitCode()) // #nosec G115 -- an exit code fits in 32 bits
	}

	return -1
}

func receiveWithin(values <-chan int32, limit time.Duration) (int32, bool) {
	timer := time.NewTimer(limit)
	defer timer.Stop()

	select {
	case value := <-values:
		return value, true
	case <-timer.C:
		return 0, false
	}
}

func waitWithin(done <-chan struct{}, limit time.Duration) {
	timer := time.NewTimer(limit)
	defer timer.Stop()

	select {
	case <-done:
	case <-timer.C:
	}
}

// lockedWriter lets two goroutines write whole frames to one stream.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.w.Write(data) //nolint:wrapcheck // a pass-through: callers wrap
}

// lookupShellAccount finds the account a host terminal runs as.
func lookupShellAccount(name string) (shellAccount, error) {
	found, err := user.Lookup(name)
	if err != nil {
		return shellAccount{}, fmt.Errorf("looking up user %q: %w", name, err)
	}

	uid, err := parseID(found.Uid)
	if err != nil {
		return shellAccount{}, fmt.Errorf("user %q: %w", name, err)
	}

	gid, err := parseID(found.Gid)
	if err != nil {
		return shellAccount{}, fmt.Errorf("user %q: %w", name, err)
	}

	account := shellAccount{name: found.Username, uid: uid, gid: gid, home: found.HomeDir, shell: shellOf(found.Username)}

	isSelf := os.Geteuid() >= 0 && uint32(os.Geteuid()) == uid // #nosec G115 -- checked to be non-negative
	if isSelf {
		// A process keeps its own groups; nothing to look up.
		return account, nil
	}

	if os.Geteuid() != 0 {
		return shellAccount{}, fmt.Errorf("the agent does not run as root, so it cannot start a shell as %q", name)
	}

	groupIDs, err := found.GroupIds()
	if err != nil {
		return shellAccount{}, fmt.Errorf("looking up groups of %q: %w", name, err)
	}

	for _, raw := range groupIDs {
		id, err := parseID(raw)
		if err != nil {
			return shellAccount{}, fmt.Errorf("groups of %q: %w", name, err)
		}

		account.groups = append(account.groups, id)
	}

	return account, nil
}

func parseID(raw string) (uint32, error) {
	id, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("id %q is not a number", raw)
	}

	return uint32(id), nil
}

// shellOf returns the login shell of an account, read from the list of
// accounts of the server. An account that is not in the list, or has no
// shell there, gets the plain one.
func shellOf(name string) string {
	file, err := os.Open(passwdPath)
	if err != nil {
		return fallbackShell
	}

	defer func() { _ = file.Close() }()

	lines := bufio.NewScanner(file)
	for lines.Scan() {
		fields := strings.Split(lines.Text(), ":")
		if len(fields) != passwdFields || fields[0] != name {
			continue
		}

		if shell := fields[passwdFields-1]; filepath.IsAbs(shell) {
			return shell
		}

		return fallbackShell
	}

	return fallbackShell
}

// command returns the shell of the account, ready to be started in a
// terminal: as that user, in their home, as a login shell.
func (s shellAccount) command() *exec.Cmd {
	command := &exec.Cmd{
		Path: s.shell,
		// A name that starts with a dash asks for a login shell, which
		// reads the account's profile the way an SSH login does.
		Args: []string{"-" + filepath.Base(s.shell)},
		Dir:  "/",
		// The agent's own environment is not passed on: it belongs to a
		// service, not to a person at a terminal.
		Env: []string{
			"HOME=" + s.home,
			"USER=" + s.name,
			"LOGNAME=" + s.name,
			"SHELL=" + s.shell,
			"TERM=" + terminalType,
			"PATH=" + shellPath,
		},
	}

	if info, err := os.Stat(s.home); err == nil && info.IsDir() {
		command.Dir = s.home
	}

	isSelf := os.Geteuid() >= 0 && uint32(os.Geteuid()) == s.uid // #nosec G115 -- checked to be non-negative
	if !isSelf {
		command.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: s.uid, Gid: s.gid, Groups: s.groups},
		}
	}

	return command
}
