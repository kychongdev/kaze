package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// DefaultUnitPath is where the agent's systemd unit is written.
	DefaultUnitPath = "/etc/systemd/system/kaze-agent.service"

	unitFileMode = 0o644

	// safePathCharacters is what a path in the unit file may be made of.
	// Anything else would need quoting rules that are easy to get wrong.
	safePathCharacters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+@"
)

// InstallParams describes how to install the agent as a systemd service.
type InstallParams struct {
	// BinaryPath is the absolute path of the kaze binary the service runs.
	BinaryPath string
	// ConfigPath is the agent's config file.
	ConfigPath string
	// UnitPath is where the unit file is written.
	UnitPath string
	// ShouldStart also enables and starts the service.
	ShouldStart bool
	// Run runs a command and returns its combined output. Install uses it
	// for systemctl; nil means running the real command.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Install writes the systemd unit of the agent and, when asked, enables and
// starts it. The server must be enrolled first: a service without a config
// file would only fail in a loop.
//
// It returns ErrNotEnrolled when the config file does not exist and
// ErrInvalidConfig when a path cannot be used.
func Install(ctx context.Context, params InstallParams) error {
	for _, path := range []string{params.BinaryPath, params.ConfigPath, params.UnitPath} {
		if err := checkUnitPath(path); err != nil {
			return err
		}
	}

	if _, err := LoadConfig(params.ConfigPath); err != nil {
		return err
	}

	unit := renderUnit(params.BinaryPath, params.ConfigPath)

	// The unit holds no secret, and systemd wants it readable.
	if err := os.WriteFile(params.UnitPath, []byte(unit), unitFileMode); err != nil { // #nosec G306 -- see above
		return fmt.Errorf("writing systemd unit: %w", err)
	}

	if !params.ShouldStart {
		return nil
	}

	run := params.Run
	if run == nil {
		run = runCommand
	}

	service := filepath.Base(params.UnitPath)

	steps := [][]string{
		{"systemctl", "daemon-reload"},
		{"systemctl", "enable", service},
		// restart, not start: an agent that is already running must pick
		// up a new config file.
		{"systemctl", "restart", service},
	}

	for _, step := range steps {
		if output, err := run(ctx, step[0], step[1:]...); err != nil {
			return fmt.Errorf("running %s: %w: %s", strings.Join(step, " "), err, strings.TrimSpace(string(output)))
		}
	}

	return nil
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	// security: name and args are fixed lists built in Install, never text
	// from outside.
	return exec.CommandContext(ctx, name, args...).CombinedOutput() // #nosec G204 -- see above
}

// ExecutablePath returns the absolute path of the running binary, with
// symbolic links resolved, to be written into the unit file.
func ExecutablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("finding this binary: %w", err)
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolving the path of this binary: %w", err)
	}

	return resolved, nil
}

// checkUnitPath accepts only absolute paths made of plain characters, so
// that a path can be written into the unit file as it is.
func checkUnitPath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%w: %q must be an absolute path", ErrInvalidConfig, path)
	}

	if strings.Trim(path, safePathCharacters) != "" {
		return fmt.Errorf("%w: %q has characters that cannot go into a systemd unit", ErrInvalidConfig, path)
	}

	return nil
}

// renderUnit returns the systemd unit of the agent.
//
// The agent runs as root: it needs the Docker socket, and later it starts
// shells for the host terminal.
func renderUnit(binaryPath, configPath string) string {
	return `[Unit]
Description=Kaze agent
Documentation=https://github.com/kychongdev/kaze
After=network-online.target docker.service
Wants=network-online.target

[Service]
Type=simple
ExecStart=` + binaryPath + ` agent run --config ` + configPath + `
Restart=always
RestartSec=5
User=root

[Install]
WantedBy=multi-user.target
`
}
