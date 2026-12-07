package identity

import (
	"strings"
	"sync"
	"time"
)

// Per-account limits on failed logins. They sit on top of the per-address
// rate limit in the API, so guesses at one account from many addresses are
// slowed down too.
const (
	guardMaxFailures = 5
	guardWindow      = 15 * time.Minute
	// guardMaxAccounts is when the guard starts dropping accounts that have
	// no recent failure, so guessing at many unknown emails cannot grow the
	// map without bound.
	guardMaxAccounts = 10_000
)

// loginGuard counts recent failed password and TOTP attempts per account.
// The counts are kept in memory, which is enough while Kaze runs as a single
// process; they reset when it restarts.
type loginGuard struct {
	mu       sync.Mutex
	failures map[string][]time.Time
}

func newLoginGuard() *loginGuard {
	return &loginGuard{failures: make(map[string][]time.Time)}
}

// guardKey makes "A@x.io " and "a@x.io" count as the same account.
func guardKey(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// isBlocked reports whether the account has too many recent failures.
func (g *loginGuard) isBlocked(email string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	return len(g.recent(guardKey(email), now)) >= guardMaxFailures
}

// fail records one failed attempt.
func (g *loginGuard) fail(email string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()

	key := guardKey(email)
	g.failures[key] = append(g.recent(key, now), now)

	if len(g.failures) <= guardMaxAccounts {
		return
	}

	for other := range g.failures {
		// recent deletes the entry when nothing recent is left.
		g.recent(other, now)
	}
}

// reset clears the count after a successful login.
func (g *loginGuard) reset(email string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	delete(g.failures, guardKey(email))
}

// recent drops failures older than the window and returns what is left. The
// caller must hold the lock.
func (g *loginGuard) recent(key string, now time.Time) []time.Time {
	list := g.failures[key]
	cutoff := now.Add(-guardWindow)

	first := 0
	for first < len(list) && !list[first].After(cutoff) {
		first++
	}

	list = list[first:]
	if len(list) == 0 {
		delete(g.failures, key)

		return nil
	}

	g.failures[key] = list

	return list
}
