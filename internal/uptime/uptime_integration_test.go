//go:build integration

package uptime

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/store"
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

// clock is a time that tests move on.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) advance(span time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(span)
}

// site answers with the status it is set to.
type site struct {
	status atomic.Int32
	calls  atomic.Int32
	server *httptest.Server
}

func newSite(t *testing.T) *site {
	t.Helper()

	s := &site{}
	s.status.Store(http.StatusOK)
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.calls.Add(1)
		w.WriteHeader(int(s.status.Load()))
		_, _ = io.WriteString(w, "hello")
	}))
	t.Cleanup(s.server.Close)

	return s
}

type fixture struct {
	queries *store.Queries
	service *Service
	clock   *clock
	group   uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	pool := database.NewPool(t)
	queries := store.New(pool)

	group, err := queries.CreateGroup(t.Context(), store.CreateGroupParams{ID: uuid.New(), Name: "g-" + uuid.NewString()})
	require.NoError(t, err)

	now := &clock{now: time.Now().UTC().Truncate(time.Second)}

	f := &fixture{
		queries: queries,
		clock:   now,
		group:   group.ID,
		service: New(pool, slog.New(slog.DiscardHandler),
			WithClock(now.Now), WithTick(5*time.Millisecond), WithRetryDelay(20*time.Second)),
	}

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan struct{})

	go func() {
		defer close(done)

		f.service.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	return f
}

func (f *fixture) state(t *testing.T, id uuid.UUID) Check {
	t.Helper()

	check, err := f.service.GetCheck(t.Context(), id)
	require.NoError(t, err)

	return check
}

// awaitCalls waits until the site was called count times in all.
func awaitCalls(t *testing.T, target *site, count int32) {
	t.Helper()

	require.Eventually(t, func() bool { return target.calls.Load() >= count }, 5*time.Second, 5*time.Millisecond,
		"the site was called %d times, not %d", target.calls.Load(), count)
}

func TestRun_DownAfterFailuresInARowAndUpAgain(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	target := newSite(t)

	check, err := f.service.CreateCheck(t.Context(), Params{
		GroupID: f.group, Name: "Site", Kind: KindHTTP, URL: target.server.URL, IsEnabled: true,
	}, nil)
	require.NoError(t, err)

	// The first call comes at once.
	awaitCalls(t, target, 1)
	require.Eventually(t, func() bool { return f.state(t, check.ID).State == StateUp }, 5*time.Second, 5*time.Millisecond)

	// The site breaks. The next call, a minute later, fails, but one
	// failure does not make the check down.
	target.status.Store(http.StatusBadGateway)
	f.clock.advance(time.Minute)
	awaitCalls(t, target, 2)
	require.Eventually(t, func() bool { return f.state(t, check.ID).LastError != nil }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, StateUp, f.state(t, check.ID).State)

	// The second failure comes after the retry delay, not a whole interval.
	f.clock.advance(20 * time.Second)
	awaitCalls(t, target, 3)
	require.Eventually(t, func() bool { return f.state(t, check.ID).State == StateDown }, 5*time.Second, 5*time.Millisecond)

	down := f.state(t, check.ID)
	assert.Equal(t, "answered 502 Bad Gateway, expected 200 to 399", *down.LastError)

	outages, err := f.service.Outages(t.Context(), check.ID)
	require.NoError(t, err)
	require.Len(t, outages, 1)
	assert.Nil(t, outages[0].EndedAt)
	assert.Equal(t, *down.LastError, outages[0].Error)

	// Back at the first success.
	target.status.Store(http.StatusOK)
	f.clock.advance(time.Minute)
	awaitCalls(t, target, 4)
	require.Eventually(t, func() bool { return f.state(t, check.ID).State == StateUp }, 5*time.Second, 5*time.Millisecond)

	outages, err = f.service.Outages(t.Context(), check.ID)
	require.NoError(t, err)
	require.Len(t, outages, 1)
	require.NotNil(t, outages[0].EndedAt)

	failures, err := f.service.Failures(t.Context(), check.ID)
	require.NoError(t, err)
	assert.Len(t, failures, 2)

	history, err := f.service.History(t.Context(), check.ID, PeriodDay)
	require.NoError(t, err)
	assert.Len(t, history, 4)

	// The figures are there before the hours are summed, for this check
	// alone as for all.
	summaries, err := f.service.Summaries(t.Context(), &check.ID)
	require.NoError(t, err)
	require.Len(t, summaries, 1)

	summary := summaries[check.ID]
	require.NotNil(t, summary.Uptime24h)
	assert.InDelta(t, 50, *summary.Uptime24h, 0.01)
	assert.Equal(t, 4, summary.Calls24h)
	require.NotNil(t, summary.Uptime30d)
	assert.Equal(t, 4, summary.Calls30d)
	require.NotNil(t, summary.Last)
	assert.True(t, summary.Last.IsUp)
	assert.Zero(t, summary.FailuresInRow)

	// Summed, they count once.
	f.service.rollUp(t.Context(), f.clock.Now())

	all, err := f.service.Summaries(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, 4, all[check.ID].Calls24h)
}

func TestRun_FailingBeforeDown(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	broken := newSite(t)
	broken.status.Store(http.StatusInternalServerError)

	// The test's clock starts a little before the database's.
	f.clock.advance(2 * time.Second)

	check, err := f.service.CreateCheck(t.Context(), Params{
		GroupID: f.group, Name: "Site", Kind: KindHTTP, URL: broken.server.URL, FailuresToDown: 3, IsEnabled: true,
	}, nil)
	require.NoError(t, err)

	awaitCalls(t, broken, 1)
	f.clock.advance(20 * time.Second)
	awaitCalls(t, broken, 2)

	// Not down yet, but failing, and the dashboard can say how often.
	require.Eventually(t, func() bool {
		summaries, err := f.service.Summaries(t.Context(), &check.ID)
		require.NoError(t, err)

		return summaries[check.ID].FailuresInRow == 2
	}, 5*time.Second, 5*time.Millisecond)

	failing := f.state(t, check.ID)
	assert.Empty(t, failing.State)
	require.NotNil(t, failing.LastError)

	summaries, err := f.service.Summaries(t.Context(), &check.ID)
	require.NoError(t, err)
	require.NotNil(t, summaries[check.ID].Last)
	assert.False(t, summaries[check.ID].Last.IsUp)
	assert.False(t, failing.IsStale(summaries[check.ID].Last, f.clock.Now()))
	assert.True(t, failing.IsStale(summaries[check.ID].Last, f.clock.Now().Add(4*time.Minute)), "not called for three intervals and more")
}

func TestUpdateCheck_StaleFormAndRename(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	target := newSite(t)

	params := Params{GroupID: f.group, Name: "Site", Kind: KindHTTP, URL: target.server.URL, IsEnabled: true}

	check, err := f.service.CreateCheck(t.Context(), params, nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return f.state(t, check.ID).State == StateUp }, 5*time.Second, 5*time.Millisecond)

	up := f.state(t, check.ID)

	// A new name keeps what the check found.
	params.Name = "Shop"
	renamed, err := f.service.UpdateCheck(t.Context(), check.ID, params, up.UpdatedAt)
	require.NoError(t, err)
	assert.Equal(t, "Shop", renamed.Name)
	assert.Equal(t, StateUp, renamed.State)
	assert.Equal(t, up.StateSince, renamed.StateSince)

	// A form opened before that change is refused: it would undo it.
	params.Name = "Site again"
	_, err = f.service.UpdateCheck(t.Context(), check.ID, params, up.UpdatedAt)
	require.ErrorIs(t, err, ErrChanged)
	assert.Equal(t, "Shop", f.state(t, check.ID).Name)

	_, err = f.service.UpdateCheck(t.Context(), uuid.New(), params, up.UpdatedAt)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestRun_ChangedCheckStartsAgain(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	broken := newSite(t)
	broken.status.Store(http.StatusInternalServerError)

	params := Params{
		GroupID: f.group, Name: "Site", Kind: KindHTTP, URL: broken.server.URL, FailuresToDown: 1, IsEnabled: true,
	}

	check, err := f.service.CreateCheck(t.Context(), params, nil)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return f.state(t, check.ID).State == StateDown }, 5*time.Second, 5*time.Millisecond)

	// Pointed at a site that works, the check forgets it was down, ends
	// its outage, and is called again at once.
	working := newSite(t)
	params.URL = working.server.URL

	updated, err := f.service.UpdateCheck(t.Context(), check.ID, params, f.state(t, check.ID).UpdatedAt)
	require.NoError(t, err)
	assert.Empty(t, updated.State)

	outages, err := f.service.Outages(t.Context(), check.ID)
	require.NoError(t, err)
	require.Len(t, outages, 1)
	assert.NotNil(t, outages[0].EndedAt)

	awaitCalls(t, working, 1)
	require.Eventually(t, func() bool { return f.state(t, check.ID).State == StateUp }, 5*time.Second, 5*time.Millisecond)

	// Turned off, it is not called anymore.
	params.IsEnabled = false
	_, err = f.service.UpdateCheck(t.Context(), check.ID, params, f.state(t, check.ID).UpdatedAt)
	require.NoError(t, err)

	calls := working.calls.Load()

	f.clock.advance(time.Hour)

	select {
	case <-f.service.Rounds():
	case <-time.After(time.Second):
	}

	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, calls, working.calls.Load())
}

func TestRun_RollUpAndPrune(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	target := newSite(t)

	check, err := f.service.CreateCheck(t.Context(), Params{
		GroupID: f.group, Name: "Site", Kind: KindHTTP, URL: target.server.URL, IsEnabled: true,
	}, nil)
	require.NoError(t, err)

	awaitCalls(t, target, 1)
	require.Eventually(t, func() bool { return f.state(t, check.ID).State == StateUp }, 5*time.Second, 5*time.Millisecond)

	f.service.rollUp(t.Context(), f.clock.Now())

	hours, err := f.service.History(t.Context(), check.ID, PeriodMonth)
	require.NoError(t, err)
	require.Len(t, hours, 1)
	assert.InDelta(t, 100, hours[0].UptimePct, 0.01)
	assert.NotNil(t, hours[0].ResponseTime)

	f.service.prune(t.Context(), f.clock.Now().Add(400*24*time.Hour))

	results, err := f.service.History(t.Context(), check.ID, PeriodDay)
	require.NoError(t, err)
	assert.Empty(t, results)

	hours, err = f.service.History(t.Context(), check.ID, PeriodMonth)
	require.NoError(t, err)
	assert.Empty(t, hours)
}
