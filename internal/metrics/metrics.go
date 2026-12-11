// Package metrics takes the host samples agents send, shows them live and
// keeps their history.
//
// An agent sends a sample every 5 seconds. Each one goes to three places:
// the last few minutes of every server are kept in memory for the live
// view and the overview, so those never read the database; anyone who
// watches a server live is sent it at once; and it is written to the
// database in batches.
//
// The database keeps three resolutions: the samples themselves, and the
// average and maximum of each minute and each hour. The rollups are made
// once a minute, and every resolution is dropped after its own retention.
package metrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kychongdev/kaze/internal/clamp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// liveWindow is how much of each server's recent past is kept in
	// memory. A live view starts with it.
	liveWindow = 10 * time.Minute
	// maxLiveSamples caps what is kept per server, whatever the agent's
	// pace.
	maxLiveSamples = 240

	// A sample is believed only within this distance of Kaze's clock. The
	// agent holds samples for 10 minutes while it cannot reach Kaze, so
	// older ones are a clock that is wrong, and so are ones from the
	// future.
	maxSampleAge   = 15 * time.Minute
	maxSampleAhead = time.Minute

	// flushInterval is how often waiting samples are written.
	flushInterval = 5 * time.Second
	// flushSize writes samples early when this many are waiting.
	flushSize = 1000
	// maxQueued caps the samples waiting to be written. While the
	// database is away the oldest are dropped beyond it: about 10 minutes
	// of 50 servers.
	maxQueued = 6000
	// writeTimeout bounds one batch write.
	writeTimeout = 30 * time.Second

	// rollupInterval is how often the rollups are made.
	rollupInterval = time.Minute
	// minuteRollupWindow is how far back the minute rollup looks each
	// time: as far as late samples can come from, and a little more.
	minuteRollupWindow = maxSampleAge + 5*time.Minute

	// defaultMinGap is the least time between two samples of one server
	// that are kept. Agents measure every 5 seconds; whatever comes faster
	// is an agent that is broken or was broken into, and would fill the
	// database and push the samples of other servers out of the queue.
	defaultMinGap = time.Second

	// clockNoteAge is how long a server is said to have a wrong clock after
	// its last sample that showed it.
	clockNoteAge = time.Minute

	// subscriberBuffer is how many samples a slow live viewer may fall
	// behind before it misses some.
	subscriberBuffer = 16
)

// Sample is what an agent measured on its server at one moment.
type Sample = tunnel.MetricsSample

// Retention is how long each resolution is kept.
type Retention struct {
	Raw     time.Duration
	Minutes time.Duration
	Hours   time.Duration
}

// Service is the metrics of every server. Create one with New and run its
// background work with Run. It is safe for use by several goroutines.
type Service struct {
	pool      *pgxpool.Pool
	queries   *store.Queries
	logger    *slog.Logger
	retention Retention
	now       func() time.Time

	mu sync.Mutex
	// recent holds each server's samples of the last liveWindow, oldest
	// first.
	recent map[uuid.UUID][]Sample
	// received holds when Kaze took each server's newest sample, by its own
	// clock: the sample's time is the agent's, which may be off.
	received map[uuid.UUID]time.Time
	// watchers holds the live viewers of each server.
	watchers map[uuid.UUID]map[*watcher]struct{}
	// clocks holds the servers whose samples were skipped for their time.
	clocks map[uuid.UUID]clockNote
	// minGap is the least time between two kept samples of one server.
	minGap time.Duration

	lateMu sync.Mutex
	// lateFrom is the time of the oldest sample written since the last
	// rollup that was already older than maxSampleAge when it was written,
	// after waiting in the queue while the database was away. The next
	// rollup reaches back to it. Zero when there is none.
	lateFrom time.Time

	queueMu sync.Mutex
	// queue holds the samples not written yet, oldest first.
	queue []queued
	// isFull gets a value when the queue reaches flushSize.
	isFull chan struct{}
}

type queued struct {
	serverID uuid.UUID
	sample   Sample
}

type watcher struct {
	samples chan Sample
}

// clockNote says how far a server's clock was from Kaze's, and when that
// was seen.
type clockNote struct {
	ahead  time.Duration
	seenAt time.Time
}

// Option changes how a Service behaves.
type Option func(*Service)

// WithClock replaces the clock, for tests.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		s.now = now
	}
}

// WithMinGap sets the least time between two kept samples of one server.
// Tests use it with agents that measure many times a second.
func WithMinGap(gap time.Duration) Option {
	return func(s *Service) {
		s.minGap = gap
	}
}

// New returns a Service that keeps history for as long as retention says.
func New(pool *pgxpool.Pool, retention Retention, logger *slog.Logger, opts ...Option) *Service {
	s := &Service{
		pool:      pool,
		queries:   store.New(pool),
		logger:    logger,
		retention: retention,
		now:       time.Now,
		recent:    map[uuid.UUID][]Sample{},
		received:  map[uuid.UUID]time.Time{},
		watchers:  map[uuid.UUID]map[*watcher]struct{}{},
		clocks:    map[uuid.UUID]clockNote{},
		minGap:    defaultMinGap,
		isFull:    make(chan struct{}, 1),
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// Ingest reads the samples an agent sends on its metrics stream until the
// stream ends. It returns nil when the agent ended it, and an error when it
// sent something that is not a sample. Samples whose time is far from
// Kaze's own clock are skipped: they would land in the wrong place of
// every graph.
func (s *Service) Ingest(ctx context.Context, serverID uuid.UUID, stream net.Conn) error {
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()

	reader := tunnel.NewSampleReader(stream)
	hasWarnedOfClock := false

	for {
		sample, err := reader.Read()
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return nil
			}

			return fmt.Errorf("reading samples of server %s: %w", serverID, err)
		}

		now := s.now()

		if sample.At.Before(now.Add(-maxSampleAge)) || sample.At.After(now.Add(maxSampleAhead)) {
			if !hasWarnedOfClock {
				s.logger.WarnContext(ctx, "skipping samples: the server's clock is not Kaze's",
					slog.String("server_id", serverID.String()),
					slog.Duration("ahead_by", sample.At.Sub(now).Round(time.Second)),
				)

				hasWarnedOfClock = true
			}

			s.noteClock(serverID, sample.At.Sub(now), now)

			continue
		}

		s.add(serverID, sample)
	}
}

// noteClock remembers that a server's clock is off, for ClockAhead.
func (s *Service) noteClock(serverID uuid.UUID, ahead time.Duration, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.clocks[serverID] = clockNote{ahead: ahead, seenAt: now}
}

// ClockAhead reports how far a server's clock is ahead of Kaze's (negative
// when it is behind), when its newest samples were skipped for that. Such a
// server has no metrics until its clock is set right.
func (s *Service) ClockAhead(serverID uuid.UUID) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	note, hasNote := s.clocks[serverID]
	if !hasNote || s.now().Sub(note.seenAt) > clockNoteAge {
		return 0, false
	}

	return note.ahead, true
}

// add keeps a sample in memory, passes it to the live viewers and queues it
// for writing. A sample not newer than the last one is one the agent sent
// again, and one that follows the last too closely is from an agent that
// sends too much; both are dropped.
func (s *Service) add(serverID uuid.UUID, sample Sample) {
	s.mu.Lock()

	// A sample that is taken means the clock is fine again.
	delete(s.clocks, serverID)

	recent := s.recent[serverID]
	if len(recent) > 0 {
		gap := sample.At.Sub(recent[len(recent)-1].At)
		if gap <= 0 || gap < s.minGap {
			s.mu.Unlock()

			return
		}
	}

	recent = append(recent, sample)

	start := 0
	for start < len(recent) && (len(recent)-start > maxLiveSamples || recent[start].At.Before(sample.At.Add(-liveWindow))) {
		start++
	}

	s.recent[serverID] = slices.Clone(recent[start:])
	s.received[serverID] = s.now()

	for viewer := range s.watchers[serverID] {
		select {
		case viewer.samples <- sample:
		default:
			// A viewer that does not keep up misses a point of its graph,
			// and nobody else waits for it.
		}
	}

	s.mu.Unlock()

	s.enqueue(queued{serverID: serverID, sample: sample})
}

// Latest returns the newest sample of a server, if Kaze has one from the
// last few minutes.
func (s *Service) Latest(serverID uuid.UUID) (Sample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	recent := s.recent[serverID]
	if len(recent) == 0 {
		return Sample{}, false
	}

	return recent[len(recent)-1], true
}

// LatestWithin returns the newest sample of a server if Kaze received it
// no longer than maxAge ago. Samples of a server that stopped sending, or
// whose samples are skipped for its clock, are not used to judge it now.
func (s *Service) LatestWithin(serverID uuid.UUID, maxAge time.Duration) (Sample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	recent := s.recent[serverID]
	if len(recent) == 0 || s.now().Sub(s.received[serverID]) > maxAge {
		return Sample{}, false
	}

	return recent[len(recent)-1], true
}

// Watch returns the samples of a server Kaze holds in memory, oldest first,
// and a channel that gets every newer sample until stop is called. A
// viewer that falls behind misses samples rather than holding others up.
func (s *Service) Watch(serverID uuid.UUID) (recent []Sample, samples <-chan Sample, stop func()) {
	viewer := &watcher{samples: make(chan Sample, subscriberBuffer)}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.watchers[serverID] == nil {
		s.watchers[serverID] = map[*watcher]struct{}{}
	}

	s.watchers[serverID][viewer] = struct{}{}

	stop = func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		delete(s.watchers[serverID], viewer)

		if len(s.watchers[serverID]) == 0 {
			delete(s.watchers, serverID)
		}
	}

	return slices.Clone(s.recent[serverID]), viewer.samples, stop
}

// Forget drops what Kaze holds in memory about a server that was removed.
// Its stored history goes with its database row.
func (s *Service) Forget(serverID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.recent, serverID)
	delete(s.received, serverID)
	delete(s.clocks, serverID)
}

// Run does the background work until ctx is cancelled: it writes queued
// samples, makes the rollups, and creates and drops partitions. When ctx
// ends it writes what is still queued and returns.
func (s *Service) Run(ctx context.Context) {
	flushes := time.NewTicker(flushInterval)
	defer flushes.Stop()

	rollups := time.NewTicker(rollupInterval)
	defer rollups.Stop()

	upkeep := time.NewTicker(maintenanceInterval)
	defer upkeep.Stop()

	for {
		select {
		case <-ctx.Done():
			// The last batch is written on a context of its own: ctx is
			// already over.
			finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
			s.flushLogged(finalCtx)
			cancel()

			return
		case <-flushes.C:
			s.flushLogged(ctx)
		case <-s.isFull:
			s.flushLogged(ctx)
		case <-rollups.C:
			s.flushLogged(ctx)

			if err := s.Rollup(ctx, s.now()); err != nil {
				s.logger.ErrorContext(ctx, "metrics rollup failed", slog.Any("error", err))
			}
		case <-upkeep.C:
			if err := s.Maintain(ctx, s.now()); err != nil {
				s.logger.ErrorContext(ctx, "metrics maintenance failed", slog.Any("error", err))
			}
		}
	}
}

func (s *Service) flushLogged(ctx context.Context) {
	if err := s.Flush(ctx); err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "writing metrics failed; trying again", slog.Any("error", err))
	}
}

// enqueue adds a sample to the queue, dropping the oldest when the queue is
// full.
func (s *Service) enqueue(item queued) {
	s.queueMu.Lock()

	if len(s.queue) >= maxQueued {
		s.queue = slices.Delete(s.queue, 0, len(s.queue)-maxQueued+1)
	}

	s.queue = append(s.queue, item)
	isFull := len(s.queue) >= flushSize
	s.queueMu.Unlock()

	if isFull {
		select {
		case s.isFull <- struct{}{}:
		default:
		}
	}
}

// Flush writes every queued sample now. On failure the samples are queued
// again, in front of newer ones, for the next try.
func (s *Service) Flush(ctx context.Context) error {
	s.queueMu.Lock()
	batch := s.queue
	s.queue = nil
	s.queueMu.Unlock()

	if len(batch) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()

	err := s.writeWhatCanBeWritten(ctx, batch)
	if err == nil {
		return nil
	}

	s.queueMu.Lock()
	s.queue = append(batch, s.queue...)

	if len(s.queue) > maxQueued {
		s.queue = slices.Delete(s.queue, 0, len(s.queue)-maxQueued)
	}

	s.queueMu.Unlock()

	return err
}

// writeWhatCanBeWritten stores a batch. When the database refuses the data
// itself, the batch is halved until the sample at fault is found; that one
// is dropped and the rest is written. Without this a single sample the
// database cannot hold would fail every write that includes it, for every
// server, until it fell out of the queue.
//
// Any other failure (the database is away) is returned with nothing
// dropped, so the caller tries the whole batch again.
func (s *Service) writeWhatCanBeWritten(ctx context.Context, batch []queued) error {
	err := s.write(ctx, batch)
	if err == nil || !isRefusedData(err) {
		return err
	}

	if len(batch) == 1 {
		s.logger.WarnContext(ctx, "dropped a sample the database refuses",
			slog.String("server_id", batch[0].serverID.String()), slog.Any("error", err))

		return nil
	}

	half := len(batch) / 2

	if err := s.writeWhatCanBeWritten(ctx, batch[:half]); err != nil {
		return err
	}

	return s.writeWhatCanBeWritten(ctx, batch[half:])
}

// isRefusedData reports whether the database turned the rows themselves
// down: a value it cannot store or a rule of the table. Trying again
// cannot help then.
func isRefusedData(err error) bool {
	refused, isPostgres := errors.AsType[*pgconn.PgError](err)
	if !isPostgres {
		return false
	}

	// Classes 22 (data exception) and 23 (integrity constraint violation).
	return strings.HasPrefix(refused.Code, "22") || strings.HasPrefix(refused.Code, "23")
}

// write stores a batch in one transaction: all of it or none.
func (s *Service) write(ctx context.Context, batch []queued) error {
	var (
		host  store.InsertHostSamplesParams
		disks store.InsertDiskSamplesParams
		nets  store.InsertNetSamplesParams
	)

	for _, item := range batch {
		sample := item.sample
		at := sample.At.UTC()

		host.ServerIds = append(host.ServerIds, item.serverID)
		host.Ats = append(host.Ats, at)
		host.CpuPcts = append(host.CpuPcts, float32(sample.CPUPercent))
		host.Load1s = append(host.Load1s, float32(sample.Load1))
		host.Load5s = append(host.Load5s, float32(sample.Load5))
		host.Load15s = append(host.Load15s, float32(sample.Load15))
		host.MemUseds = append(host.MemUseds, toInt64(sample.MemUsed))
		host.MemTotals = append(host.MemTotals, toInt64(sample.MemTotal))
		host.SwapUseds = append(host.SwapUseds, toInt64(sample.SwapUsed))
		host.SwapTotals = append(host.SwapTotals, toInt64(sample.SwapTotal))

		for _, disk := range sample.Disks {
			disks.ServerIds = append(disks.ServerIds, item.serverID)
			disks.Ats = append(disks.Ats, at)
			disks.Mounts = append(disks.Mounts, disk.Mount)
			disks.Useds = append(disks.Useds, toInt64(disk.Used))
			disks.Totals = append(disks.Totals, toInt64(disk.Total))
		}

		for _, iface := range sample.Nets {
			nets.ServerIds = append(nets.ServerIds, item.serverID)
			nets.Ats = append(nets.Ats, at)
			nets.Ifaces = append(nets.Ifaces, iface.Iface)
			nets.RxBpss = append(nets.RxBpss, toInt64(iface.RxBps))
			nets.TxBpss = append(nets.TxBpss, toInt64(iface.TxBps))
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting metrics write: %w", err)
	}

	// Rollback after Commit does nothing.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	queries := s.queries.WithTx(tx)

	if err := queries.InsertHostSamples(ctx, host); err != nil {
		return fmt.Errorf("writing host samples: %w", err)
	}

	if err := queries.InsertDiskSamples(ctx, disks); err != nil {
		return fmt.Errorf("writing disk samples: %w", err)
	}

	if err := queries.InsertNetSamples(ctx, nets); err != nil {
		return fmt.Errorf("writing network samples: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing metrics: %w", err)
	}

	s.noteLate(oldestAt(batch))

	return nil
}

// oldestAt returns the time of the oldest sample in batch.
func oldestAt(batch []queued) time.Time {
	var oldest time.Time

	for _, item := range batch {
		if at := item.sample.At.UTC(); oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}

	return oldest
}

// noteLate remembers a sample that was written too late for the usual
// rollup window: one older than any sample an agent may still send. The
// margin up to minuteRollupWindow covers the minute until the next rollup.
func (s *Service) noteLate(at time.Time) {
	if at.IsZero() || !at.Before(s.now().Add(-maxSampleAge)) {
		return
	}

	s.lateMu.Lock()
	defer s.lateMu.Unlock()

	if s.lateFrom.IsZero() || at.Before(s.lateFrom) {
		s.lateFrom = at
	}
}

// takeLate returns lateFrom and forgets it. A rollup that fails gives it
// back with noteLate.
func (s *Service) takeLate() time.Time {
	s.lateMu.Lock()
	defer s.lateMu.Unlock()

	late := s.lateFrom
	s.lateFrom = time.Time{}

	return late
}

// toInt64 converts a count the protocol already capped at the largest
// bigint.
func toInt64(value uint64) int64 {
	return clamp.Int64FromUint(value)
}

// Rollup makes the minute and hour rollups of the recent past again, with
// the samples that have arrived since the last time. After samples were
// written late, it reaches back far enough to take them in too.
func (s *Service) Rollup(ctx context.Context, now time.Time) error {
	now = now.UTC()
	late := s.takeLate()

	err := s.rollup(ctx, now, late)
	if err != nil {
		s.noteLate(late)
	}

	return err
}

func (s *Service) rollup(ctx context.Context, now, late time.Time) error {
	from := now.Add(-minuteRollupWindow)
	if !late.IsZero() && late.Before(from) {
		// Not further back than raw samples are kept: before that there
		// is nothing left to make minutes from.
		from = maxTime(late, now.Add(-s.retention.Raw))
	}

	// Up to the end of the current minute and hour: the periods still
	// going on are shown with what they have so far.
	minutes := store.RollupHostMinutesParams{
		FromAt: from.Truncate(time.Minute),
		ToAt:   now.Truncate(time.Minute).Add(time.Minute),
	}

	if err := s.queries.RollupHostMinutes(ctx, minutes); err != nil {
		return fmt.Errorf("rolling up host minutes: %w", err)
	}

	if err := s.queries.RollupDiskMinutes(ctx, store.RollupDiskMinutesParams(minutes)); err != nil {
		return fmt.Errorf("rolling up disk minutes: %w", err)
	}

	if err := s.queries.RollupNetMinutes(ctx, store.RollupNetMinutesParams(minutes)); err != nil {
		return fmt.Errorf("rolling up network minutes: %w", err)
	}

	// The hours are made from the minutes. The hour before is made again
	// too, for the late minutes at its end.
	hours := store.RollupHostHoursParams{
		FromAt: minTime(now.Truncate(time.Hour).Add(-time.Hour), from.Truncate(time.Hour)),
		ToAt:   now.Truncate(time.Hour).Add(time.Hour),
	}

	if err := s.queries.RollupHostHours(ctx, hours); err != nil {
		return fmt.Errorf("rolling up host hours: %w", err)
	}

	if err := s.queries.RollupDiskHours(ctx, store.RollupDiskHoursParams(hours)); err != nil {
		return fmt.Errorf("rolling up disk hours: %w", err)
	}

	if err := s.queries.RollupNetHours(ctx, store.RollupNetHoursParams(hours)); err != nil {
		return fmt.Errorf("rolling up network hours: %w", err)
	}

	return nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}

	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}
