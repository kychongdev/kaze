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
	"sync"
	"time"

	"github.com/google/uuid"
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
	// watchers holds the live viewers of each server.
	watchers map[uuid.UUID]map[*watcher]struct{}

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

// Option changes how a Service behaves.
type Option func(*Service)

// WithClock replaces the clock, for tests.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		s.now = now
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
		watchers:  map[uuid.UUID]map[*watcher]struct{}{},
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

			continue
		}

		s.add(serverID, sample)
	}
}

// add keeps a sample in memory, passes it to the live viewers and queues it
// for writing. A sample not newer than the last one is one the agent sent
// again, and is dropped.
func (s *Service) add(serverID uuid.UUID, sample Sample) {
	s.mu.Lock()

	recent := s.recent[serverID]
	if len(recent) > 0 && !sample.At.After(recent[len(recent)-1].At) {
		s.mu.Unlock()

		return
	}

	recent = append(recent, sample)

	start := 0
	for start < len(recent) && (len(recent)-start > maxLiveSamples || recent[start].At.Before(sample.At.Add(-liveWindow))) {
		start++
	}

	s.recent[serverID] = slices.Clone(recent[start:])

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

	err := s.write(ctx, batch)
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

	return nil
}

// toInt64 converts a count the protocol already capped at the largest
// bigint.
func toInt64(value uint64) int64 {
	return int64(min(value, uint64(1<<63-1))) // #nosec G115 -- capped just here
}

// Rollup makes the minute and hour rollups of the recent past again, with
// the samples that have arrived since the last time.
func (s *Service) Rollup(ctx context.Context, now time.Time) error {
	now = now.UTC()

	// Up to the end of the current minute and hour: the periods still
	// going on are shown with what they have so far.
	minutes := store.RollupHostMinutesParams{
		FromAt: now.Add(-minuteRollupWindow).Truncate(time.Minute),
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
		FromAt: now.Truncate(time.Hour).Add(-time.Hour),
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
