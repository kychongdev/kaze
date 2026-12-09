package agent

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/moby/moby/client"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// execCallTimeout bounds one call to Docker about a container's shell.
	execCallTimeout = 30 * time.Second
	// execPollInterval is how often Docker is asked whether a container's
	// shell is still running, while waiting for it to end.
	execPollInterval = 200 * time.Millisecond
)

// hostShell is a shell on this server in a pseudo-terminal.
type hostShell struct {
	command  *exec.Cmd
	terminal *os.File
	// exited is closed once the shell has exited; code holds its exit
	// code from then on.
	exited chan struct{}
	code   int32
}

// startHostShell starts the account's shell in a terminal of the given
// size. On failure it returns nil and the reason for Kaze.
func (a *Agent) startHostShell(ctx context.Context, cols, rows uint16) (shellProcess, string) {
	account, err := lookupShellAccount(a.cfg.shellUser())
	if err != nil {
		a.logger.WarnContext(ctx, "host terminal refused", slog.Any("error", err))

		return nil, "The agent cannot open a shell as " + a.cfg.shellUser() + " on this server. Its log says why."
	}

	command := account.command()

	terminal, err := pty.StartWithSize(command, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		a.logger.WarnContext(ctx, "starting host terminal", slog.Any("error", err))

		return nil, "The shell could not be started on this server. The agent's log says why."
	}

	shell := &hostShell{command: command, terminal: terminal, exited: make(chan struct{})}

	go func() {
		shell.code = exitCodeOf(command.Wait())
		close(shell.exited)
	}()

	return shell, ""
}

func (h *hostShell) Read(p []byte) (int, error) {
	return h.terminal.Read(p) //nolint:wrapcheck // a pass-through: the caller only stops on it
}

func (h *hostShell) Write(p []byte) (int, error) {
	return h.terminal.Write(p) //nolint:wrapcheck // a pass-through: the caller only stops on it
}

func (h *hostShell) Resize(cols, rows uint16) error {
	return pty.Setsize(h.terminal, &pty.Winsize{Cols: cols, Rows: rows}) //nolint:wrapcheck // the caller ignores it
}

func (h *hostShell) ExitCode() (int32, bool) {
	timer := time.NewTimer(exitWait)
	defer timer.Stop()

	select {
	case <-h.exited:
		return h.code, true
	case <-timer.C:
		return 0, false
	}
}

// End closes the terminal, which hangs up the programs in it, and signals
// the shell's process group as well, for programs that put themselves in
// the background. What does not leave within the grace is killed.
func (h *hostShell) End() {
	_ = h.terminal.Close()

	signalGroup(h.command, syscall.SIGHUP)

	timer := time.NewTimer(hangupGrace)
	defer timer.Stop()

	select {
	case <-h.exited:
		return
	case <-timer.C:
	}

	signalGroup(h.command, syscall.SIGKILL)
	<-h.exited
}

func (h *hostShell) Close() {
	_ = h.terminal.Close()
}

// containerShell is a shell inside a container, started through Docker.
type containerShell struct {
	docker   *client.Client
	logger   *slog.Logger
	execID   string
	attached client.HijackedResponse
}

// startContainerShell starts the header's command inside its container,
// with a terminal. On failure it returns nil and the reason for Kaze.
func (a *Agent) startContainerShell(ctx context.Context, header tunnel.ShellHeader) (shellProcess, string) {
	callCtx, cancel := context.WithTimeout(ctx, execCallTimeout)
	defer cancel()

	size := client.ConsoleSize{Height: uint(header.Rows), Width: uint(header.Cols)}

	created, err := a.docker.ExecCreate(callCtx, header.Container, client.ExecCreateOptions{
		User:         header.User,
		TTY:          true,
		ConsoleSize:  size,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		Cmd:          header.Command,
	})
	if err != nil {
		a.logger.WarnContext(ctx, "starting a shell in a container", slog.Any("error", err))

		return nil, "The shell could not be started in the container: " + dockerMessage(err)
	}

	attached, err := a.docker.ExecAttach(callCtx, created.ID, client.ExecAttachOptions{TTY: true, ConsoleSize: size})
	if err != nil {
		a.logger.WarnContext(ctx, "attaching to a shell in a container", slog.Any("error", err))

		return nil, "The shell could not be started in the container: " + dockerMessage(err)
	}

	return &containerShell{docker: a.docker, logger: a.logger, execID: created.ID, attached: attached.HijackedResponse}, ""
}

// dockerMessage is the part of a Docker error meant for people, such as
// "No such container: web".
func dockerMessage(err error) string {
	message := err.Error()
	if index := strings.LastIndex(message, "daemon: "); index >= 0 {
		message = message[index+len("daemon: "):]
	}

	return strings.TrimSuffix(message, ".") + "."
}

func (c *containerShell) Read(p []byte) (int, error) {
	return c.attached.Reader.Read(p) //nolint:wrapcheck // a pass-through: the caller only stops on it
}

func (c *containerShell) Write(p []byte) (int, error) {
	return c.attached.Conn.Write(p) //nolint:wrapcheck // a pass-through: the caller only stops on it
}

func (c *containerShell) Resize(cols, rows uint16) error {
	ctx, cancel := context.WithTimeout(context.Background(), execCallTimeout)
	defer cancel()

	_, err := c.docker.ExecResize(ctx, c.execID, client.ExecResizeOptions{Height: uint(rows), Width: uint(cols)})

	return err //nolint:wrapcheck // the caller ignores it
}

func (c *containerShell) ExitCode() (int32, bool) {
	inspected, isGone := c.waitGone(exitWait)
	if !isGone {
		return 0, false
	}

	return int32(inspected.ExitCode), true // #nosec G115 -- an exit code fits in 32 bits
}

// End ends the shell. Docker has no call for that: a shell whose terminal
// is closed keeps running. So the agent signals the process itself, which
// it can when it runs on the same machine as Docker, as it does in
// production.
func (c *containerShell) End() {
	inspected, err := c.inspect()

	_ = c.attached.Conn.Close()

	if err != nil || !inspected.Running {
		return
	}

	signalExecProcess(inspected, syscall.SIGHUP)

	if _, isGone := c.waitGone(hangupGrace); isGone {
		return
	}

	signalExecProcess(inspected, syscall.SIGKILL)

	if _, isGone := c.waitGone(exitWait); !isGone {
		c.logger.Warn("a shell in a container could not be ended; it may still run there",
			slog.String("container", inspected.ContainerID))
	}
}

func (c *containerShell) Close() {
	c.attached.Close()
}

func (c *containerShell) inspect() (client.ExecInspectResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), execCallTimeout)
	defer cancel()

	result, err := c.docker.ExecInspect(ctx, c.execID, client.ExecInspectOptions{})
	if err != nil {
		return client.ExecInspectResult{}, fmt.Errorf("inspecting exec: %w", err)
	}

	return result, nil
}

// waitGone asks Docker until the shell is no longer running, for at most
// limit.
func (c *containerShell) waitGone(limit time.Duration) (client.ExecInspectResult, bool) {
	deadline := time.Now().Add(limit)

	for {
		inspected, err := c.inspect()
		if err != nil {
			return client.ExecInspectResult{}, false
		}

		if !inspected.Running {
			return inspected, true
		}

		if time.Now().After(deadline) {
			return inspected, false
		}

		time.Sleep(execPollInterval)
	}
}

// signalExecProcess signals the process group of a shell in a container.
//
// security: Docker gives the process ID as seen on its own machine. The
// agent signals it only when that process, here, belongs to the
// container: an agent that is not on Docker's machine, or a number that
// was taken by another process since, must not hit something else.
func signalExecProcess(inspected client.ExecInspectResult, signal syscall.Signal) {
	if inspected.PID <= 0 || len(inspected.ContainerID) < 12 {
		return
	}

	cgroup, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", inspected.PID))
	if err != nil || !strings.Contains(string(cgroup), inspected.ContainerID) {
		return
	}

	// The shell leads its own process group in its terminal. A negative
	// PID means the whole group; an error means it is gone.
	_ = syscall.Kill(-inspected.PID, signal)
}
