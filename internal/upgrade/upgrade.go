// Package upgrade hands agents the binary of this Kaze's version and asks
// them to replace themselves with it.
//
// The binaries are files named kaze-<os>-<arch> in one folder, which the
// container image fills with a build for each Linux platform. Kaze's own
// executable counts for its own platform, so a Kaze without that folder can
// still upgrade agents that run where it runs.
package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// resultTimeout is how long an agent may take to download, check and put
// the new binary in place.
const resultTimeout = 10 * time.Minute

// namePrefix starts the file name of every binary in the folder.
const namePrefix = "kaze-"

var (
	// ErrNoBinary is returned when Kaze has no binary for a platform, or
	// none at all.
	ErrNoBinary = errors.New("upgrade: no agent binary")
	// ErrCurrent is returned when the agent already runs this version.
	ErrCurrent = errors.New("upgrade: the agent runs this version already")
	// ErrBusy is returned when an upgrade of the same server is running.
	ErrBusy = errors.New("upgrade: an upgrade of this server is running")
	// ErrTooOld is returned when the agent is from before upgrades through
	// Kaze existed: it has to be upgraded by hand once.
	ErrTooOld = errors.New("upgrade: the agent cannot be upgraded from kaze")
)

// FailedError is returned when the agent tried and did not succeed. Reason
// is the agent's own words; they hold no secrets.
type FailedError struct {
	Reason string
}

func (e *FailedError) Error() string {
	return "upgrade: the agent could not upgrade: " + e.Reason
}

// Opener opens an upgrade stream to the agent of a server. The hub is one.
type Opener interface {
	OpenUpgrade(ctx context.Context, serverID uuid.UUID, header tunnel.UpgradeHeader) (net.Conn, error)
}

// Binary is the agent binary of one platform.
type Binary struct {
	OS     string
	Arch   string
	Path   string
	Size   int64
	SHA256 string
}

// Platform is the binary's platform as the tunnel names it, "linux/amd64".
func (b Binary) Platform() string {
	return b.OS + "/" + b.Arch
}

// Service finds the binaries and runs upgrades. It is safe for use by
// several goroutines.
type Service struct {
	version string
	dir     string
	self    string
	agents  Opener
	logger  *slog.Logger

	mu sync.Mutex
	// sums holds the checksum of each file, by path, until the file
	// changes.
	sums map[string]checksum
	// running holds the servers with an upgrade under way.
	running map[uuid.UUID]bool
}

type checksum struct {
	size    int64
	modTime time.Time
	sha256  string
}

// Option changes how a Service behaves.
type Option func(*Service)

// WithSelf sets the file that stands for Kaze's own executable. Tests use
// it; by default it is os.Executable.
func WithSelf(path string) Option {
	return func(s *Service) {
		s.self = path
	}
}

// New returns a Service that offers version. dir is the folder of
// binaries, or empty for none.
func New(version, dir string, agents Opener, logger *slog.Logger, opts ...Option) *Service {
	s := &Service{
		version: version,
		dir:     dir,
		agents:  agents,
		logger:  logger,
		sums:    map[string]checksum{},
		running: map[uuid.UUID]bool{},
	}

	if self, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(self); err == nil {
			s.self = resolved
		}
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// Version is the version agents are upgraded to.
func (s *Service) Version() string {
	return s.version
}

// Binaries lists the binaries Kaze can hand out, sorted by platform.
func (s *Service) Binaries() ([]Binary, error) {
	paths := map[string]string{}

	if s.self != "" {
		paths[runtime.GOOS+"/"+runtime.GOARCH] = s.self
	}

	if s.dir != "" {
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			return nil, fmt.Errorf("upgrade: reading %s: %w", s.dir, err)
		}

		for _, entry := range entries {
			platform, isBinary := platformOf(entry.Name())
			if isBinary && entry.Type().IsRegular() {
				// A file in the folder wins over Kaze's own executable:
				// the folder is where the release put its builds.
				paths[platform] = filepath.Join(s.dir, entry.Name())
			}
		}
	}

	binaries := make([]Binary, 0, len(paths))

	for platform, path := range paths {
		binary, err := s.describe(platform, path)
		if err != nil {
			return nil, err
		}

		binaries = append(binaries, binary)
	}

	sort.Slice(binaries, func(i, j int) bool { return binaries[i].Platform() < binaries[j].Platform() })

	return binaries, nil
}

// Binary returns the binary of one platform, or ErrNoBinary.
func (s *Service) Binary(goos, goarch string) (Binary, error) {
	binaries, err := s.Binaries()
	if err != nil {
		return Binary{}, err
	}

	for _, binary := range binaries {
		if binary.OS == goos && binary.Arch == goarch {
			return binary, nil
		}
	}

	return Binary{}, ErrNoBinary
}

// Upgrade asks the agent of a server that runs agentVersion to replace
// itself with this Kaze's version, and waits until it says it has. The
// agent restarts right after, so it is offline for a few seconds.
func (s *Service) Upgrade(ctx context.Context, serverID uuid.UUID, agentVersion string) error {
	if agentVersion == s.version {
		return ErrCurrent
	}

	binaries, err := s.Binaries()
	if err != nil {
		return err
	}

	if len(binaries) == 0 {
		return ErrNoBinary
	}

	header := tunnel.UpgradeHeader{Version: s.version, Binaries: map[string]tunnel.UpgradeBinary{}}
	for _, binary := range binaries {
		header.Binaries[binary.Platform()] = tunnel.UpgradeBinary{SHA256: binary.SHA256, Size: binary.Size}
	}

	if !s.start(serverID) {
		return ErrBusy
	}
	defer s.finish(serverID)

	stream, err := s.agents.OpenUpgrade(ctx, serverID, header)
	if err != nil {
		if refused, isRefused := errors.AsType[*tunnel.RefusedError](err); isRefused &&
			strings.Contains(refused.Reason, "does not know this kind of stream") {
			// What agents from before upgrades say to any new stream.
			return ErrTooOld
		}

		return err
	}

	defer func() { _ = stream.Close() }()

	if err := stream.SetReadDeadline(time.Now().Add(resultTimeout)); err != nil {
		return fmt.Errorf("upgrade: setting deadline: %w", err)
	}

	// The read must end when the request does, too.
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()

	result, err := tunnel.ReadUpgradeResult(stream)
	if err != nil {
		return fmt.Errorf("upgrade: waiting for the agent: %w", err)
	}

	if result.Error != "" {
		return &FailedError{Reason: result.Error}
	}

	s.logger.InfoContext(ctx, "agent upgraded",
		slog.String("server_id", serverID.String()),
		slog.String("from", agentVersion),
		slog.String("to", s.version),
	)

	return nil
}

func (s *Service) start(serverID uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running[serverID] {
		return false
	}

	s.running[serverID] = true

	return true
}

func (s *Service) finish(serverID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.running, serverID)
}

// describe reads the size of a binary and its checksum, which is worked
// out once per version of the file.
func (s *Service) describe(platform, path string) (Binary, error) {
	goos, goarch, _ := strings.Cut(platform, "/")

	info, err := os.Stat(path)
	if err != nil {
		return Binary{}, fmt.Errorf("upgrade: %w", err)
	}

	binary := Binary{OS: goos, Arch: goarch, Path: path, Size: info.Size()}

	s.mu.Lock()
	known, isKnown := s.sums[path]
	s.mu.Unlock()

	if isKnown && known.size == info.Size() && known.modTime.Equal(info.ModTime()) {
		binary.SHA256 = known.sha256

		return binary, nil
	}

	sum, err := sumFile(path)
	if err != nil {
		return Binary{}, err
	}

	s.mu.Lock()
	s.sums[path] = checksum{size: info.Size(), modTime: info.ModTime(), sha256: sum}
	s.mu.Unlock()

	binary.SHA256 = sum

	return binary, nil
}

func sumFile(path string) (string, error) {
	file, err := os.Open(path) // #nosec G304 -- a file of the folder the operator set, or Kaze's own executable
	if err != nil {
		return "", fmt.Errorf("upgrade: %w", err)
	}
	defer func() { _ = file.Close() }()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("upgrade: reading %s: %w", path, err)
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

// platformOf reads "linux/amd64" from "kaze-linux-amd64".
func platformOf(name string) (string, bool) {
	rest, hasPrefix := strings.CutPrefix(name, namePrefix)
	if !hasPrefix {
		return "", false
	}

	goos, goarch, hasArch := strings.Cut(rest, "-")
	if !hasArch || goos == "" || goarch == "" || strings.Contains(goarch, "-") {
		return "", false
	}

	platform := goos + "/" + goarch

	return platform, isPlatform(platform)
}

func isPlatform(platform string) bool {
	return tunnel.UpgradeHeader{
		Version:  "x",
		Binaries: map[string]tunnel.UpgradeBinary{platform: {SHA256: strings.Repeat("0", 64), Size: 1}},
	}.Validate() == nil
}
