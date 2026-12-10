// Package config loads Kaze's settings from environment variables.
//
// Every setting is an environment variable that starts with KAZE_, so the
// same binary runs unchanged on a laptop, in a container and on a server.
// Nothing is read from a file, and the values are never logged: two of them
// (the database address and the secret key) are secrets.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/kychongdev/kaze/internal/secret"
)

// Log formats accepted by KAZE_LOG_FORMAT.
const (
	LogFormatJSON = "json"
	LogFormatText = "text"
)

// previewHostPattern is a DNS name of lower-case labels.
var previewHostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

const (
	minAuditRetention = 24 * time.Hour
	// The rollups are made from the table below them, a little after the
	// fact, so each table must keep its data a while.
	minRawMetricsKept    = time.Hour
	minMinuteMetricsKept = 24 * time.Hour
	minHourMetricsKept   = 24 * time.Hour
	minTerminalIdle      = time.Minute
	// A login alone can be three requests: the password, the code, and a
	// second try at one of them.
	minAuthRateLimit = 5
	// More than the whole API allows one address would never be reached.
	maxAuthRateLimit = 600
	maxDBConns       = 1000
)

// ErrInvalid is returned when a setting is missing or has a value Kaze
// cannot use. The wrapped message names the environment variable.
var ErrInvalid = errors.New("config: invalid setting")

// Config is everything `kaze server` and the user commands need to run.
type Config struct {
	Database Database
	Log      Log
	// CanAutoMigrate makes `kaze server` apply pending database migrations
	// when it starts. Turn it off to run `kaze migrate` as its own step.
	CanAutoMigrate bool
	// ListenAddr is the address the HTTP server binds to.
	ListenAddr string
	// PublicURL is the address users open the dashboard at.
	PublicURL *url.URL
	// SecretKey is the 32-byte key that encrypts TOTP secrets at rest.
	SecretKey []byte
	// SessionIdle ends a session that was not used for this long.
	SessionIdle time.Duration
	// SessionMax ends a session this long after login, used or not.
	SessionMax time.Duration
	// SetupLinkTTL is how long a one-time setup link can be used.
	SetupLinkTTL time.Duration
	// AuditRetention is how long audit entries are kept.
	AuditRetention time.Duration
	// TerminalIdle closes a terminal that got no input for this long.
	TerminalIdle time.Duration
	// AuthRateLimit is how many requests a minute one address may make to
	// the endpoints that take a password, a code, a token or the secret of
	// a deploy hook, all counted together.
	AuthRateLimit int
	// Metrics says how long host metrics are kept at each resolution.
	Metrics MetricsRetention
	// PreviewDomain is where preview hostnames live: a scheme, a host and
	// maybe a port, such as http://203.0.113.10.sslip.io. Nil turns
	// previews off.
	PreviewDomain *url.URL
	// TrustedProxies lists the reverse proxies in front of Kaze. The
	// X-Forwarded-For header is believed only on connections from them.
	TrustedProxies []netip.Prefix
	// DevDockerHost, when set, makes Kaze manage the Docker daemon at this
	// address as a server named "local", without an agent. Development only.
	DevDockerHost string
	// AgentDir is a folder of agent binaries named kaze-<os>-<arch>, of
	// this Kaze's version, which agents are upgraded to. Empty means only
	// Kaze's own binary is handed out.
	AgentDir string
	// BackupImage is the image of the container a volume is mounted in
	// while an agent backs it up or restores it. Servers pull it when they
	// do not have it.
	BackupImage string
	// SMTP is the mail server alerts are sent through by email.
	SMTP SMTP
}

// The ways Kaze can talk to a mail server, for KAZE_SMTP_SECURITY.
const (
	// SMTPStartTLS starts plain and switches to TLS: port 587.
	SMTPStartTLS = "starttls"
	// SMTPTLS speaks TLS from the start: port 465.
	SMTPTLS = "tls"
	// SMTPNone sends in the clear, for a mail server on the same machine
	// or network. A password is never sent this way.
	SMTPNone = "none"
)

// SMTP is the mail server Kaze sends email through. Email is off while
// Host is empty.
type SMTP struct {
	Host     string `env:"KAZE_SMTP_HOST"`
	Port     int    `env:"KAZE_SMTP_PORT"     envDefault:"587"`
	Security string `env:"KAZE_SMTP_SECURITY" envDefault:"starttls"`
	Username string `env:"KAZE_SMTP_USERNAME"`
	// Password is secret: never log it.
	Password string `env:"KAZE_SMTP_PASSWORD"` // #nosec G117 -- a setting read from the environment, never logged
	// From is the sender, such as "Kaze <kaze@example.com>".
	From string `env:"KAZE_SMTP_FROM"`
}

// IsEnabled reports whether a mail server is set up.
func (s SMTP) IsEnabled() bool { return s.Host != "" }

func (s SMTP) validate() error {
	if !s.IsEnabled() {
		return nil
	}

	if s.Port < 1 || s.Port > 65535 {
		return invalid("KAZE_SMTP_PORT must be a port number")
	}

	switch s.Security {
	case SMTPStartTLS, SMTPTLS, SMTPNone:
	default:
		return invalid("KAZE_SMTP_SECURITY must be starttls, tls or none")
	}

	if (s.Username == "") != (s.Password == "") {
		return invalid("KAZE_SMTP_USERNAME and KAZE_SMTP_PASSWORD are set together or not at all")
	}

	if s.Security == SMTPNone && s.Username != "" {
		return invalid("KAZE_SMTP_SECURITY=none sends in the clear, so it cannot be used with a password")
	}

	from, err := mail.ParseAddress(s.From)
	if err != nil || from.Address == "" {
		return invalid("KAZE_SMTP_FROM must be an email address, such as Kaze <kaze@example.com>")
	}

	return nil
}

// Database holds the PostgreSQL settings. `kaze migrate` needs only these.
type Database struct {
	// URL is the PostgreSQL connection string. It contains the password.
	URL string `env:"KAZE_DATABASE_URL,required,notEmpty"`
	// MaxConns caps the connection pool.
	MaxConns int32 `env:"KAZE_DB_MAX_CONNS" envDefault:"10"`
}

// MetricsRetention is how long each resolution of host metrics is kept.
type MetricsRetention struct {
	// Raw is the samples as the agents sent them, every 5 seconds.
	Raw time.Duration `env:"KAZE_METRICS_RAW" envDefault:"24h"`
	// Minutes is the average and maximum of each minute.
	Minutes time.Duration `env:"KAZE_METRICS_1M" envDefault:"336h"`
	// Hours is the average and maximum of each hour.
	Hours time.Duration `env:"KAZE_METRICS_1H" envDefault:"8760h"`
}

// Log holds the logging settings.
type Log struct {
	Format string     `env:"KAZE_LOG_FORMAT" envDefault:"json"`
	Level  slog.Level `env:"KAZE_LOG_LEVEL"  envDefault:"info"`
}

// settings is the raw form of Config, as the environment gives it.
type settings struct {
	Database Database
	Log      Log
	Metrics  MetricsRetention

	CanAutoMigrate bool `env:"KAZE_AUTO_MIGRATE" envDefault:"true"`
	// security: the default binds to this machine only. Kaze expects a
	// reverse proxy that ends TLS in front of it; inside a container, set
	// KAZE_LISTEN_ADDR=:8080 and publish the port to the proxy only.
	ListenAddr     string        `env:"KAZE_LISTEN_ADDR"     envDefault:"127.0.0.1:8080"`
	PublicURL      string        `env:"KAZE_PUBLIC_URL,required,notEmpty"`
	SecretKey      string        `env:"KAZE_SECRET_KEY,required,notEmpty"`
	SessionIdle    time.Duration `env:"KAZE_SESSION_IDLE"    envDefault:"12h"`
	SessionMax     time.Duration `env:"KAZE_SESSION_MAX"     envDefault:"168h"`
	SetupLinkTTL   time.Duration `env:"KAZE_SETUP_LINK_TTL"  envDefault:"24h"`
	AuditRetention time.Duration `env:"KAZE_AUDIT_RETENTION" envDefault:"8760h"`
	TerminalIdle   time.Duration `env:"KAZE_TERMINAL_IDLE"   envDefault:"30m"`
	AuthRateLimit  int           `env:"KAZE_AUTH_RATE_LIMIT" envDefault:"20"`
	PreviewDomain  string        `env:"KAZE_PREVIEW_DOMAIN"`
	TrustedProxies []string      `env:"KAZE_TRUSTED_PROXIES" envSeparator:","`
	DevDockerHost  string        `env:"KAZE_DEV_DOCKER_HOST"`
	AgentDir       string        `env:"KAZE_AGENT_DIR"`
	BackupImage    string        `env:"KAZE_BACKUP_IMAGE"    envDefault:"busybox:1.37"`
	SMTP           SMTP
}

// Load reads and checks every setting.
func Load() (Config, error) {
	var raw settings
	if err := env.Parse(&raw); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	cfg := Config{
		Database:       raw.Database,
		Log:            raw.Log,
		CanAutoMigrate: raw.CanAutoMigrate,
		ListenAddr:     raw.ListenAddr,
		SessionIdle:    raw.SessionIdle,
		SessionMax:     raw.SessionMax,
		SetupLinkTTL:   raw.SetupLinkTTL,
		AuditRetention: raw.AuditRetention,
		TerminalIdle:   raw.TerminalIdle,
		AuthRateLimit:  raw.AuthRateLimit,
		Metrics:        raw.Metrics,
		DevDockerHost:  strings.TrimSpace(raw.DevDockerHost),
		AgentDir:       strings.TrimSpace(raw.AgentDir),
		BackupImage:    strings.TrimSpace(raw.BackupImage),
		SMTP:           raw.SMTP,
	}

	cfg.SMTP.Host = strings.TrimSpace(cfg.SMTP.Host)

	var err error

	if cfg.PublicURL, err = parsePublicURL(raw.PublicURL); err != nil {
		return Config{}, err
	}

	if cfg.SecretKey, err = parseSecretKey(raw.SecretKey); err != nil {
		return Config{}, err
	}

	if cfg.PreviewDomain, err = parsePreviewDomain(raw.PreviewDomain, cfg.PublicURL); err != nil {
		return Config{}, err
	}

	if cfg.TrustedProxies, err = parseProxies(raw.TrustedProxies); err != nil {
		return Config{}, err
	}

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// LoadDatabase reads only the database settings. `kaze migrate` uses it so a
// migration step does not need the secret key or the public URL.
func LoadDatabase() (Database, error) {
	var database Database
	if err := env.Parse(&database); err != nil {
		return Database{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if err := database.validate(); err != nil {
		return Database{}, err
	}

	return database, nil
}

func (c Config) validate() error {
	if err := c.Database.validate(); err != nil {
		return err
	}

	if c.Log.Format != LogFormatJSON && c.Log.Format != LogFormatText {
		return invalid("KAZE_LOG_FORMAT must be json or text")
	}

	if c.SessionIdle <= 0 {
		return invalid("KAZE_SESSION_IDLE must be more than zero")
	}

	if c.SessionMax < c.SessionIdle {
		return invalid("KAZE_SESSION_MAX must not be shorter than KAZE_SESSION_IDLE")
	}

	if c.SetupLinkTTL <= 0 {
		return invalid("KAZE_SETUP_LINK_TTL must be more than zero")
	}

	if c.AuditRetention < minAuditRetention {
		return invalid("KAZE_AUDIT_RETENTION must be at least 24h")
	}

	if c.TerminalIdle < minTerminalIdle {
		return invalid("KAZE_TERMINAL_IDLE must be at least 1m")
	}

	if c.AuthRateLimit < minAuthRateLimit || c.AuthRateLimit > maxAuthRateLimit {
		return invalid("KAZE_AUTH_RATE_LIMIT must be from 5 to 600")
	}

	if err := c.SMTP.validate(); err != nil {
		return err
	}

	if err := c.Metrics.validate(); err != nil {
		return err
	}

	return c.validateDevDockerHost()
}

// validateDevDockerHost keeps the development Docker connection out of real
// installs.
//
// security: whoever can log in to a Kaze with this setting controls the
// Docker daemon of the machine Kaze runs on, which is as good as root. A
// plain-http public URL is only accepted for this machine, so requiring it
// here means the setting cannot be on behind a real domain.
func (c Config) validateDevDockerHost() error {
	if c.DevDockerHost == "" {
		return nil
	}

	isSocket := strings.HasPrefix(c.DevDockerHost, "unix://")
	isTCP := strings.HasPrefix(c.DevDockerHost, "tcp://")

	if !isSocket && !isTCP {
		return invalid("KAZE_DEV_DOCKER_HOST must start with unix:// or tcp://")
	}

	if c.PublicURL.Scheme != "http" {
		return invalid("KAZE_DEV_DOCKER_HOST is for development: it needs KAZE_PUBLIC_URL to be http://localhost")
	}

	return nil
}

func (m MetricsRetention) validate() error {
	switch {
	case m.Raw < minRawMetricsKept:
		return invalid("KAZE_METRICS_RAW must be at least 1h")
	case m.Minutes < minMinuteMetricsKept:
		return invalid("KAZE_METRICS_1M must be at least 24h")
	case m.Hours < minHourMetricsKept:
		return invalid("KAZE_METRICS_1H must be at least 24h")
	}

	return nil
}

func (d Database) validate() error {
	if d.MaxConns < 1 || d.MaxConns > maxDBConns {
		return invalid("KAZE_DB_MAX_CONNS must be between 1 and 1000")
	}

	return nil
}

// parsePublicURL accepts an https address, or http for this machine only.
func parsePublicURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, invalid("KAZE_PUBLIC_URL is not a url")
	}

	isHTTP := parsed.Scheme == "http"
	isHTTPS := parsed.Scheme == "https"

	if parsed.Host == "" || (!isHTTP && !isHTTPS) {
		return nil, invalid("KAZE_PUBLIC_URL must start with https:// or http://")
	}

	// security: session cookies are only marked Secure on https. Plain http
	// is allowed for local development and nowhere else.
	if isHTTP && !isLoopbackHost(parsed.Hostname()) {
		return nil, invalid("KAZE_PUBLIC_URL must use https unless the host is localhost")
	}

	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return nil, invalid("KAZE_PUBLIC_URL must not contain a login, a query or a fragment")
	}

	return parsed, nil
}

// parsePreviewDomain reads KAZE_PREVIEW_DOMAIN: a host name, with a scheme
// and a port when the links should carry them. A bare host name means
// plain http. An empty value turns previews off.
//
// security: a previewed app is somebody's code on a hostname of ours. Its
// hostnames must be apart from the dashboard's, in both directions: an app
// under the dashboard's own name is closer to its cookies than it should
// be, and a dashboard under the preview domain would be taken for a preview.
func parsePreviewDomain(raw string, public *url.URL) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil //nolint:nilnil // no domain and no error means previews are off
	}

	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}

	parsed, err := url.Parse(strings.TrimSuffix(raw, "/"))
	if err != nil || parsed.Hostname() == "" {
		return nil, invalid("KAZE_PREVIEW_DOMAIN must be a host name, such as 203.0.113.10.sslip.io or https://preview.example.com")
	}

	host, err := previewHost(parsed)
	if err != nil {
		return nil, err
	}

	if err := checkApart(host, strings.ToLower(public.Hostname())); err != nil {
		return nil, err
	}

	// Lower case, and with the port a link needs when there is one.
	if port := parsed.Port(); port != "" {
		parsed.Host = host + ":" + port
	} else {
		parsed.Host = host
	}

	return parsed, nil
}

// previewHost checks the shape of a preview domain and returns its host
// name in lower case.
func previewHost(parsed *url.URL) (string, error) {
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", invalid("KAZE_PREVIEW_DOMAIN must use http:// or https://")
	}

	hasExtra := parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil
	if hasExtra {
		return "", invalid("KAZE_PREVIEW_DOMAIN must be only a host name, with a scheme and a port if needed")
	}

	host := strings.ToLower(parsed.Hostname())

	if _, err := netip.ParseAddr(host); err == nil {
		return "", invalid("KAZE_PREVIEW_DOMAIN must be a host name, not an address: use <address>.sslip.io")
	}

	if !previewHostPattern.MatchString(host) {
		return "", invalid("KAZE_PREVIEW_DOMAIN is not a valid host name")
	}

	return host, nil
}

// checkApart refuses a preview domain whose hostnames are not apart from
// the dashboard's.
func checkApart(preview, dashboard string) error {
	switch {
	case preview == dashboard, strings.HasSuffix(dashboard, "."+preview):
		return invalid("KAZE_PREVIEW_DOMAIN must not be the dashboard's own host name or a parent of it")
	case strings.HasSuffix(preview, "."+dashboard) && !isLoopbackHost(dashboard):
		// On a development machine the dashboard is "localhost" and
		// "preview.localhost" is the only name that needs no setup.
		return invalid("KAZE_PREVIEW_DOMAIN must not be under the dashboard's host name")
	default:
		return nil
	}
}

func parseSecretKey(raw string) ([]byte, error) {
	// The decode error is not kept: it could repeat part of the key.
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(key) != secret.KeySize {
		return nil, invalid("KAZE_SECRET_KEY must be 32 random bytes in base64, as printed by `kaze genkey`")
	}

	return key, nil
}

func parseProxies(raw []string) ([]netip.Prefix, error) {
	proxies := make([]netip.Prefix, 0, len(raw))

	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}

		prefix, err := parsePrefix(item)
		if err != nil {
			return nil, fmt.Errorf("%w: KAZE_TRUSTED_PROXIES: %q is not an address or a cidr range", ErrInvalid, item)
		}

		proxies = append(proxies, prefix)
	}

	return proxies, nil
}

// parsePrefix reads "10.0.0.0/8" as a range and "10.0.0.1" as one address.
func parsePrefix(raw string) (netip.Prefix, error) {
	if strings.Contains(raw, "/") {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("parsing cidr range: %w", err)
		}

		return prefix.Masked(), nil
	}

	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("parsing address: %w", err)
	}

	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}

	addr, err := netip.ParseAddr(host)

	return err == nil && addr.IsLoopback()
}

func invalid(message string) error {
	return fmt.Errorf("%w: %s", ErrInvalid, message)
}
