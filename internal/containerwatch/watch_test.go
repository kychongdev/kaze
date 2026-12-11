package containerwatch

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWatcher_RestartLoops(t *testing.T) {
	t.Parallel()

	w := New(nil, nil, nil, slog.New(slog.DiscardHandler))
	w.now = func() time.Time { return start.Add(time.Minute) }

	serverID := uuid.New()
	s := newState()
	w.byID[serverID] = &server{state: s, hasBaseline: true, isLive: true}

	feed(t, s, "create", "start", "die 1", "start", "die 1", "start", "die 1", "start")
	assert.True(t, w.RestartLoops(serverID)["web"])

	feed(t, s, "die 1")
	assert.True(t, w.RestartLoops(serverID)["web"], "between two starts it still loops")

	// Someone stops it: it does not loop.
	feed(t, s, "start", "kill TERM", "die 0", "stop")
	assert.Empty(t, w.RestartLoops(serverID))
}

func TestWatcher_BacksOff(t *testing.T) {
	t.Parallel()

	now := start
	w := New(nil, nil, nil, slog.New(slog.DiscardHandler))
	w.now = func() time.Time { return now }

	serverID := uuid.New()
	connected := start.Add(-time.Hour)

	var waits []time.Duration

	for range 9 {
		w.failed(context.Background(), serverID, connected, assert.AnError)
		waits = append(waits, w.retries[serverID].next.Sub(now))
	}

	assert.Equal(t, []time.Duration{
		5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second,
		160 * time.Second, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute,
	}, waits)

	// A new connection starts over.
	w.failed(context.Background(), serverID, start, assert.AnError)
	require.Equal(t, 1, w.retries[serverID].failures)
}
