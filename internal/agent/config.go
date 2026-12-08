// Package agent is the part of Kaze that runs on a managed server.
//
// The agent dials out to Kaze and keeps one connection open, so the server
// needs no open port. It does what Kaze asks through that connection: for
// now, passing bytes to and from the Docker socket. It decides nothing
// itself and trusts Kaze fully, which is why it only ever talks to the
// address it was enrolled with, over TLS.
package agent

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// DefaultConfigPath is where the agent keeps what it got at enrollment.
	DefaultConfigPath = "/etc/kaze/agent.json"
	// DefaultDockerHost is the Docker socket of the server.
	DefaultDockerHost = "unix:///var/run/docker.sock"

	configFileMode = 0o600
	configDirMode  = 0o700
	// othersMask selects the permission bits of group and others.
	othersMask = 0o077

	schemeHTTP  = "http"
	schemeHTTPS = "https"
	schemeUnix  = "unix"
	schemeTCP   = "tcp"

	// handshakeTimeout bounds setting up one connection to Kaze, so a
	// network that swallows packets cannot hang the agent.
	handshakeTimeout = 30 * time.Second
)

// shellUserPattern is what an account name on a Unix system may look like.
var shellUserPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`)

// Errors returned by this package. Callers match them with errors.Is.
var (
	// ErrInvalidConfig is returned when the agent's settings cannot be used.
	ErrInvalidConfig = errors.New("agent: invalid config")
	// ErrAlreadyEnrolled is returned by Enroll when the server already has
	// a config file and was not told to replace it.
	ErrAlreadyEnrolled = errors.New("agent: this server is already enrolled")
	// ErrNotEnrolled is returned when the config file does not exist.
	ErrNotEnrolled = errors.New("agent: this server is not enrolled")
)

// Config is what the agent needs to connect. It is written once, by Enroll.
type Config struct {
	// ServerURL is the address of Kaze, such as https://kaze.example.com.
	ServerURL string `json:"server_url"`
	// ServerID is this server's ID in Kaze.
	ServerID uuid.UUID `json:"server_id"`
	// Credential proves to Kaze that the agent is this server.
	Credential string `json:"credential"` // #nosec G117 -- the agent's own secret, stored in a root-only file
	// CAFile is a certificate file to verify Kaze with, for a Kaze behind a
	// private certificate authority. Empty means the system's own.
	CAFile string `json:"ca_file,omitempty"`
	// DockerHost is where the Docker daemon listens. Empty means
	// DefaultDockerHost.
	DockerHost string `json:"docker_host,omitempty"`
	// ShellUser is the account the host terminal runs as. Empty means
	// DefaultShellUser.
	ShellUser string `json:"shell_user,omitempty"`
	// NoTerminal turns the host terminal off on this server. Kaze cannot
	// change it: only whoever can edit this file can.
	NoTerminal bool `json:"no_terminal,omitempty"`
	// ProjectsDir is where the files of Compose projects are written.
	// Empty means DefaultProjectsDir.
	ProjectsDir string `json:"projects_dir,omitempty"`
}

// LoadConfig reads the config file. It returns ErrNotEnrolled when the
// file does not exist and ErrInvalidConfig when it cannot be used,
// including when other users of the machine could read it.
func LoadConfig(path string) (Config, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, fmt.Errorf("%w: %s does not exist", ErrNotEnrolled, path)
	}

	if err != nil {
		return Config{}, fmt.Errorf("checking agent config: %w", err)
	}

	// security: the file holds the credential. Whoever can read it can
	// pretend to be this server.
	if info.Mode().Perm()&othersMask != 0 {
		return Config{}, fmt.Errorf("%w: %s must be readable by its owner only (chmod 600)", ErrInvalidConfig, path)
	}

	raw, err := os.ReadFile(path) // #nosec G304 -- the path is chosen by the operator who starts the agent
	if err != nil {
		return Config{}, fmt.Errorf("reading agent config: %w", err)
	}

	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		// The decode error is not kept: it can quote parts of the file.
		return Config{}, fmt.Errorf("%w: %s is not valid JSON", ErrInvalidConfig, path)
	}

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// save writes the config file so that it never exists half-written and is
// never readable by others.
func (c Config) save(path string) error {
	encoded, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding agent config: %w", err)
	}

	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, configDirMode); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}

	// CreateTemp makes the file with mode 0600.
	temporary, err := os.CreateTemp(directory, ".agent-*.json")
	if err != nil {
		return fmt.Errorf("creating agent config: %w", err)
	}

	// After a successful rename there is nothing left to remove.
	defer func() { _ = os.Remove(temporary.Name()) }()

	if _, err := temporary.Write(append(encoded, '\n')); err != nil {
		_ = temporary.Close()

		return fmt.Errorf("writing agent config: %w", err)
	}

	if err := temporary.Close(); err != nil {
		return fmt.Errorf("writing agent config: %w", err)
	}

	if err := os.Chmod(temporary.Name(), configFileMode); err != nil {
		return fmt.Errorf("protecting agent config: %w", err)
	}

	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("replacing agent config: %w", err)
	}

	return nil
}

func (c Config) validate() error {
	if _, err := parseServerURL(c.ServerURL); err != nil {
		return err
	}

	if c.ServerID == uuid.Nil {
		return fmt.Errorf("%w: server_id is missing", ErrInvalidConfig)
	}

	if c.Credential == "" {
		return fmt.Errorf("%w: credential is missing", ErrInvalidConfig)
	}

	if _, _, err := c.dockerAddress(); err != nil {
		return err
	}

	if !shellUserPattern.MatchString(c.shellUser()) {
		return fmt.Errorf("%w: shell_user must be the name of an account on this server", ErrInvalidConfig)
	}

	if !filepath.IsAbs(c.projectsDir()) {
		return fmt.Errorf("%w: projects_dir must be an absolute path", ErrInvalidConfig)
	}

	return nil
}

// projectsDir returns where the files of Compose projects are written.
func (c Config) projectsDir() string {
	if c.ProjectsDir == "" {
		return DefaultProjectsDir
	}

	return filepath.Clean(c.ProjectsDir)
}

// shellUser returns the account the host terminal runs as.
func (c Config) shellUser() string {
	if c.ShellUser == "" {
		return DefaultShellUser
	}

	return c.ShellUser
}

// dockerAddress returns the network and address of the Docker daemon.
func (c Config) dockerAddress() (network, address string, err error) {
	host := c.DockerHost
	if host == "" {
		host = DefaultDockerHost
	}

	scheme, rest, hasScheme := strings.Cut(host, "://")
	if !hasScheme || rest == "" {
		return "", "", fmt.Errorf("%w: docker_host must look like unix:///path or tcp://host:port", ErrInvalidConfig)
	}

	switch scheme {
	case schemeUnix, schemeTCP:
		return scheme, rest, nil
	default:
		return "", "", fmt.Errorf("%w: docker_host must start with unix:// or tcp://", ErrInvalidConfig)
	}
}

// parseServerURL checks the address of Kaze and returns it without a
// trailing slash.
//
// security: everything the agent sends, first of all its credential, goes
// to this address. Plain http is accepted only for this machine itself, for
// development; anywhere else it would send the credential in the clear.
func parseServerURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || parsed.Host == "" {
		// The parse error is not kept: it repeats the input.
		return nil, fmt.Errorf("%w: the server address must look like https://kaze.example.com", ErrInvalidConfig)
	}

	hasExtra := parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != ""
	if hasExtra {
		return nil, fmt.Errorf("%w: the server address must be only a scheme and a host", ErrInvalidConfig)
	}

	switch parsed.Scheme {
	case schemeHTTPS:
		return parsed, nil
	case schemeHTTP:
		if isLoopback(parsed.Hostname()) {
			return parsed, nil
		}

		return nil, fmt.Errorf("%w: the server address must use https", ErrInvalidConfig)
	default:
		return nil, fmt.Errorf("%w: the server address must use https", ErrInvalidConfig)
	}
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}

	addr, err := netip.ParseAddr(host)

	return err == nil && addr.IsLoopback()
}

// newHTTPClient returns the client for every request to Kaze.
func newHTTPClient(caFile string) (*http.Client, error) {
	transport := &http.Transport{
		// A proxy from the environment is honoured: some servers reach
		// the internet only through one.
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: handshakeTimeout, KeepAlive: handshakeTimeout}).DialContext,
		TLSHandshakeTimeout:   handshakeTimeout,
		ResponseHeaderTimeout: handshakeTimeout,
		ForceAttemptHTTP2:     false,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}

	if caFile != "" {
		pem, err := os.ReadFile(caFile) // #nosec G304 -- the path is chosen by the operator who enrolls the agent
		if err != nil {
			return nil, fmt.Errorf("reading ca file: %w", err)
		}

		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%w: %s holds no certificate", ErrInvalidConfig, caFile)
		}

		transport.TLSClientConfig.RootCAs = roots
	}

	return &http.Client{
		Transport: transport,
		// security: a redirect could send the credential somewhere else.
		// Kaze never redirects its API, so none is followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}
