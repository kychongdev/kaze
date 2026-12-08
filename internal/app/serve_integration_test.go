//go:build integration

package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/config"
)

// startedAddr finds the address in the "server started" log line.
func startedAddr(logs string) string {
	for line := range strings.SplitSeq(logs, "\n") {
		var entry struct {
			Message string `json:"msg"`
			Addr    string `json:"addr"`
		}

		if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "server started" {
			return entry.Addr
		}
	}

	return ""
}

func TestApp_Serve(t *testing.T) {
	t.Parallel()

	// An empty database: Serve has to create the schema itself.
	cfg := testConfig(t, database.NewEmptyDatabase(t))

	logs := &logBuffer{}
	logger := NewLogger(logs, config.Log{Format: config.LogFormatJSON, Level: slog.LevelInfo})

	application, err := New(t.Context(), cfg, logger)
	require.NoError(t, err)
	t.Cleanup(application.Close)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	served := make(chan error, 1)

	go func() { served <- application.Serve(ctx, "test") }()

	require.Eventually(t, func() bool { return startedAddr(logs.String()) != "" }, 30*time.Second, 20*time.Millisecond)

	base := "http://" + startedAddr(logs.String())
	httpClient := &http.Client{Timeout: 10 * time.Second}

	for _, route := range []string{"/healthz", "/readyz"} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+route, http.NoBody)
		require.NoError(t, err)

		reply, err := httpClient.Do(request)
		require.NoError(t, err)

		_, err = io.Copy(io.Discard, reply.Body)
		require.NoError(t, err)
		require.NoError(t, reply.Body.Close())

		assert.Equal(t, http.StatusOK, reply.StatusCode, route)
	}

	// The starter roles were seeded.
	roles, err := application.access.ListRoles(t.Context())
	require.NoError(t, err)
	assert.Len(t, roles, 3)

	// Cancelling the context is what Ctrl+C does: a clean stop is not an
	// error.
	stop()

	select {
	case err := <-served:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("Serve did not return after its context was cancelled")
	}

	assert.Contains(t, logs.String(), "server stopping")
	assert.NotContains(t, logs.String(), cfg.Database.URL, "the database address must not be logged")
}

func TestApp_Serve_AddressInUse(t *testing.T) {
	t.Parallel()

	var listenConfig net.ListenConfig

	taken, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	defer func() { require.NoError(t, taken.Close()) }()

	cfg := testConfig(t, database.NewDatabase(t))
	cfg.ListenAddr = taken.Addr().String()

	application, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(application.Close)

	err = application.Serve(t.Context(), "test")

	require.ErrorContains(t, err, "listening on")
}

func TestApp_Serve_AutoMigrateOff(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, database.NewEmptyDatabase(t))
	cfg.CanAutoMigrate = false

	application, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(application.Close)

	// Without the schema and without permission to create it, Serve must
	// stop with an error instead of running half-working.
	err = application.Serve(t.Context(), "test")

	require.ErrorContains(t, err, "seeding starter roles")
}
