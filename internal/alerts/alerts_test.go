package alerts

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTryAgain(t *testing.T) {
	t.Parallel()

	errAway := errors.New("away")
	errFinal := errors.New("final")
	delays := []time.Duration{time.Millisecond, time.Millisecond}
	isFinal := func(err error) bool { return errors.Is(err, errFinal) }

	// failing returns an attempt that fails with err the first failures
	// times, and counts its calls.
	failing := func(failures int, err error) (attempt func() error, calls *int) {
		calls = new(int)

		return func() error {
			*calls++

			if *calls <= failures {
				return err
			}

			return nil
		}, calls
	}

	t.Run("stops at the first success", func(t *testing.T) {
		t.Parallel()

		attempt, calls := failing(2, errAway)

		require.NoError(t, tryAgain(t.Context(), delays, isFinal, attempt))
		assert.Equal(t, 3, *calls)
	})

	t.Run("gives up after one try more than there are delays", func(t *testing.T) {
		t.Parallel()

		attempt, calls := failing(10, errAway)

		require.ErrorIs(t, tryAgain(t.Context(), delays, isFinal, attempt), errAway)
		assert.Equal(t, 3, *calls)
	})

	t.Run("does not try a final error again", func(t *testing.T) {
		t.Parallel()

		attempt, calls := failing(10, errFinal)

		require.ErrorIs(t, tryAgain(t.Context(), delays, isFinal, attempt), errFinal)
		assert.Equal(t, 1, *calls)
	})

	t.Run("stops waiting when the context ends", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		attempt, calls := failing(10, errAway)

		err := tryAgain(ctx, []time.Duration{time.Hour}, isFinal, attempt)
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, *calls)
	})
}

func TestFormatPct(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "90%", formatPct(90))
	assert.Equal(t, "97.5%", formatPct(97.46))
	assert.Equal(t, "100%", formatPct(99.98))
}

func TestSpanWords(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "45 seconds", spanWords(45*time.Second))
	assert.Equal(t, "1 minute", spanWords(90*time.Second))
	assert.Equal(t, "3 hours", spanWords(3*time.Hour+59*time.Minute))
	assert.Equal(t, "2 days", spanWords(50*time.Hour))
}

func TestNotificationText(t *testing.T) {
	t.Parallel()

	note := Notification{
		State:      StateFiring,
		RuleName:   "High CPU",
		ServerName: "web-1",
		Message:    "CPU at 97%, above 90% for 5 minutes",
		URL:        "https://kaze.example.com/servers/1",
	}

	assert.Equal(t, "[Kaze] web-1: High CPU", note.Subject())
	assert.Equal(t, "Alert on web-1: CPU at 97%, above 90% for 5 minutes.\nRule: High CPU.\nhttps://kaze.example.com/servers/1", note.Text())

	note.State = StateResolved
	assert.Equal(t, "[Kaze] Recovered: web-1: High CPU", note.Subject())
}

func TestTruncate(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "short", truncate("short", 10))
	assert.Equal(t, "abcd…", truncate("abcdefgh", 5))
}

func TestBytesWords(t *testing.T) {
	t.Parallel()

	for size, want := range map[uint64]string{
		512:               "512 B",
		1024:              "1 KiB",
		1536:              "1.5 KiB",
		480 * 1024 * 1024: "480 MiB",
		3 << 30:           "3 GiB",
		5 << 50:           "5120 TiB",
	} {
		assert.Equal(t, want, bytesWords(size), size)
	}
}
