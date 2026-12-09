package agent

import (
	"errors"
	"io"
	"regexp"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// openKept opens a shell the agent keeps, on the server itself, with a
// long idle limit.
func openKept(t *testing.T, session *tunnel.Session, id string) *shellStream {
	t.Helper()

	return openKeptWithin(t, session, id, 30*60, 60)
}

func openKeptWithin(t *testing.T, session *tunnel.Session, id string, idle, warn uint32) *shellStream {
	t.Helper()

	conn, err := session.Open(t.Context(), tunnel.StreamShell, tunnel.ShellHeader{
		Action: tunnel.ShellOpen, ID: id, Cols: 80, Rows: 24, IdleSeconds: idle, WarnSeconds: warn,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return &shellStream{t: t, conn: conn}
}

func attachKept(t *testing.T, session *tunnel.Session, id string, cols, rows uint16) *shellStream {
	t.Helper()

	conn, err := session.Open(t.Context(), tunnel.StreamShell, tunnel.ShellHeader{
		Action: tunnel.ShellAttach, ID: id, Cols: cols, Rows: rows,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return &shellStream{t: t, conn: conn}
}

// readClosed reads until the agent says why the stream ends, and checks
// that the stream then ends.
func (s *shellStream) readClosed() tunnel.ClosedReason {
	s.t.Helper()
	require.NoError(s.t, s.conn.SetReadDeadline(time.Now().Add(waitFor)))

	for {
		frame, err := tunnel.ReadFrame(s.conn, nil)
		require.NoError(s.t, err, "waiting for the closed frame, got so far: %q", s.output.String())

		if frame.Kind == tunnel.FrameClosed {
			_, err := tunnel.ReadFrame(s.conn, nil)
			require.ErrorIs(s.t, err, io.EOF, "the closed frame is the last one")

			return frame.Reason
		}

		s.keep(frame)
	}
}

// readReplayed reads until the agent says that the output it kept is
// through, and returns that output.
func (s *shellStream) readReplayed() string {
	s.t.Helper()
	require.NoError(s.t, s.conn.SetReadDeadline(time.Now().Add(waitFor)))

	for s.replayedAt == nil {
		frame, err := tunnel.ReadFrame(s.conn, nil)
		require.NoError(s.t, err, "waiting for the replayed frame, got so far: %q", s.output.String())

		s.keep(frame)
	}

	return s.output.String()[:*s.replayedAt]
}

// leaveBehind starts a program in the shell that outlives it and keeps its
// terminal open, as a server started with & does. It returns the program's
// process ID; the test's cleanup ends it.
func (s *shellStream) leaveBehind() int {
	s.t.Helper()

	// In a subshell, so the shell has no job to warn about when it exits.
	// The space after $! keeps the shell from reading it as its history.
	s.send("(sleep 120 & left=$! ; echo left-pid-$left-end)\n")
	s.readUntil("-end\r\n")

	found := regexp.MustCompile(`left-pid-(\d+)-end`).FindStringSubmatch(s.output.String())
	require.Len(s.t, found, 2, "output: %q", s.output.String())

	pid, err := strconv.Atoi(found[1])
	require.NoError(s.t, err)
	s.t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	return pid
}

func listKept(t *testing.T, session *tunnel.Session) []tunnel.ShellInfo {
	t.Helper()

	conn, err := session.Open(t.Context(), tunnel.StreamShell, tunnel.ShellHeader{Action: tunnel.ShellList})
	require.NoError(t, err)

	defer func() { _ = conn.Close() }()

	shells, err := tunnel.ReadShellList(conn)
	require.NoError(t, err)

	return shells
}

func endKept(t *testing.T, session *tunnel.Session, id string) {
	t.Helper()

	conn, err := session.Open(t.Context(), tunnel.StreamShell, tunnel.ShellHeader{Action: tunnel.ShellEnd, ID: id})
	require.NoError(t, err)

	defer func() { _ = conn.Close() }()

	// The agent closes the stream once the shell is gone.
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(waitFor)))

	_, err = conn.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF)
}

func TestAgent_Shells_SurviveTheStream(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	logs, _ := startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
	session := kaze.nextSession()
	id := uuid.NewString()

	// A new shell has no old output worth the name, and says so too.
	first := openKept(t, session, id)
	assert.NotContains(t, first.readReplayed(), "before-")
	first.send("echo before-$((40+2))\n")
	first.readUntil("before-42")

	// Kaze lets go of the stream, as when the browser reloads. The shell
	// goes on, and what it prints meanwhile is kept.
	first.send("sleep 0.3; echo meanwhile-$((50+5))\n")
	require.NoError(t, first.conn.Close())

	require.Eventually(t, func() bool {
		shells := listKept(t, session)

		return len(shells) == 1 && !shells[0].IsAttached
	}, waitFor, 20*time.Millisecond)

	shells := listKept(t, session)
	assert.Equal(t, id, shells[0].ID)
	assert.Empty(t, shells[0].Container)
	assert.False(t, shells[0].StartedAt.IsZero())

	// Attaching again sends the kept output first and says where it ends,
	// then goes on live, at the new size.
	second := attachKept(t, session, id, 120, 40)
	assert.Contains(t, second.readReplayed(), "before-42")
	second.readUntil("meanwhile-55")

	second.send("stty size\n")
	second.readUntil("40 120")
	assert.NotContains(t, second.readReplayed(), "40 120")

	assert.True(t, listKept(t, session)[0].IsAttached)

	second.send("exit 4\n")
	assert.Equal(t, int32(4), second.readExit())
	assert.Empty(t, listKept(t, session), "an ended shell is forgotten")

	// security: a shell is logged, what happened in it is not.
	assert.Contains(t, logs.String(), "shell opened")
	assert.NotContains(t, logs.String(), "meanwhile")
}

func TestAgent_Shells_OneStreamAtATime(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
	session := kaze.nextSession()
	id := uuid.NewString()

	first := openKept(t, session, id)
	first.send("echo ready-$((1+1))\n")
	first.readUntil("ready-2")

	// Opening it in another window takes it over.
	second := attachKept(t, session, id, 80, 24)
	assert.Equal(t, tunnel.ClosedTakenOver, first.readClosed())

	second.send("echo here-$((2+2))\n")
	second.readUntil("here-4")

	// Attaching to a shell that is not there is refused with words.
	_, err := session.Open(t.Context(), tunnel.StreamShell, tunnel.ShellHeader{
		Action: tunnel.ShellAttach, ID: uuid.NewString(), Cols: 80, Rows: 24,
	})

	refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.Equal(t, "This terminal has ended.", refused.Reason)
}

func TestAgent_Shells_End(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
	session := kaze.nextSession()
	id := uuid.NewString()

	shell := openKept(t, session, id)
	shell.send("echo shell-pid-$$-end; sleep 300\n")
	shell.readUntil("-end\r\n")

	found := regexp.MustCompile(`shell-pid-(\d+)-end`).FindStringSubmatch(shell.output.String())
	require.Len(t, found, 2, "output: %q", shell.output.String())

	pid, err := strconv.Atoi(found[1])
	require.NoError(t, err)

	// Ended on request, from another stream: the shell is gone when the
	// answer comes, and the attached stream is told why.
	endKept(t, session, id)

	require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "the shell is gone")
	assert.Equal(t, tunnel.ClosedEnded, shell.readClosed())
	assert.Empty(t, listKept(t, session))

	// Ending one that is not there is fine.
	endKept(t, session, uuid.NewString())
}

// A program left in the background keeps the shell's terminal open. The
// shell is over all the same, and the agent must be able to let it go.
func TestAgent_Shells_EndThoughAProgramKeepsTheTerminal(t *testing.T) {
	t.Parallel()

	t.Run("the shell exits", func(t *testing.T) {
		t.Parallel()

		kaze := newFakeKaze(t)
		startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
		session := kaze.nextSession()

		shell := openKept(t, session, uuid.NewString())
		shell.leaveBehind()

		shell.send("exit 3\n")
		assert.Equal(t, int32(3), shell.readExit())
		assert.Empty(t, listKept(t, session), "an ended shell is forgotten")
	})

	t.Run("ended on request", func(t *testing.T) {
		t.Parallel()

		kaze := newFakeKaze(t)
		startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
		session := kaze.nextSession()
		id := uuid.NewString()

		shell := openKept(t, session, id)
		shell.leaveBehind()

		endKept(t, session, id)
		assert.Equal(t, tunnel.ClosedEnded, shell.readClosed())
		assert.Empty(t, listKept(t, session))
	})

	t.Run("the agent stops", func(t *testing.T) {
		t.Parallel()

		kaze := newFakeKaze(t)
		_, stop := startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
		session := kaze.nextSession()

		// One whose shell has exited already, and one that still runs.
		exited := openKept(t, session, uuid.NewString())
		exited.leaveBehind()
		exited.send("exit\n")
		exited.readExit()

		running := openKept(t, session, uuid.NewString())
		running.leaveBehind()

		// stop fails the test when the agent does not stop in time.
		require.NoError(t, stop())
	})
}

func TestAgent_Shells_EndWhenIdle(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
	session := kaze.nextSession()

	// Attached: a warning first, then the end.
	shell := openKeptWithin(t, session, uuid.NewString(), 2, 1)
	require.NoError(t, shell.conn.SetReadDeadline(time.Now().Add(waitFor)))

	var warning tunnel.Frame

	for warning.Kind != tunnel.FrameIdleWarning {
		var err error

		warning, err = tunnel.ReadFrame(shell.conn, nil)
		require.NoError(t, err)
	}

	assert.Equal(t, uint32(1), warning.Seconds)
	assert.Equal(t, tunnel.ClosedIdle, shell.readClosed())

	// Detached: the limit counts all the same.
	detached := openKeptWithin(t, session, uuid.NewString(), 2, 1)
	require.NoError(t, detached.conn.Close())

	require.Eventually(t, func() bool { return len(listKept(t, session)) == 0 }, waitFor, 50*time.Millisecond)
}

func TestAgent_Shells_EndSoonerWhenDetached(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
	session := kaze.nextSession()

	id := uuid.NewString()
	conn, err := session.Open(t.Context(), tunnel.StreamShell, tunnel.ShellHeader{
		Action: tunnel.ShellOpen, ID: id, Cols: 80, Rows: 24,
		IdleSeconds: 60, WarnSeconds: 10, DetachedIdleSeconds: 1,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	// Attached, the detached limit does not count.
	time.Sleep(1500 * time.Millisecond)

	shells := listKept(t, session)
	require.Len(t, shells, 1)
	assert.True(t, shells[0].IsAttached)

	// Detached, it does: the shell ends without anyone typing.
	require.NoError(t, conn.Close())
	require.Eventually(t, func() bool { return len(listKept(t, session)) == 0 }, waitFor, 50*time.Millisecond)
}

func TestAgent_Shells_SurviveTheConnection(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))

	id := uuid.NewString()
	first := kaze.nextSession()
	shell := openKept(t, first, id)
	shell.send("echo first-$((3+3))\n")
	shell.readUntil("first-6")

	// The connection to Kaze is lost, as when Kaze restarts. The agent
	// comes back and the shell is still there.
	require.NoError(t, first.Close())

	second := kaze.nextSession()
	again := attachKept(t, second, id, 80, 24)
	again.readUntil("first-6")
	again.send("echo second-$((4+4))\n")
	again.readUntil("second-8")
}

func TestAgent_Shells_EndWhenTheAgentStops(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	_, stop := startAgent(t, kaze, fakeDaemon(t, ""), asSelf(t))
	session := kaze.nextSession()

	shell := openKept(t, session, uuid.NewString())
	shell.send("echo shell-pid-$$-end; true\n")
	shell.readUntil("-end\r\n")

	found := regexp.MustCompile(`shell-pid-(\d+)-end`).FindStringSubmatch(shell.output.String())
	require.Len(t, found, 2, "output: %q", shell.output.String())

	pid, err := strconv.Atoi(found[1])
	require.NoError(t, err)

	// The connection goes with the agent, and so does every shell it kept:
	// none may run on with nobody able to reach it.
	require.NoError(t, stop())
	assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "the shell is gone")
}

func TestAgent_Shells_Refusals(t *testing.T) {
	t.Parallel()

	open := tunnel.ShellHeader{
		Action: tunnel.ShellOpen, ID: uuid.NewString(), Cols: 80, Rows: 24, IdleSeconds: 60, WarnSeconds: 10,
	}

	tests := []struct {
		name     string
		change   func(*Config)
		header   any
		expected string
	}{
		{
			name:     "host terminal turned off",
			change:   func(cfg *Config) { cfg.NoTerminal = true },
			header:   open,
			expected: "turned off",
		},
		{
			name:     "not a header",
			header:   []int{1},
			expected: "Upgrade the agent",
		},
		{
			name:     "no id",
			header:   tunnel.ShellHeader{Action: tunnel.ShellEnd},
			expected: "not valid: id",
		},
		{
			name: "unknown container",
			header: tunnel.ShellHeader{
				Action: tunnel.ShellOpen, ID: uuid.NewString(), Cols: 80, Rows: 24, IdleSeconds: 60, WarnSeconds: 10,
				Container: "nothing-here", Command: []string{"/bin/sh"},
			},
			expected: "could not be started in the container",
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
			startAgent(t, kaze, fakeDockerAPI(t, nil), changes...)

			_, err := kaze.nextSession().Open(t.Context(), tunnel.StreamShell, tt.header)

			refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
			require.True(t, isRefused, "got %v", err)
			assert.Contains(t, refused.Reason, tt.expected)
		})
	}
}
