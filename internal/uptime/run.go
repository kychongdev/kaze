package uptime

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

const (
	// parallel is how many calls run at the same time.
	parallel = 8
	// defaultRetryDelay is how soon a check that failed, but is not down
	// yet, is tried again. With the default interval of a minute and two
	// failures, a site that stops is down within about 80 seconds.
	defaultRetryDelay = 20 * time.Second
	// reloadInterval is how often the checks are read again, besides when
	// Kaze changes them itself.
	reloadInterval = 30 * time.Second
	// rollUpInterval is how often the hourly sums are brought up to date.
	rollUpInterval = 5 * time.Minute
	// pruneInterval is how often old results are deleted.
	pruneInterval = time.Hour
	// resultRetention, hourRetention and outageRetention are how long
	// calls, hourly sums and ended outages are kept.
	resultRetention = 30 * 24 * time.Hour
	hourRetention   = 365 * 24 * time.Hour
	outageRetention = 365 * 24 * time.Hour
	// maxErrorLength keeps a stored error to a sane size.
	maxErrorLength = 500
)

// slot is what Run knows of one check.
type slot struct {
	check Check
	next  time.Time
	// failures counts the failures in a row.
	failures  int
	isRunning bool
	// isGone marks a check that was deleted or turned off while it was
	// called. Its slot goes when the call ends.
	isGone bool
}

// finished is a call that is over.
type finished struct {
	check Check
	found outcome
}

// Run calls the checks when they are due, until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	r := &runner{slots: map[uuid.UUID]*slot{}, results: make(chan finished)}
	defer r.calls.Wait()

	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()

	for {
		now := s.now()

		s.chores(ctx, r, now)
		s.startDue(ctx, r, now)
		s.markRound()

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.reload:
			r.lastLoad = time.Time{}
		case done := <-r.results:
			r.running--

			s.finish(ctx, r.slots, done)
		}
	}
}

// runner is what Run keeps between rounds.
type runner struct {
	slots   map[uuid.UUID]*slot
	results chan finished
	calls   sync.WaitGroup
	// running counts the calls under way.
	running int

	lastLoad, lastRollUp, lastPrune time.Time
}

// chores reads the checks again, sums the hours and deletes old results,
// each when it is time.
func (s *Service) chores(ctx context.Context, r *runner, now time.Time) {
	if now.Sub(r.lastLoad) >= reloadInterval {
		r.lastLoad = now
		s.load(ctx, r.slots, now)
	}

	if now.Sub(r.lastRollUp) >= rollUpInterval {
		r.lastRollUp = now
		s.rollUp(ctx, now)
	}

	if now.Sub(r.lastPrune) >= pruneInterval {
		r.lastPrune = now
		s.prune(ctx, now)
	}
}

// startDue starts the calls that are due, at most parallel at a time,
// the one waiting longest first. A call that starts more than an interval
// late is logged: the calls cannot keep up.
func (s *Service) startDue(ctx context.Context, r *runner, now time.Time) {
	if r.running >= parallel {
		return
	}

	due := make([]*slot, 0, len(r.slots))

	for _, current := range r.slots {
		if !current.isRunning && !now.Before(current.next) {
			due = append(due, current)
		}
	}

	slices.SortFunc(due, func(a, b *slot) int { return a.next.Compare(b.next) })

	for _, current := range due {
		if r.running >= parallel {
			return
		}

		if late := now.Sub(current.next); late > current.check.Interval {
			s.logger.WarnContext(ctx, "an uptime check starts late: too many calls are slow",
				slog.String("check_id", current.check.ID.String()),
				slog.Duration("late", late.Round(time.Second)),
			)
		}

		current.isRunning = true
		r.running++

		check := current.check

		r.calls.Go(func() {
			found := s.probe(ctx, check)

			select {
			case r.results <- finished{check: check, found: found}:
			case <-ctx.Done():
			}
		})
	}
}

// Rounds returns a channel that is closed after the next round of Run, for
// tests.
func (s *Service) Rounds() <-chan struct{} {
	s.roundsMu.Lock()
	defer s.roundsMu.Unlock()

	return s.rounds
}

func (s *Service) markRound() {
	s.roundsMu.Lock()
	defer s.roundsMu.Unlock()

	close(s.rounds)
	s.rounds = make(chan struct{})
}

// load reads the checks that run. A check that was changed starts again
// from nothing, and is called at once.
func (s *Service) load(ctx context.Context, slots map[uuid.UUID]*slot, now time.Time) {
	rows, err := s.queries.ListEnabledUptimeChecks(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "listing uptime checks failed", slog.Any("error", err))
		}

		return
	}

	seen := make(map[uuid.UUID]bool, len(rows))

	for _, row := range rows {
		check := toCheck(row)
		seen[check.ID] = true

		current := slots[check.ID]
		if current != nil {
			current.isGone = false
		}

		if current != nil && current.check.UpdatedAt.Equal(check.UpdatedAt) {
			continue
		}

		if current != nil && current.isRunning {
			// The call that runs is about the old settings; its result is
			// dropped when it ends, and the slot is made again then.
			current.check = check

			continue
		}

		slots[check.ID] = &slot{check: check, next: now}
	}

	for id, current := range slots {
		switch {
		case seen[id]:
		case current.isRunning:
			current.isGone = true
		default:
			delete(slots, id)
		}
	}
}

// finish records what a call found and says when the check runs next.
func (s *Service) finish(ctx context.Context, slots map[uuid.UUID]*slot, done finished) {
	current := slots[done.check.ID]
	if current == nil {
		return
	}

	current.isRunning = false

	if current.isGone {
		delete(slots, done.check.ID)

		return
	}

	if !current.check.UpdatedAt.Equal(done.check.UpdatedAt) {
		// The check changed while it was called.
		current.failures = 0
		current.next = s.now()

		return
	}

	check := current.check
	found := done.found

	if found.isUp {
		current.failures = 0
	} else {
		current.failures++
	}

	state := check.State

	switch {
	case found.isUp:
		state = StateUp
	case current.failures >= check.FailuresToDown:
		state = StateDown
	}

	s.record(ctx, check, found, state)

	current.check.State = state
	current.next = found.at.Add(check.Interval)

	// A failure that has not made the check down yet is tried again soon,
	// so that a site that stops is known to be down quickly.
	if !found.isUp && state != StateDown {
		current.next = found.at.Add(min(s.retryDelay, check.Interval))
	}
}

// record writes what a call found.
func (s *Service) record(ctx context.Context, check Check, found outcome, state string) {
	result := store.InsertUptimeResultParams{
		CheckID: check.ID,
		At:      found.at,
		IsUp:    found.isUp,
	}

	if found.hasAnswer {
		result.ResponseMs = new(int32(found.responseTime / time.Millisecond)) // #nosec G115 -- at most the timeout, a minute
	}

	if found.statusCode != 0 {
		result.StatusCode = new(int32(found.statusCode)) // #nosec G115 -- an HTTP status code
	}

	var problem *string
	if !found.isUp {
		problem = new(truncate(found.problem, maxErrorLength))
		result.Error = problem
	}

	if err := s.queries.InsertUptimeResult(ctx, result); err != nil {
		s.logFailure(ctx, "recording an uptime result failed", err)

		return
	}

	updated, err := s.queries.SetUptimeCheckFound(ctx, store.SetUptimeCheckFoundParams{
		ID:            check.ID,
		UpdatedAt:     check.UpdatedAt,
		State:         optional(state),
		At:            &found.at,
		LastError:     problem,
		CertExpiresAt: found.certExpiresAt,
	})
	if err != nil {
		s.logFailure(ctx, "recording the state of an uptime check failed", err)

		return
	}

	// The check changed or was deleted meanwhile: what it found is about
	// the old settings.
	if updated == 0 || state == check.State {
		return
	}

	s.logger.InfoContext(ctx, "uptime check changed state",
		slog.String("check_id", check.ID.String()),
		slog.String("state", state),
	)

	switch state {
	case StateDown:
		err = s.queries.OpenUptimeOutage(ctx, store.OpenUptimeOutageParams{
			ID:        uuid.Must(uuid.NewV7()),
			CheckID:   check.ID,
			StartedAt: found.at,
			Error:     *problem,
		})
	case StateUp:
		err = s.queries.EndUptimeOutage(ctx, store.EndUptimeOutageParams{CheckID: check.ID, EndedAt: &found.at})
	}

	if err != nil {
		s.logFailure(ctx, "recording an uptime outage failed", err)
	}
}

// rollUp brings the hourly sums of this hour and the one before up to date.
func (s *Service) rollUp(ctx context.Context, now time.Time) {
	since := now.UTC().Truncate(time.Hour).Add(-time.Hour)

	if err := s.queries.RollUpUptimeResults(ctx, since); err != nil {
		s.logFailure(ctx, "summing uptime results failed", err)
	}
}

func (s *Service) prune(ctx context.Context, now time.Time) {
	if _, err := s.queries.DeleteOldUptimeResults(ctx, now.Add(-resultRetention)); err != nil {
		s.logFailure(ctx, "deleting old uptime results failed", err)
	}

	if _, err := s.queries.DeleteOldUptimeHours(ctx, now.Add(-hourRetention)); err != nil {
		s.logFailure(ctx, "deleting old uptime sums failed", err)
	}

	if _, err := s.queries.DeleteOldUptimeOutages(ctx, new(now.Add(-outageRetention))); err != nil {
		s.logFailure(ctx, "deleting old uptime outages failed", err)
	}
}

func (s *Service) logFailure(ctx context.Context, message string, err error) {
	if ctx.Err() == nil {
		s.logger.ErrorContext(ctx, message, slog.Any("error", err))
	}
}

func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}

	return string(runes[:limit-1]) + "…"
}
