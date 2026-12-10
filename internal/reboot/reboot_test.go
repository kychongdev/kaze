package reboot

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// fakeAgents is one agent that answers a reboot stream with answer.
type fakeAgents struct {
	protocol    int
	isConnected bool
	// answer plays the agent on its end of the stream.
	answer func(agent net.Conn)
}

func (f fakeAgents) Protocol(uuid.UUID) (int, bool) {
	return f.protocol, f.isConnected
}

func (f fakeAgents) OpenReboot(context.Context, uuid.UUID) (net.Conn, error) {
	kaze, agent := net.Pipe()

	go func() {
		defer func() { _ = agent.Close() }()

		f.answer(agent)
	}()

	return kaze, nil
}

func connected(answer func(agent net.Conn)) fakeAgents {
	return fakeAgents{protocol: tunnel.ProtocolReboots, isConnected: true, answer: answer}
}

func TestReboot(t *testing.T) {
	t.Parallel()

	answers := func(result tunnel.RebootResult) func(net.Conn) {
		return func(agent net.Conn) { _ = tunnel.WriteRebootResult(agent, result) }
	}

	tests := []struct {
		name   string
		agents fakeAgents
		check  func(t *testing.T, err error)
	}{
		{
			name:   "started",
			agents: connected(answers(tunnel.RebootResult{})),
			check:  func(t *testing.T, err error) { t.Helper(); require.NoError(t, err) },
		},
		{
			name: "went down before answering",
			agents: connected(func(agent net.Conn) {
				_, _ = io.WriteString(agent, "{")
			}),
			check: func(t *testing.T, err error) { t.Helper(); require.NoError(t, err) },
		},
		{
			name:   "did not start",
			agents: connected(answers(tunnel.RebootResult{Error: "systemctl reboot failed: no systemd"})),
			check: func(t *testing.T, err error) {
				t.Helper()

				failed, isFailed := errors.AsType[*FailedError](err)
				require.True(t, isFailed, "got %v", err)
				assert.Equal(t, "systemctl reboot failed: no systemd", failed.Reason)
			},
		},
		{
			name:   "not connected",
			agents: fakeAgents{},
			check:  func(t *testing.T, err error) { t.Helper(); require.ErrorIs(t, err, ErrOffline) },
		},
		{
			name:   "too old",
			agents: fakeAgents{protocol: tunnel.ProtocolKeepsShells, isConnected: true},
			check:  func(t *testing.T, err error) { t.Helper(); require.ErrorIs(t, err, ErrTooOld) },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			service := New(tt.agents, slog.New(slog.DiscardHandler))
			tt.check(t, service.Reboot(t.Context(), uuid.New()))
		})
	}
}

func TestReboot_LeftByTheCaller(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	// The agent never answers; the caller gives up.
	service := New(connected(func(agent net.Conn) {
		cancel()

		_, _ = io.Copy(io.Discard, agent)
	}), slog.New(slog.DiscardHandler))

	require.Error(t, service.Reboot(ctx, uuid.New()))
}

func TestCanReboot(t *testing.T) {
	t.Parallel()

	id := uuid.New()

	assert.True(t, New(connected(nil), nil).CanReboot(id))
	assert.False(t, New(fakeAgents{protocol: tunnel.ProtocolKeepsShells, isConnected: true}, nil).CanReboot(id))
	assert.False(t, New(fakeAgents{protocol: tunnel.ProtocolReboots}, nil).CanReboot(id))
}
