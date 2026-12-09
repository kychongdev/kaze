package config

import (
	"bytes"
	"encoding/base64"
	"log/slog"
	"maps"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests change environment variables, so they cannot run in parallel.

var validKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))

// setEnv gives every KAZE_ variable a known value: the required ones a valid
// value, the optional ones empty, then applies the overrides.
func setEnv(t *testing.T, overrides map[string]string) {
	t.Helper()

	env := map[string]string{
		"KAZE_DATABASE_URL":           "postgres://kaze:pw@127.0.0.1:5432/kaze",
		"KAZE_PUBLIC_URL":             "https://kaze.example.com",
		"KAZE_SECRET_KEY":             validKey,
		"KAZE_DB_MAX_CONNS":           "10",
		"KAZE_AUTO_MIGRATE":           "true",
		"KAZE_LISTEN_ADDR":            "127.0.0.1:8080",
		"KAZE_SESSION_IDLE":           "12h",
		"KAZE_SESSION_MAX":            "168h",
		"KAZE_SETUP_LINK_TTL":         "24h",
		"KAZE_AUDIT_RETENTION":        "8760h",
		"KAZE_TERMINAL_IDLE":          "30m",
		"KAZE_TERMINAL_DETACHED_IDLE": "10m",
		"KAZE_PREVIEW_DOMAIN":         "",
		"KAZE_TRUSTED_PROXIES":        "",
		"KAZE_LOG_FORMAT":             "json",
		"KAZE_LOG_LEVEL":              "info",
		"KAZE_DEV_DOCKER_HOST":        "",
		"KAZE_SMTP_HOST":              "",
		"KAZE_SMTP_PORT":              "587",
		"KAZE_SMTP_SECURITY":          "starttls",
		"KAZE_SMTP_USERNAME":          "",
		"KAZE_SMTP_PASSWORD":          "",
		"KAZE_SMTP_FROM":              "",
	}

	maps.Copy(env, overrides)

	for key, value := range env {
		t.Setenv(key, value)
	}
}

func TestLoad(t *testing.T) { //nolint:paralleltest // changes environment variables
	setEnv(t, map[string]string{
		"KAZE_TRUSTED_PROXIES": "10.0.0.7/8, 127.0.0.1",
		"KAZE_LOG_FORMAT":      "text",
		"KAZE_LOG_LEVEL":       "debug",
		"KAZE_AUTO_MIGRATE":    "false",
	})

	cfg, err := Load()
	require.NoError(t, err)

	assert.Equal(t, "postgres://kaze:pw@127.0.0.1:5432/kaze", cfg.Database.URL)
	assert.Equal(t, int32(10), cfg.Database.MaxConns)
	assert.False(t, cfg.CanAutoMigrate)
	assert.Equal(t, "127.0.0.1:8080", cfg.ListenAddr)
	assert.Equal(t, "https://kaze.example.com", cfg.PublicURL.String())
	assert.Equal(t, bytes.Repeat([]byte{7}, 32), cfg.SecretKey)
	assert.Equal(t, 12*time.Hour, cfg.SessionIdle)
	assert.Equal(t, 7*24*time.Hour, cfg.SessionMax)
	assert.Equal(t, 24*time.Hour, cfg.SetupLinkTTL)
	assert.Equal(t, 365*24*time.Hour, cfg.AuditRetention)
	assert.Equal(t, 30*time.Minute, cfg.TerminalIdle)
	assert.Equal(t, 10*time.Minute, cfg.TerminalDetachedIdle)
	assert.Equal(t, MetricsRetention{Raw: 24 * time.Hour, Minutes: 14 * 24 * time.Hour, Hours: 365 * 24 * time.Hour}, cfg.Metrics)
	assert.Equal(t, LogFormatText, cfg.Log.Format)
	assert.Equal(t, slog.LevelDebug, cfg.Log.Level)
	assert.Equal(
		t,
		[]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("127.0.0.1/32")},
		cfg.TrustedProxies,
	)
}

func TestLoad_Invalid(t *testing.T) { //nolint:paralleltest // changes environment variables
	tests := []struct {
		name      string
		overrides map[string]string
		// mentions is the variable the message must name, so the operator
		// knows what to fix.
		mentions string
	}{
		{name: "no database url", overrides: map[string]string{"KAZE_DATABASE_URL": ""}, mentions: "KAZE_DATABASE_URL"},
		{name: "no public url", overrides: map[string]string{"KAZE_PUBLIC_URL": ""}, mentions: "KAZE_PUBLIC_URL"},
		{name: "no secret key", overrides: map[string]string{"KAZE_SECRET_KEY": ""}, mentions: "KAZE_SECRET_KEY"},
		{
			name:      "public url without scheme",
			overrides: map[string]string{"KAZE_PUBLIC_URL": "kaze.example.com"},
			mentions:  "KAZE_PUBLIC_URL",
		},
		{
			name:      "public url with another scheme",
			overrides: map[string]string{"KAZE_PUBLIC_URL": "ftp://kaze.example.com"},
			mentions:  "KAZE_PUBLIC_URL",
		},
		{
			// Session cookies would travel in the clear.
			name:      "plain http on a public host",
			overrides: map[string]string{"KAZE_PUBLIC_URL": "http://kaze.example.com"},
			mentions:  "https",
		},
		{
			name:      "public url with a login",
			overrides: map[string]string{"KAZE_PUBLIC_URL": "https://user:pw@kaze.example.com"},
			mentions:  "KAZE_PUBLIC_URL",
		},
		{
			name:      "public url with a query",
			overrides: map[string]string{"KAZE_PUBLIC_URL": "https://kaze.example.com/?a=b"},
			mentions:  "KAZE_PUBLIC_URL",
		},
		{
			name:      "secret key is not base64",
			overrides: map[string]string{"KAZE_SECRET_KEY": "not base64 at all!"},
			mentions:  "KAZE_SECRET_KEY",
		},
		{
			name:      "secret key is too short",
			overrides: map[string]string{"KAZE_SECRET_KEY": base64.StdEncoding.EncodeToString([]byte("short"))},
			mentions:  "KAZE_SECRET_KEY",
		},
		{
			name:      "session max shorter than idle",
			overrides: map[string]string{"KAZE_SESSION_IDLE": "12h", "KAZE_SESSION_MAX": "1h"},
			mentions:  "KAZE_SESSION_MAX",
		},
		{name: "zero session idle", overrides: map[string]string{"KAZE_SESSION_IDLE": "0s"}, mentions: "KAZE_SESSION_IDLE"},
		{name: "zero setup link ttl", overrides: map[string]string{"KAZE_SETUP_LINK_TTL": "0s"}, mentions: "KAZE_SETUP_LINK_TTL"},
		{name: "audit retention too short", overrides: map[string]string{"KAZE_AUDIT_RETENTION": "1h"}, mentions: "KAZE_AUDIT_RETENTION"},
		{name: "terminal idle too short", overrides: map[string]string{"KAZE_TERMINAL_IDLE": "5s"}, mentions: "KAZE_TERMINAL_IDLE"},
		{name: "detached terminal idle too short", overrides: map[string]string{"KAZE_TERMINAL_DETACHED_IDLE": "5s"}, mentions: "KAZE_TERMINAL_DETACHED_IDLE"},
		{name: "raw metrics kept too briefly", overrides: map[string]string{"KAZE_METRICS_RAW": "30m"}, mentions: "KAZE_METRICS_RAW"},
		{name: "minute metrics kept too briefly", overrides: map[string]string{"KAZE_METRICS_1M": "2h"}, mentions: "KAZE_METRICS_1M"},
		{name: "hour metrics kept too briefly", overrides: map[string]string{"KAZE_METRICS_1H": "1h"}, mentions: "KAZE_METRICS_1H"},
		{name: "preview domain is an address", overrides: map[string]string{"KAZE_PREVIEW_DOMAIN": "203.0.113.10"}, mentions: "sslip.io"},
		{name: "preview domain with a path", overrides: map[string]string{"KAZE_PREVIEW_DOMAIN": "https://preview.example.com/x"}, mentions: "KAZE_PREVIEW_DOMAIN"},
		{name: "preview domain with another scheme", overrides: map[string]string{"KAZE_PREVIEW_DOMAIN": "ftp://preview.example.com"}, mentions: "KAZE_PREVIEW_DOMAIN"},
		{name: "preview domain is the dashboard", overrides: map[string]string{"KAZE_PREVIEW_DOMAIN": "kaze.example.com"}, mentions: "dashboard"},
		{name: "preview domain above the dashboard", overrides: map[string]string{"KAZE_PREVIEW_DOMAIN": "example.com"}, mentions: "dashboard"},
		{name: "preview domain under the dashboard", overrides: map[string]string{"KAZE_PREVIEW_DOMAIN": "preview.kaze.example.com"}, mentions: "dashboard"},
		{name: "preview domain is not a host name", overrides: map[string]string{"KAZE_PREVIEW_DOMAIN": "pre_view.example.com"}, mentions: "KAZE_PREVIEW_DOMAIN"},
		{name: "unknown log format", overrides: map[string]string{"KAZE_LOG_FORMAT": "xml"}, mentions: "KAZE_LOG_FORMAT"},
		{name: "bad duration", overrides: map[string]string{"KAZE_SESSION_IDLE": "soon"}, mentions: "SessionIdle"},
		{name: "bad proxy", overrides: map[string]string{"KAZE_TRUSTED_PROXIES": "10.0.0.1,proxy"}, mentions: "KAZE_TRUSTED_PROXIES"},
		{name: "bad proxy range", overrides: map[string]string{"KAZE_TRUSTED_PROXIES": "10.0.0.0/99"}, mentions: "KAZE_TRUSTED_PROXIES"},
		{name: "zero db connections", overrides: map[string]string{"KAZE_DB_MAX_CONNS": "0"}, mentions: "KAZE_DB_MAX_CONNS"},
		{name: "smtp without a sender", overrides: map[string]string{"KAZE_SMTP_HOST": "smtp.example.com"}, mentions: "KAZE_SMTP_FROM"},
		{
			name:      "smtp with an unknown security",
			overrides: map[string]string{"KAZE_SMTP_HOST": "smtp.example.com", "KAZE_SMTP_FROM": "kaze@example.com", "KAZE_SMTP_SECURITY": "ssl"},
			mentions:  "KAZE_SMTP_SECURITY",
		},
		{
			name:      "smtp with a bad port",
			overrides: map[string]string{"KAZE_SMTP_HOST": "smtp.example.com", "KAZE_SMTP_FROM": "kaze@example.com", "KAZE_SMTP_PORT": "70000"},
			mentions:  "KAZE_SMTP_PORT",
		},
		{
			name:      "smtp with a user name and no password",
			overrides: map[string]string{"KAZE_SMTP_HOST": "smtp.example.com", "KAZE_SMTP_FROM": "kaze@example.com", "KAZE_SMTP_USERNAME": "kaze"},
			mentions:  "KAZE_SMTP_PASSWORD",
		},
		{
			// The password would travel in the clear.
			name: "smtp password without encryption",
			overrides: map[string]string{
				"KAZE_SMTP_HOST": "smtp.example.com", "KAZE_SMTP_FROM": "kaze@example.com", "KAZE_SMTP_SECURITY": "none",
				"KAZE_SMTP_USERNAME": "kaze", "KAZE_SMTP_PASSWORD": "pw",
			},
			mentions: "KAZE_SMTP_SECURITY",
		},
	}

	for _, tt := range tests { //nolint:paralleltest // changes environment variables
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.overrides)

			_, err := Load()

			require.ErrorIs(t, err, ErrInvalid)
			assert.Contains(t, err.Error(), tt.mentions)
		})
	}
}

func TestLoad_SMTP(t *testing.T) { //nolint:paralleltest // changes environment variables
	setEnv(t, nil)

	cfg, err := Load()
	require.NoError(t, err)
	assert.False(t, cfg.SMTP.IsEnabled(), "email is off unless a mail server is set")

	setEnv(t, map[string]string{
		"KAZE_SMTP_HOST":     " smtp.example.com ",
		"KAZE_SMTP_FROM":     "Kaze <kaze@example.com>",
		"KAZE_SMTP_USERNAME": "kaze",
		"KAZE_SMTP_PASSWORD": "pw",
	})

	cfg, err = Load()
	require.NoError(t, err)
	assert.Equal(t, SMTP{
		Host: "smtp.example.com", Port: 587, Security: SMTPStartTLS,
		Username: "kaze", Password: "pw", From: "Kaze <kaze@example.com>",
	}, cfg.SMTP)
	assert.True(t, cfg.SMTP.IsEnabled())
}

func TestLoad_ErrorsDoNotLeakSecrets(t *testing.T) { //nolint:paralleltest // changes environment variables
	const (
		password = "s3cr3t-db-password"
		badKey   = "this-is-my-secret-key-but-not-base64!"
	)

	setEnv(t, map[string]string{
		"KAZE_DATABASE_URL": "postgres://kaze:" + password + "@127.0.0.1:5432/kaze",
		"KAZE_SECRET_KEY":   badKey,
	})

	_, err := Load()

	require.Error(t, err)
	assert.NotContains(t, err.Error(), password)
	assert.NotContains(t, err.Error(), badKey)
}

func TestLoad_PublicURL(t *testing.T) { //nolint:paralleltest // changes environment variables
	// Plain http is fine on this machine, for development.
	local := []string{"http://localhost:8080", "http://127.0.0.1:8080", "http://kaze.localhost", "http://[::1]:8080"}

	for _, raw := range local { //nolint:paralleltest // changes environment variables
		t.Run(raw, func(t *testing.T) {
			setEnv(t, map[string]string{"KAZE_PUBLIC_URL": raw})

			cfg, err := Load()

			require.NoError(t, err)
			assert.Equal(t, raw, cfg.PublicURL.String())
		})
	}
}

func TestLoadDatabase(t *testing.T) { //nolint:paralleltest // changes environment variables
	// Only the database settings are set: this is what `kaze migrate` gets.
	setEnv(t, map[string]string{
		"KAZE_PUBLIC_URL":   "",
		"KAZE_SECRET_KEY":   "",
		"KAZE_DB_MAX_CONNS": "4",
	})

	database, err := LoadDatabase()

	require.NoError(t, err)
	assert.Equal(t, "postgres://kaze:pw@127.0.0.1:5432/kaze", database.URL)
	assert.Equal(t, int32(4), database.MaxConns)
}

func TestLoadDatabase_Invalid(t *testing.T) { //nolint:paralleltest // changes environment variables
	setEnv(t, map[string]string{"KAZE_DATABASE_URL": ""})

	_, err := LoadDatabase()

	require.ErrorIs(t, err, ErrInvalid)
}

func TestLoad_DevDockerHost(t *testing.T) { //nolint:paralleltest // changes environment variables
	setEnv(t, map[string]string{})

	cfg, err := Load()
	require.NoError(t, err)
	assert.Empty(t, cfg.DevDockerHost, "Kaze must not control a local Docker daemon unless asked to")

	for _, host := range []string{"unix:///var/run/docker.sock", "tcp://127.0.0.1:2375"} {
		setEnv(t, map[string]string{
			"KAZE_PUBLIC_URL":      "http://localhost:8080",
			"KAZE_DEV_DOCKER_HOST": host,
		})

		cfg, err = Load()
		require.NoError(t, err, host)
		assert.Equal(t, host, cfg.DevDockerHost)
	}
}

// The development Docker connection hands the machine's Docker daemon to
// everyone who can log in. It must be impossible to turn on for a Kaze that
// is reachable under a real address.
func TestLoad_DevDockerHost_Invalid(t *testing.T) { //nolint:paralleltest // changes environment variables
	tests := []struct {
		name      string
		publicURL string
		host      string
	}{
		{name: "behind a real domain", publicURL: "https://kaze.example.com", host: "unix:///var/run/docker.sock"},
		{name: "https on this machine", publicURL: "https://localhost:8443", host: "unix:///var/run/docker.sock"},
		{name: "not a docker address", publicURL: "http://localhost:8080", host: "/var/run/docker.sock"},
		{name: "another scheme", publicURL: "http://localhost:8080", host: "ssh://root@10.0.0.5"},
	}

	for _, test := range tests { //nolint:paralleltest // changes environment variables
		t.Run(test.name, func(t *testing.T) {
			setEnv(t, map[string]string{"KAZE_PUBLIC_URL": test.publicURL, "KAZE_DEV_DOCKER_HOST": test.host})

			_, err := Load()
			require.ErrorIs(t, err, ErrInvalid)
			assert.Contains(t, err.Error(), "KAZE_DEV_DOCKER_HOST")
		})
	}
}

func TestLoad_PreviewDomain(t *testing.T) { //nolint:paralleltest // changes environment variables
	tests := []struct {
		name     string
		public   string
		value    string
		expected string
	}{
		{name: "not set turns previews off", public: "https://kaze.example.com", value: "", expected: ""},
		{name: "a bare host name is plain http", public: "https://kaze.example.com", value: "203.0.113.10.sslip.io", expected: "http://203.0.113.10.sslip.io"},
		{name: "https for a domain of one's own", public: "https://kaze.example.com", value: "https://preview.example.com", expected: "https://preview.example.com"},
		{name: "case and a trailing slash do not matter", public: "https://kaze.example.com", value: " HTTPS://Preview.Example.COM/ ", expected: "https://preview.example.com"},
		{name: "a sibling of the dashboard", public: "https://kaze.example.com", value: "preview.example.com", expected: "http://preview.example.com"},
		{name: "on a development machine", public: "http://localhost:8080", value: "http://preview.localhost:8080", expected: "http://preview.localhost:8080"},
	}

	for _, tt := range tests { //nolint:paralleltest // changes environment variables
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, map[string]string{"KAZE_PUBLIC_URL": tt.public, "KAZE_PREVIEW_DOMAIN": tt.value})

			cfg, err := Load()
			require.NoError(t, err)

			if tt.expected == "" {
				assert.Nil(t, cfg.PreviewDomain)

				return
			}

			require.NotNil(t, cfg.PreviewDomain)
			assert.Equal(t, tt.expected, cfg.PreviewDomain.String())
		})
	}
}
