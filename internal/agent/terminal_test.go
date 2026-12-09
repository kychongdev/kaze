package agent

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// asSelf makes the host terminal run as whoever runs the tests. Only root
// can start a shell as somebody else.
func asSelf(t *testing.T) func(*Config) {
	t.Helper()

	self, err := user.Current()
	require.NoError(t, err)

	return func(cfg *Config) { cfg.ShellUser = self.Username }
}

// shellStream is Kaze's end of a terminal stream.
type shellStream struct {
	t      *testing.T
	conn   net.Conn
	output strings.Builder
	// replayedAt is how much output had come when the agent said that the
	// output it kept was through; nil until it did.
	replayedAt *int
}

// keep adds a frame that is not the end of the stream to what was read.
func (s *shellStream) keep(frame tunnel.Frame) {
	s.t.Helper()

	switch frame.Kind {
	case tunnel.FrameData:
		s.output.Write(frame.Data)
	case tunnel.FrameReplayed:
		require.Nil(s.t, s.replayedAt, "the agent says once where the kept output ends")

		s.replayedAt = new(s.output.Len())
	case tunnel.FrameResize, tunnel.FrameExit, tunnel.FrameIdleWarning, tunnel.FrameClosed:
		require.Failf(s.t, "unexpected frame", "%+v", frame)
	}
}

func openShell(t *testing.T, session *tunnel.Session, cols, rows uint16) *shellStream {
	t.Helper()

	conn, err := session.Open(t.Context(), tunnel.StreamTerminal, tunnel.TerminalHeader{Cols: cols, Rows: rows})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return &shellStream{t: t, conn: conn}
}

func (s *shellStream) send(text string) {
	s.t.Helper()
	require.NoError(s.t, tunnel.WriteData(s.conn, []byte(text)))
}

// readUntil reads output until it contains text.
func (s *shellStream) readUntil(text string) {
	s.t.Helper()
	require.NoError(s.t, s.conn.SetReadDeadline(time.Now().Add(waitFor)))

	for !strings.Contains(s.output.String(), text) {
		frame, err := tunnel.ReadFrame(s.conn, nil)
		require.NoError(s.t, err, "waiting for %q, got so far: %q", text, s.output.String())

		s.keep(frame)
	}
}

// readExit reads until the agent reports the shell's exit code.
func (s *shellStream) readExit() int32 {
	s.t.Helper()
	require.NoError(s.t, s.conn.SetReadDeadline(time.Now().Add(waitFor)))

	for {
		frame, err := tunnel.ReadFrame(s.conn, nil)
		require.NoError(s.t, err, "waiting for the exit frame, got so far: %q", s.output.String())

		if frame.Kind == tunnel.FrameExit {
			return frame.Code
		}

		s.keep(frame)
	}
}

func TestAgent_Terminal_RunsAShell(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	logs, _ := startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
	shell := openShell(t, kaze.nextSession(), 100, 30)

	// The terminal echoes what is typed, so the marker is computed by the
	// shell: "marker-42" can only come from the command having run.
	shell.send("echo marker-$((40+2)); stty size\n")
	shell.readUntil("marker-42")
	shell.readUntil("30 100")

	require.NoError(t, tunnel.WriteResize(shell.conn, 132, 43))
	shell.send("stty size\n")
	shell.readUntil("43 132")

	shell.send("echo term-$TERM-user-$USER-end\n")
	shell.readUntil("term-xterm-256color-user-")
	assert.NotContains(t, shell.output.String(), "user--end", "USER is set")

	shell.send("exit 3\n")
	assert.Equal(t, int32(3), shell.readExit())

	// After the exit code the agent closes the stream.
	require.NoError(t, shell.conn.SetReadDeadline(time.Now().Add(waitFor)))

	_, err := tunnel.ReadFrame(shell.conn, nil)
	require.ErrorIs(t, err, io.EOF)

	require.Eventually(t, func() bool {
		return strings.Contains(logs.String(), "host terminal closed")
	}, waitFor, 10*time.Millisecond)

	// security: a shell is logged, what happened in it is not.
	assert.Contains(t, logs.String(), "host terminal opened")
	assert.NotContains(t, logs.String(), "marker")
}

func TestAgent_Terminal_EndsTheShellWhenKazeHangsUp(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
	shell := openShell(t, kaze.nextSession(), 80, 24)

	// The shell says who it is and then waits, as a forgotten one would.
	shell.send("echo shell-pid-$$-end; sleep 300\n")
	shell.readUntil("-end\r\n")

	found := regexp.MustCompile(`shell-pid-(\d+)-end`).FindStringSubmatch(shell.output.String())
	require.Len(t, found, 2, "output: %q", shell.output.String())

	pid, err := strconv.Atoi(found[1])
	require.NoError(t, err)
	require.NoError(t, syscall.Kill(pid, 0), "the shell is running")

	require.NoError(t, shell.conn.Close())

	// Nobody is at the terminal any more, so nothing may stay behind.
	require.Eventually(t, func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}, waitFor, 20*time.Millisecond, "the shell outlived its terminal")
}

func TestAgent_Terminal_Refusals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		change   func(*Config)
		header   any
		expected string
	}{
		{
			name:     "turned off on this server",
			change:   func(cfg *Config) { cfg.NoTerminal = true },
			header:   tunnel.TerminalHeader{Cols: 80, Rows: 24},
			expected: "turned off on this server",
		},
		{
			name:     "no size",
			header:   nil,
			expected: "terminal size is missing or out of range",
		},
		{
			name:     "size out of range",
			header:   tunnel.TerminalHeader{Cols: 0, Rows: 24},
			expected: "terminal size is missing or out of range",
		},
		{
			name:     "an account that does not exist",
			change:   func(cfg *Config) { cfg.ShellUser = "kaze-no-such-user" },
			header:   tunnel.TerminalHeader{Cols: 80, Rows: 24},
			expected: "cannot open a shell as kaze-no-such-user",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			changes := []func(*Config){asSelf(t)}
			if tt.change != nil {
				changes = append(changes, tt.change)
			}

			kaze := newFakeKaze(t)
			startAgent(t, kaze, fakeDaemon(t, ""), changes...)

			_, err := kaze.nextSession().Open(t.Context(), tunnel.StreamTerminal, tt.header)

			refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
			require.True(t, isRefused, "got %v", err)
			assert.Contains(t, refused.Reason, tt.expected)
		})
	}
}

func TestAgent_Terminal_OnlyRootBecomesSomebodyElse(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("the tests run as root, which may start a shell as anybody")
	}

	kaze := newFakeKaze(t)
	logs, _ := startAgent(t, kaze, fakeDaemon(t, ""))

	// Without a setting the shell user is root.
	_, err := kaze.nextSession().Open(t.Context(), tunnel.StreamTerminal, tunnel.TerminalHeader{Cols: 80, Rows: 24})

	refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.Contains(t, refused.Reason, "cannot open a shell as root")
	assert.Contains(t, logs.String(), "does not run as root")
}

func TestExitCodeOf(t *testing.T) {
	t.Parallel()

	assert.Equal(t, int32(0), exitCodeOf(nil))
	assert.Equal(t, int32(-1), exitCodeOf(errors.New("could not wait")))

	err := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 9").Run()
	assert.Equal(t, int32(9), exitCodeOf(err))
}

func TestShellOf_UnknownAccountGetsThePlainShell(t *testing.T) {
	t.Parallel()

	assert.Equal(t, fallbackShell, shellOf("kaze-no-such-user"))
}

func TestConfig_ShellUser(t *testing.T) {
	t.Parallel()

	valid := Config{ServerURL: "https://kaze.example.com", ServerID: [16]byte{1}, Credential: "secret"}
	require.NoError(t, valid.validate())
	assert.Equal(t, DefaultShellUser, valid.shellUser())

	for _, name := range []string{"deploy", "www-data", "_svc", "a.b"} {
		valid.ShellUser = name
		require.NoError(t, valid.validate(), name)
		assert.Equal(t, name, valid.shellUser())
	}

	for _, name := range []string{"-rf", "root;id", "two words", "a/b", strings.Repeat("x", 33)} {
		valid.ShellUser = name
		require.ErrorIs(t, valid.validate(), ErrInvalidConfig, name)
	}
}
