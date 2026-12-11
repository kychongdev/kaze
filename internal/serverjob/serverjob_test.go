package serverjob

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocks(t *testing.T) {
	t.Parallel()

	locks := New()
	server, other := uuid.New(), uuid.New()

	backup, isStarted := locks.Start(server)
	require.True(t, isStarted)

	compose, isStarted := locks.Start(server)
	require.True(t, isStarted, "other jobs run together")

	_, isStarted = locks.StartCleanup(server)
	assert.False(t, isStarted, "no cleanup while a backup runs")
	assert.True(t, locks.IsBusy(server))

	_, isStarted = locks.StartCleanup(other)
	assert.True(t, isStarted, "another server is apart")

	backup()
	backup()
	compose()
	assert.False(t, locks.IsBusy(server), "a done called twice counts once")

	cleanup, isStarted := locks.StartCleanup(server)
	require.True(t, isStarted)

	_, isStarted = locks.Start(server)
	assert.False(t, isStarted, "nothing starts while a cleanup runs")

	_, isStarted = locks.StartCleanup(server)
	assert.False(t, isStarted)

	waited := make(chan error, 1)

	go func() {
		done, err := locks.WaitStart(t.Context(), server)
		if err == nil {
			done()
		}

		waited <- err
	}()

	select {
	case err := <-waited:
		t.Fatalf("WaitStart did not wait for the cleanup: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	cleanup()
	require.NoError(t, <-waited)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	cleanup, _ = locks.StartCleanup(server)
	defer cleanup()

	_, err := locks.WaitStart(ctx, server)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestLocks_Nil(t *testing.T) {
	t.Parallel()

	var locks *Locks

	done, isStarted := locks.StartCleanup(uuid.New())
	assert.True(t, isStarted)
	done()

	done, err := locks.WaitStart(t.Context(), uuid.New())
	require.NoError(t, err)
	done()
	assert.False(t, locks.IsBusy(uuid.New()))
}

func TestLocks_Stopping(t *testing.T) {
	t.Parallel()

	locks := New()
	server := uuid.New()

	compose, isStarted := locks.Start(server)
	require.True(t, isStarted)

	_, isStarted = locks.StartStopping(server)
	assert.False(t, isStarted, "a backup that stops containers waits for a Compose action")

	compose()

	stopping, isStarted := locks.StartStopping(server)
	require.True(t, isStarted)
	assert.Equal(t, Stopping, locks.HeldBy(server))

	_, isStarted = locks.Start(server)
	assert.False(t, isStarted, "no Compose action while containers are stopped")

	_, isStarted = locks.StartCleanup(server)
	assert.False(t, isStarted)

	stopping()
	assert.Equal(t, None, locks.HeldBy(server))

	cleanup, isStarted := locks.StartCleanup(server)
	require.True(t, isStarted)
	assert.Equal(t, Cleanup, locks.HeldBy(server))
	cleanup()
}
