package agent

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// rebootTimeout bounds asking systemd for the reboot. systemctl returns
// once the reboot is under way; the server goes down after.
const rebootTimeout = 30 * time.Second

// maxRebootOutput caps what of systemctl's output goes back to Kaze.
const maxRebootOutput = 512

// systemctl is systemd's command line tool.
const systemctl = "systemctl"

var defaultRebootCommand = []string{systemctl, "reboot"}

// WithRebootCommand sets the command that reboots the server. Tests use
// it so that a test does not reboot the machine it runs on.
func WithRebootCommand(command ...string) Option {
	return func(a *Agent) {
		a.rebootCommand = command
	}
}

// serveReboot reboots the server and says whether that started. The answer
// may not reach Kaze: the server going down can take the stream with it,
// which Kaze takes as a reboot under way.
func (a *Agent) serveReboot(ctx context.Context, stream *tunnel.Incoming) {
	if reason := a.gate.beginReboot(); reason != "" {
		a.refuse(ctx, stream, reason)

		return
	}

	kaze, err := stream.Accept()
	if err != nil {
		a.gate.endUpgrade()
		a.logger.DebugContext(ctx, "accepting reboot stream", slog.Any("error", err))

		return
	}

	defer func() { _ = kaze.Close() }()

	a.logger.InfoContext(ctx, "rebooting the server, as Kaze asked")

	var result tunnel.RebootResult

	if err := a.reboot(ctx); err != nil {
		// Nothing is going down: Compose commands may run again.
		a.gate.endUpgrade()
		a.logger.WarnContext(ctx, "the reboot did not start", slog.Any("error", err))
		result.Error = err.Error()
	}

	if err := tunnel.WriteRebootResult(kaze, result); err != nil {
		a.logger.DebugContext(ctx, "kaze left before the reboot started", slog.Any("error", err))
	}
}

// reboot runs the reboot command. Its error is shown in the dashboard, so
// it says what went wrong in words.
func (a *Agent) reboot(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, rebootTimeout)
	defer cancel()

	// #nosec G204 -- a fixed command, or the one a test sets
	command := exec.CommandContext(ctx, a.rebootCommand[0], a.rebootCommand[1:]...)

	output, err := command.CombinedOutput()
	if err == nil {
		return nil
	}

	said := strings.TrimSpace(string(bytes.ToValidUTF8(output, nil)))
	if len(said) > maxRebootOutput {
		said = said[:maxRebootOutput]
	}

	if said == "" {
		said = err.Error()
	}

	return fmt.Errorf("%s failed: %s", strings.Join(a.rebootCommand, " "), said)
}
