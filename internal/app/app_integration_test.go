//go:build integration

package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/config"
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/testdb"
)

// database is the PostgreSQL container shared by the tests of this package.
var database *testdb.Server

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	server, err := testdb.Start(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting test database:", err)

		return 1
	}

	defer func() {
		if err := server.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "stopping test database:", err)
		}
	}()

	database = server

	return m.Run()
}

// logBuffer collects log output from the server goroutine for the test to
// read.
type logBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.String()
}

// testConfig returns settings for an App on the given database.
func testConfig(t *testing.T, databaseURL string) config.Config {
	t.Helper()

	publicURL, err := url.Parse("https://kaze.example.com")
	require.NoError(t, err)

	return config.Config{
		Database:       config.Database{URL: databaseURL, MaxConns: 4},
		Log:            config.Log{Format: config.LogFormatJSON, Level: slog.LevelInfo},
		CanAutoMigrate: true,
		ListenAddr:     "127.0.0.1:0",
		PublicURL:      publicURL,
		SecretKey:      bytes.Repeat([]byte{1}, secret.KeySize),
		SessionIdle:    time.Hour,
		SessionMax:     2 * time.Hour,
		SetupLinkTTL:   time.Hour,
		AuditRetention: 30 * 24 * time.Hour,
	}
}

// newTestApp builds an App on its own migrated database.
func newTestApp(t *testing.T) *App {
	t.Helper()

	application, err := New(t.Context(), testConfig(t, database.NewDatabase(t)), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(application.Close)

	return application
}

func TestNew_BadSecretKey(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, database.NewDatabase(t))
	cfg.SecretKey = []byte("too short")

	_, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))

	require.ErrorIs(t, err, secret.ErrKeySize)
}

func TestNew_UnreachableDatabase(t *testing.T) {
	t.Parallel()

	const password = "do-not-leak-me"

	// Port 1 on this machine: nothing listens there.
	cfg := testConfig(t, "postgres://kaze:"+password+"@127.0.0.1:1/kaze?sslmode=disable&connect_timeout=2")

	_, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))

	require.Error(t, err)
	assert.NotContains(t, err.Error(), password, "the database password must not end up in an error")
}

func TestMigrate(t *testing.T) {
	t.Parallel()

	settings := config.Database{URL: database.NewEmptyDatabase(t), MaxConns: 4}

	applied, err := Migrate(t.Context(), settings)
	require.NoError(t, err)
	assert.Positive(t, applied, "an empty database needs migrations")

	// A second run finds nothing to do.
	applied, err = Migrate(t.Context(), settings)
	require.NoError(t, err)
	assert.Zero(t, applied)
}

func TestNewLogger(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cfg      config.Log
		expected string
	}{
		{name: "json", cfg: config.Log{Format: config.LogFormatJSON}, expected: `"msg":"hello"`},
		{name: "text", cfg: config.Log{Format: config.LogFormatText}, expected: `msg=hello`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			logger := NewLogger(&out, tt.cfg)
			logger.InfoContext(t.Context(), "hello")
			logger.DebugContext(t.Context(), "hidden at the default level")

			assert.Contains(t, out.String(), tt.expected)
			assert.NotContains(t, out.String(), "hidden")
		})
	}
}
