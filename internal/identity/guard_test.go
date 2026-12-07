package identity

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestLoginGuard_IsBlocked(t *testing.T) {
	t.Parallel()

	start := time.Unix(1_800_000_000, 0)

	tests := []struct {
		name     string
		failures int
		askAfter time.Duration
		expected bool
	}{
		{name: "no failures", failures: 0},
		{name: "one below the limit", failures: guardMaxFailures - 1},
		{name: "at the limit", failures: guardMaxFailures, expected: true},
		{name: "above the limit", failures: guardMaxFailures + 3, expected: true},
		{name: "still blocked just inside the window", failures: guardMaxFailures, askAfter: guardWindow - time.Second, expected: true},
		{name: "free again after the window", failures: guardMaxFailures, askAfter: guardWindow},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			guard := newLoginGuard()
			for range tt.failures {
				guard.fail("ada@example.com", start)
			}

			assert.Equal(t, tt.expected, guard.isBlocked("ada@example.com", start.Add(tt.askAfter)))
		})
	}
}

func TestLoginGuard_IsBlocked_SameAccountDifferentSpelling(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_800_000_000, 0)
	guard := newLoginGuard()

	for range guardMaxFailures {
		guard.fail(" Ada@Example.com", now)
	}

	assert.True(t, guard.isBlocked("ada@example.com", now), "case and spaces must not give a fresh count")
	assert.False(t, guard.isBlocked("bob@example.com", now), "another account must not be affected")
}

func TestLoginGuard_Fail_ForgetsOldAccounts(t *testing.T) {
	t.Parallel()

	start := time.Unix(1_800_000_000, 0)
	guard := newLoginGuard()

	for i := range guardMaxAccounts {
		guard.fail(fmt.Sprintf("user%d@example.com", i), start)
	}

	// One more account, after every earlier failure has aged out.
	guard.fail("late@example.com", start.Add(guardWindow+time.Second))

	assert.Len(t, guard.failures, 1, "accounts without a recent failure must be dropped")
}

func TestLoginGuard_Reset(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_800_000_000, 0)
	guard := newLoginGuard()

	for range guardMaxFailures {
		guard.fail("ada@example.com", now)
	}

	guard.reset("ADA@example.com")

	assert.False(t, guard.isBlocked("ada@example.com", now))
}
