package terminal

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const waitFor = 10 * time.Second

// pipeOpener hands out one end of a pipe as the terminal stream and keeps
// the other, which plays the agent.
type pipeOpener struct {
	agent net.Conn
	size  tunnel.TerminalHeader
	err   error
	// protocol is what the agent speaks; zero for the oldest.
	protocol int
}

func (o *pipeOpener) OpenTerminal(_ context.Context, _ uuid.UUID, size tunnel.TerminalHeader) (net.Conn, error) {
	if o.err != nil {
		return nil, o.err
	}

	kaze, agent := net.Pipe()
	o.agent = agent
	o.size = size

	return kaze, nil
}

func (o *pipeOpener) OpenShell(context.Context, uuid.UUID, tunnel.ShellHeader) (net.Conn, error) {
	return nil, errors.New("not served")
}

func (o *pipeOpener) Protocol(uuid.UUID) (int, bool) {
	return cmp.Or(o.protocol, tunnel.MinProtocolVersion), true
}

// open returns a session and the agent's end of its stream. No database is
// needed to open a session, only to record one.
func open(t *testing.T) (*Session, net.Conn) {
	t.Helper()

	opener := &pipeOpener{}
	service := &Service{opener: opener, now: time.Now}

	session, err := service.Open(t.Context(), uuid.New(), 120, 40)
	require.NoError(t, err)
	require.Equal(t, tunnel.TerminalHeader{Cols: 120, Rows: 40}, opener.size)

	t.Cleanup(func() {
		_ = session.Close()
		_ = opener.agent.Close()
	})

	require.NoError(t, opener.agent.SetDeadline(time.Now().Add(waitFor)))

	return session, opener.agent
}

func TestSession_ReadsOutputThenTheExitCode(t *testing.T) {
	t.Parallel()

	session, agent := open(t)

	go func() {
		_ = tunnel.WriteData(agent, []byte("hello "))
		_ = tunnel.WriteData(agent, []byte("world"))
		_ = tunnel.WriteExit(agent, 7)
	}()

	_, err := session.ExitCode(t.Context())
	require.ErrorIs(t, err, ErrStillRunning)

	output, err := io.ReadAll(session)
	require.NoError(t, err)
	assert.Equal(t, "hello world", string(output))

	code, err := session.ExitCode(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 7, code)
}

func TestSession_ReadIntoASmallBuffer(t *testing.T) {
	t.Parallel()

	session, agent := open(t)

	go func() {
		_ = tunnel.WriteData(agent, []byte("abcdef"))
		_ = tunnel.WriteExit(agent, 0)
	}()

	small := make([]byte, 4)

	count, err := session.Read(small)
	require.NoError(t, err)
	assert.Equal(t, "abcd", string(small[:count]))

	count, err = session.Read(small)
	require.NoError(t, err)
	assert.Equal(t, "ef", string(small[:count]))

	_, err = session.Read(small)
	require.ErrorIs(t, err, io.EOF)
}

func TestSession_TellsWhereTheKeptOutputEnds(t *testing.T) {
	t.Parallel()

	session, agent := open(t)

	// What had been read when the agent said the kept output was through.
	var (
		read       []string
		replayedAt = -1
	)

	session.OnReplayed(func() { replayedAt = len(read) })

	go func() {
		_ = tunnel.WriteData(agent, []byte("kept"))
		_ = tunnel.WriteReplayed(agent)
		_ = tunnel.WriteData(agent, []byte("new"))
		_ = tunnel.WriteExit(agent, 0)
	}()

	buffer := make([]byte, 64)

	for {
		count, err := session.Read(buffer)
		if count > 0 {
			read = append(read, string(buffer[:count]))
		}

		if err != nil {
			require.ErrorIs(t, err, io.EOF)

			break
		}
	}

	assert.Equal(t, []string{"kept", "new"}, read)
	assert.Equal(t, 1, replayedAt, "after the kept output, before the new")
}

func TestSession_StreamLostBeforeTheShellEnded(t *testing.T) {
	t.Parallel()

	session, agent := open(t)

	go func() {
		_ = tunnel.WriteData(agent, []byte("half"))
		_ = agent.Close()
	}()

	_, err := io.ReadAll(session)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "a lost stream is not a clean end")

	_, err = session.ExitCode(t.Context())
	require.ErrorIs(t, err, ErrStillRunning)
}

func TestSession_WriteAndResizeSendFrames(t *testing.T) {
	t.Parallel()

	session, agent := open(t)

	go func() {
		_, _ = session.Write([]byte("ls\n"))
		_ = session.Resize(context.Background(), 132, 43)
	}()

	frame, err := tunnel.ReadFrame(agent, nil)
	require.NoError(t, err)
	assert.Equal(t, tunnel.FrameData, frame.Kind)
	assert.Equal(t, "ls\n", string(frame.Data))

	frame, err = tunnel.ReadFrame(agent, nil)
	require.NoError(t, err)
	assert.Equal(t, tunnel.Frame{Kind: tunnel.FrameResize, Cols: 132, Rows: 43}, frame)

	require.ErrorIs(t, session.Resize(t.Context(), 0, 43), ErrInvalidSize)
	require.ErrorIs(t, session.Resize(t.Context(), 80, tunnel.MaxTerminalSide+1), ErrInvalidSize)
}

func TestService_Open(t *testing.T) {
	t.Parallel()

	errRefused := errors.New("the agent said no")
	service := &Service{opener: &pipeOpener{err: errRefused}, now: time.Now}

	// The opener's own error reaches the caller, who answers by its kind.
	_, err := service.Open(t.Context(), uuid.New(), 80, 24)
	require.ErrorIs(t, err, errRefused)

	for _, size := range [][2]uint{{0, 24}, {80, 0}, {tunnel.MaxTerminalSide + 1, 24}} {
		_, err := service.Open(t.Context(), uuid.New(), size[0], size[1])
		require.ErrorIs(t, err, ErrInvalidSize, "%v", size)
	}
}

// A kept shell has one idle limit, whether someone is connected or not:
// the agent gets the one that was asked for, and warns a while before.
func TestService_OpenHeader_IdleLimit(t *testing.T) {
	t.Parallel()

	service := &Service{opener: &pipeOpener{protocol: tunnel.ProtocolKeepsShells}, now: time.Now}

	tests := []struct {
		name     string
		idle     time.Duration
		wantIdle uint32
		wantWarn uint32
	}{
		{name: "none asked for", idle: 0, wantIdle: 1800, wantWarn: 60},
		{name: "shorter than the default", idle: 5 * time.Minute, wantIdle: 300, wantWarn: 60},
		{name: "a minute", idle: time.Minute, wantIdle: 60, wantWarn: 30},
		{name: "a day", idle: 24 * time.Hour, wantIdle: 86400, wantWarn: 60},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			header, err := service.openHeader(OpenParams{
				Record: Record{ServerID: uuid.New(), Kind: KindHost},
				Cols:   80,
				Rows:   24,
				Idle:   test.idle,
			})
			require.NoError(t, err)

			assert.Equal(t, tunnel.ShellOpen, header.Action)
			assert.Equal(t, test.wantIdle, header.IdleSeconds)
			assert.Equal(t, test.wantWarn, header.WarnSeconds)
		})
	}
}
