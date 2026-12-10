package sshinstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Layout is where the agent lives on a server. Tests point it at a
// temporary folder.
type Layout struct {
	// BinaryPath is the kaze binary the service runs.
	BinaryPath string
	// ConfigPath is the agent's config file, which holds its credential.
	ConfigPath string
	// Service is the systemd unit of the agent.
	Service string
}

// DefaultLayout is where `kaze agent enroll` and `kaze agent install` put
// the agent by default.
var DefaultLayout = Layout{
	BinaryPath: "/usr/local/bin/kaze",
	ConfigPath: "/etc/kaze/agent.json",
	Service:    "kaze-agent",
}

// Machine is what Kaze found on a server before changing anything.
type Machine struct {
	// OS and Arch name the platform as Go does: linux, amd64.
	OS       string
	Arch     string
	Hostname string
	IsRoot   bool
	// HasDocker and HasCompose say whether `docker` and `docker compose`
	// work as root.
	HasDocker  bool
	HasCompose bool
	HasSystemd bool
	// HasAgent is true when the server already has an agent config file.
	HasAgent bool
	// HasBinary is true when a kaze binary is already in place.
	HasBinary bool
}

// archNames maps what `uname -m` says to Go's names.
var archNames = map[string]string{
	"x86_64":  "amd64",
	"amd64":   "amd64",
	"aarch64": "arm64",
	"arm64":   "arm64",
}

// Inspect finds out what the server is and whether Kaze can become root on
// it. It changes nothing.
func (c *Conn) Inspect(ctx context.Context, layout Layout) (Machine, error) {
	output, err := c.run(ctx, "uname -s; uname -m; uname -n; id -u", nil)
	if err != nil {
		return Machine{}, failed("Reading what the server is", err)
	}

	lines := strings.Fields(output)
	if len(lines) != 4 {
		return Machine{}, newError(KindMachine, "The server did not answer uname and id as a Linux server does.")
	}

	machine := Machine{
		OS:       strings.ToLower(lines[0]),
		Arch:     archNames[lines[1]],
		Hostname: lines[2],
		IsRoot:   lines[3] == "0",
	}

	if machine.OS != "linux" {
		return machine, newError(KindMachine, fmt.Sprintf("The server runs %s. The agent runs on Linux only.", lines[0]))
	}

	if machine.Arch == "" {
		return machine, newError(KindMachine, fmt.Sprintf(
			"The server's processor is %s. Kaze has agents for x86_64 and aarch64 only.", lines[1]))
	}

	c.isRoot = machine.IsRoot

	if !machine.IsRoot {
		if _, err := c.runAsRoot(ctx, "true", nil); err != nil {
			if errors.Is(err, context.Canceled) {
				return machine, err
			}

			return machine, newError(KindMachine,
				"The user cannot become root with sudo. Log in as root, give the sudo password, or let the user use sudo.")
		}
	}

	// Run as root: a user that may not use Docker can still install an
	// agent that runs as root.
	probe := `docker compose version >/dev/null 2>&1 && echo compose
command -v docker >/dev/null 2>&1 && echo docker
command -v systemctl >/dev/null 2>&1 && echo systemd
test -e "$1" && echo agent
test -e "$2" && echo binary
true`

	output, err = c.runAsRoot(ctx, probe, nil, layout.ConfigPath, layout.BinaryPath)
	if err != nil {
		return machine, failed("Checking the server", err)
	}

	found := strings.Fields(output)
	machine.HasDocker = slices.Contains(found, "docker")
	machine.HasCompose = slices.Contains(found, "compose")
	machine.HasSystemd = slices.Contains(found, "systemd")
	machine.HasAgent = slices.Contains(found, "agent")
	machine.HasBinary = slices.Contains(found, "binary")

	return machine, nil
}

// readiness says why an agent cannot run on the machine, or "" when it can.
func (m Machine) readiness() string {
	switch {
	case !m.HasDocker:
		return "Docker is not installed on the server. Install it first, as https://docs.docker.com/engine/install/ says for the server's distribution."
	case !m.HasCompose:
		return "The Docker Compose plugin is not installed on the server. Install the docker-compose-plugin package first."
	case !m.HasSystemd:
		return "The server has no systemd, which runs the agent as a service. Kaze cannot install it there."
	default:
		return ""
	}
}

// PutBinary copies a kaze binary to the server and puts it in place once
// its SHA-256 is the expected one. It goes to a private temporary file as
// the login user first, so the copy needs no sudo password on stdin, and
// is moved into place by root.
func (c *Conn) PutBinary(ctx context.Context, layout Layout, binary io.Reader, sha256 string) error {
	temporary, err := c.putTemporary(ctx, binary, "Copying the agent to the server")
	if err != nil {
		return err
	}

	// The binary is checked where it will run, before it replaces
	// anything.
	place := `set -e
install -m 0755 "$1" "$2.new"
rm -f "$1"
sha256sum "$2.new"`

	output, err := c.runAsRoot(ctx, place, nil, temporary, layout.BinaryPath)
	if err != nil {
		_, _ = c.run(context.WithoutCancel(ctx), "rm -f "+quote(temporary), nil)

		return failed("Putting the agent in place", err)
	}

	fields := strings.Fields(output)
	if len(fields) == 0 || !strings.EqualFold(fields[0], sha256) {
		_, _ = c.runAsRoot(context.WithoutCancel(ctx), `rm -f "$1.new"`, nil, layout.BinaryPath)

		return newError(KindFailed, "The agent arrived damaged: its SHA-256 on the server is not the one Kaze sent. Nothing was replaced.")
	}

	if _, err := c.runAsRoot(ctx, `mv -f "$1.new" "$1"`, nil, layout.BinaryPath); err != nil {
		return failed("Putting the agent in place", err)
	}

	return nil
}

// putTemporary copies content to a new private temporary file of the login
// user and returns its path. step names the copy in an error.
func (c *Conn) putTemporary(ctx context.Context, content io.Reader, step string) (string, error) {
	output, err := c.run(ctx, `umask 077 && mktemp "${TMPDIR:-/tmp}/kaze.XXXXXXXX"`, nil)
	if err != nil {
		return "", failed("Making a temporary file on the server", err)
	}

	temporary := strings.TrimSpace(output)
	if temporary == "" || strings.ContainsAny(temporary, "\n'") {
		return "", newError(KindFailed, "The server did not make a temporary file.")
	}

	if _, err := c.run(ctx, "cat > "+quote(temporary), content); err != nil {
		_, _ = c.run(context.WithoutCancel(ctx), "rm -f "+quote(temporary), nil)

		return "", failed(step, err)
	}

	return temporary, nil
}

// RunScript runs a setup script as root and copies what it prints to out
// as it prints it. The script goes to a temporary file first, so it runs
// with no stdin: a command in it that asks a question gets no answer
// instead of reading the rest of the script. It answers whether the
// server asks for a reboot afterwards, as Debian and Ubuntu do after a
// kernel upgrade.
func (c *Conn) RunScript(ctx context.Context, script string, out io.Writer) (needsReboot bool, err error) {
	temporary, err := c.putTemporary(ctx, strings.NewReader(script), "Copying the setup script to the server")
	if err != nil {
		return false, err
	}

	run := `sh "$1" </dev/null
status=$?
rm -f "$1"
exit $status`

	command, stdin := c.rootCommand(run, nil, []string{temporary})

	if _, err := c.runTo(ctx, command, stdin, out); err != nil {
		_, _ = c.run(context.WithoutCancel(ctx), "rm -f "+quote(temporary), nil)

		if ctx.Err() != nil {
			return false, ctx.Err()
		}

		if exit, isExit := errors.AsType[*ssh.ExitError](err); isExit {
			return false, newError(KindFailed, fmt.Sprintf(
				"The setup script failed with exit status %d. Its output above says why.", exit.ExitStatus()))
		}

		return false, failed("Running the setup script", err)
	}

	output, err := c.runAsRoot(ctx, `test -e /var/run/reboot-required && echo reboot; true`, nil)
	if err != nil {
		return false, failed("Checking whether the server needs a reboot", err)
	}

	return strings.TrimSpace(output) == "reboot", nil
}

// Enroll runs `kaze agent enroll` on the server. The token goes over stdin
// and into the environment of that one command, so it is never on a
// command line where the process list would show it.
func (c *Conn) Enroll(ctx context.Context, layout Layout, kazeURL, token string) error {
	script := `IFS= read -r KAZE_ENROLL_TOKEN
export KAZE_ENROLL_TOKEN
exec "$1" agent enroll --server "$2" --config "$3"`

	_, err := c.runAsRoot(ctx, script, strings.NewReader(token+"\n"), layout.BinaryPath, kazeURL, layout.ConfigPath)
	if err != nil {
		return failed("Enrolling the agent", scrub(err, token))
	}

	return nil
}

// InstallService runs `kaze agent install`, which writes the systemd unit,
// enables it and starts the agent.
func (c *Conn) InstallService(ctx context.Context, layout Layout) error {
	_, err := c.runAsRoot(ctx, `exec "$1" agent install --config "$2"`, nil, layout.BinaryPath, layout.ConfigPath)
	if err != nil {
		return failed("Starting the agent", err)
	}

	return nil
}

// RestartService restarts the agent, so it runs the binary now in place.
func (c *Conn) RestartService(ctx context.Context, layout Layout) error {
	_, err := c.runAsRoot(ctx, `systemctl restart "$1"`, nil, layout.Service)
	if err != nil {
		return failed("Restarting the agent", err)
	}

	return nil
}

// failed turns the error of a step into one the user can read: the step,
// and what the server printed.
func failed(step string, err error) error {
	if _, isOwn := errors.AsType[*Error](err); isOwn {
		return err
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	if command, ok := errors.AsType[*commandError](err); ok && command.output != "" {
		return newError(KindFailed, step+" failed: "+command.output)
	}

	return newError(KindFailed, step+" failed.")
}

// scrub takes a secret out of a command's output, in case the command
// printed it.
func scrub(err error, secret string) error {
	command, ok := errors.AsType[*commandError](err)
	if !ok || secret == "" {
		return err
	}

	return &commandError{output: strings.ReplaceAll(command.output, secret, "…"), err: command.err}
}
