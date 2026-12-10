package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// binaryPath is where Kaze hands out agent binaries.
	binaryPath = "/api/v1/agent/binary"
	// upgradeTimeout bounds downloading, checking and placing a new binary.
	// Kaze waits a little longer for the answer.
	upgradeTimeout = 9 * time.Minute
	// probeTimeout bounds running the new binary once to see that it works.
	probeTimeout = 30 * time.Second
	// executableMode is the mode of the binary the agent writes.
	executableMode = 0o755
)

// ErrRestart is returned by Run when the agent replaced its binary and
// wants to be started again. Restart does that.
var ErrRestart = errors.New("agent: restart to run the new version")

// WithExecutable sets the file the agent replaces when it upgrades. Tests
// use it; by default it is the running executable.
func WithExecutable(path string) Option {
	return func(a *Agent) {
		a.executable = path
	}
}

// upgradeGate keeps upgrades and Compose commands apart: a restart in the
// middle of a deploy would interrupt it.
type upgradeGate struct {
	mu          sync.Mutex
	commands    int
	isUpgrading bool
}

// beginCommand counts a command in, unless an upgrade is under way.
func (g *upgradeGate) beginCommand() bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.isUpgrading {
		return false
	}

	g.commands++

	return true
}

func (g *upgradeGate) endCommand() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.commands--
}

// beginUpgrade returns why an upgrade cannot start now, or "".
func (g *upgradeGate) beginUpgrade() string {
	return g.begin("The agent is upgrading already.")
}

// beginReboot returns why a reboot cannot start now, or "". A reboot
// keeps Compose commands out as an upgrade does: one would be cut off
// half way.
func (g *upgradeGate) beginReboot() string {
	return g.begin("The agent is upgrading or rebooting its server. Try again when it is done.")
}

func (g *upgradeGate) begin(busy string) string {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch {
	case g.isUpgrading:
		return busy
	case g.commands > 0:
		return "A Compose command is running on this server. Try again when it is done."
	default:
		g.isUpgrading = true

		return ""
	}
}

func (g *upgradeGate) endUpgrade() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.isUpgrading = false
}

// serveUpgrade replaces the agent's binary with the one Kaze offers, says
// how that went, and restarts the agent when it worked.
func (a *Agent) serveUpgrade(ctx context.Context, stream *tunnel.Incoming) {
	var header tunnel.UpgradeHeader
	if err := json.Unmarshal(stream.Header, &header); err != nil || header.Validate() != nil {
		a.refuse(ctx, stream, "The upgrade request is not one this agent understands.")

		return
	}

	platform := runtime.GOOS + "/" + runtime.GOARCH

	binary, hasBinary := header.Binaries[platform]

	switch {
	case !hasBinary:
		a.refuse(ctx, stream, "Kaze has no agent binary for "+platform+", the platform of this server.")

		return
	case header.Version == a.version:
		a.refuse(ctx, stream, "This agent runs version "+a.version+" already.")

		return
	case a.executable == "":
		a.refuse(ctx, stream, "The agent cannot tell where its own binary is, so it cannot replace it. Upgrade it by hand.")

		return
	}

	if reason := a.gate.beginUpgrade(); reason != "" {
		a.refuse(ctx, stream, reason)

		return
	}

	kaze, err := stream.Accept()
	if err != nil {
		a.gate.endUpgrade()
		a.logger.DebugContext(ctx, "accepting upgrade stream", slog.Any("error", err))

		return
	}

	defer func() { _ = kaze.Close() }()

	a.logger.InfoContext(ctx, "upgrading the agent",
		slog.String("from", a.version), slog.String("to", header.Version))

	var result tunnel.UpgradeResult

	err = a.replaceBinary(ctx, header.Version, platform, binary)
	if err != nil {
		a.gate.endUpgrade()
		a.logger.WarnContext(ctx, "the upgrade failed", slog.Any("error", err))
		result.Error = err.Error()
	}

	if writeErr := tunnel.WriteUpgradeResult(kaze, result); writeErr != nil {
		a.logger.DebugContext(ctx, "kaze left before the upgrade ended", slog.Any("error", writeErr))
	}

	if err == nil {
		a.logger.InfoContext(ctx, "the new agent is in place; restarting", slog.String("version", header.Version))
		a.requestRestart()
	}
}

// replaceBinary downloads the new binary next to the running one, checks
// it, and moves it over the running one. Its errors are shown in the
// dashboard, so they say what went wrong in words.
func (a *Agent) replaceBinary(ctx context.Context, version, platform string, want tunnel.UpgradeBinary) error {
	ctx, cancel := context.WithTimeout(ctx, upgradeTimeout)
	defer cancel()

	// The same folder, so that the last step is a rename, which either
	// happens whole or not at all.
	next, err := os.CreateTemp(filepath.Dir(a.executable), ".kaze-upgrade-*")
	if err != nil {
		return fmt.Errorf("the new binary cannot be written next to %s: %w", a.executable, err)
	}

	isPlaced := false

	defer func() {
		_ = next.Close()

		if !isPlaced {
			_ = os.Remove(next.Name())
		}
	}()

	if err := a.download(ctx, platform, want, next); err != nil {
		return err
	}

	if err := next.Chmod(executableMode); err != nil {
		return fmt.Errorf("the new binary cannot be made executable: %w", err)
	}

	if err := next.Close(); err != nil {
		return fmt.Errorf("the new binary cannot be written: %w", err)
	}

	if err := probe(ctx, next.Name(), version); err != nil {
		return err
	}

	if err := os.Rename(next.Name(), a.executable); err != nil {
		return fmt.Errorf("the new binary cannot replace %s: %w", a.executable, err)
	}

	isPlaced = true

	return nil
}

// download fetches the binary of platform from Kaze into file and checks
// its size and checksum.
func (a *Agent) download(ctx context.Context, platform string, want tunnel.UpgradeBinary, file io.Writer) error {
	goos, goarch, _ := bytes.Cut([]byte(platform), []byte("/"))
	query := url.Values{"os": {string(goos)}, "arch": {string(goarch)}}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.serverURL+binaryPath+"?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("the download cannot start: %w", err)
	}

	request.Header.Set("Authorization", "Bearer "+a.cfg.Credential)

	response, err := a.httpClient.Do(request)
	if err != nil {
		if urlError, isURLError := errors.AsType[*url.Error](err); isURLError {
			err = urlError.Err
		}

		return fmt.Errorf("the new binary could not be downloaded: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the new binary could not be downloaded: Kaze answered %s", response.Status)
	}

	hash := sha256.New()

	written, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, want.Size+1))
	if err != nil {
		return fmt.Errorf("the new binary could not be downloaded: %w", err)
	}

	if written != want.Size {
		return fmt.Errorf("the download is %d bytes, not the %d Kaze announced", written, want.Size)
	}

	if hex.EncodeToString(hash.Sum(nil)) != want.SHA256 {
		return errors.New("the download does not match the checksum Kaze sent; nothing was changed")
	}

	return nil
}

// probe runs the new binary once and checks that it is the version Kaze
// named, so a binary that does not run here never replaces one that does.
func probe(ctx context.Context, path, version string) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	output, err := exec.CommandContext(ctx, path, "version").Output() // #nosec G204 -- the binary just downloaded and checked
	if err != nil {
		return fmt.Errorf("the new binary does not run on this server: %w", err)
	}

	if !bytes.Contains(output, []byte(" "+version+"\n")) {
		return fmt.Errorf("the new binary is not version %s", version)
	}

	return nil
}

// Restart replaces this process with the agent's binary, started with the
// same arguments. Call it when Run returned ErrRestart. The process keeps
// its ID, so systemd sees nothing but a new version. It returns only when
// the new binary could not be started.
func (a *Agent) Restart() error {
	err := syscall.Exec(a.executable, os.Args, os.Environ()) // #nosec G204 G702 -- the agent's own binary, with its own arguments
	if err != nil {
		return fmt.Errorf("agent: starting the new version: %w", err)
	}

	return nil
}
