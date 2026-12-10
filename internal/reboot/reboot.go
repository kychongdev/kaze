// Package reboot reboots servers through their agents.
//
// Kaze never reboots a server by itself: a person asks for it on the
// server's page. The agent runs systemctl reboot and goes down with the
// server; it connects again once the server is up.
package reboot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// resultTimeout is how long the agent may take to start the reboot. It
// waits 30 seconds for systemctl itself.
const resultTimeout = time.Minute

var (
	// ErrOffline is returned when the server's agent is not connected.
	ErrOffline = errors.New("reboot: the agent is not connected")
	// ErrTooOld is returned when the agent is from before Kaze could
	// reboot servers.
	ErrTooOld = errors.New("reboot: the agent cannot reboot its server")
)

// FailedError is returned when the agent tried and the reboot did not
// start. Reason is the agent's own words; they hold no secrets.
type FailedError struct {
	Reason string
}

func (e *FailedError) Error() string {
	return "reboot: the server did not reboot: " + e.Reason
}

// Agents opens reboot streams and knows which agents serve them. The hub
// is one.
type Agents interface {
	OpenReboot(ctx context.Context, serverID uuid.UUID) (net.Conn, error)
	Protocol(serverID uuid.UUID) (version int, isConnected bool)
}

// Service reboots servers. It is safe for use by several goroutines.
type Service struct {
	agents Agents
	logger *slog.Logger
}

// New returns a Service that reaches servers through agents.
func New(agents Agents, logger *slog.Logger) *Service {
	return &Service{agents: agents, logger: logger}
}

// CanReboot reports whether the server's agent is connected and can
// reboot its server.
func (s *Service) CanReboot(serverID uuid.UUID) bool {
	version, isConnected := s.agents.Protocol(serverID)

	return isConnected && version >= tunnel.ProtocolReboots
}

// Reboot asks the server's agent to reboot it, and returns once the reboot
// is under way. The agent goes offline with the server.
func (s *Service) Reboot(ctx context.Context, serverID uuid.UUID) error {
	version, isConnected := s.agents.Protocol(serverID)

	switch {
	case !isConnected:
		return ErrOffline
	case version < tunnel.ProtocolReboots:
		return ErrTooOld
	}

	stream, err := s.agents.OpenReboot(ctx, serverID)
	if err != nil {
		return err
	}

	defer func() { _ = stream.Close() }()

	if err := stream.SetReadDeadline(time.Now().Add(resultTimeout)); err != nil {
		return fmt.Errorf("reboot: setting deadline: %w", err)
	}

	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()

	result, err := tunnel.ReadRebootResult(stream)

	switch {
	case err != nil && (ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded)):
		return fmt.Errorf("reboot: waiting for the agent: %w", err)
	case err != nil:
		// The agent accepted, and the stream ended before it answered: the
		// server went down first, which is what a reboot does.
		s.logger.InfoContext(ctx, "server rebooting; its agent left before answering",
			slog.String("server_id", serverID.String()), slog.Any("error", err))

		return nil
	case result.Error != "":
		return &FailedError{Reason: result.Error}
	}

	s.logger.InfoContext(ctx, "server rebooting", slog.String("server_id", serverID.String()))

	return nil
}
