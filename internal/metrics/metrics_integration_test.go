//go:build integration

package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/testdb"
	"github.com/kychongdev/kaze/internal/tunnel"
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

type fixture struct {
	pool    *pgxpool.Pool
	service *Service
	server  uuid.UUID
}

// newFixture returns a Service on its own database at testNow, with its
// partitions in place and one server.
func newFixture(t *testing.T) *fixture {
	t.Helper()

	pool := database.NewPool(t)
	service := New(pool, testRetention, slog.New(slog.DiscardHandler), WithClock(func() time.Time { return testNow }))

	require.NoError(t, service.Maintain(t.Context(), testNow))

	return &fixture{pool: pool, service: service, server: createServer(t, pool)}
}

func createServer(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()

	queries := store.New(pool)

	group, err := queries.CreateGroup(t.Context(), store.CreateGroupParams{ID: uuid.New(), Name: "g-" + uuid.NewString()})
	require.NoError(t, err)

	server, err := queries.CreateServer(t.Context(), store.CreateServerParams{
		ID: uuid.New(), GroupID: group.ID, Name: "s-" + uuid.NewString(),
	})
	require.NoError(t, err)

	return server.ID
}

func (f *fixture) count(t *testing.T, table string) int {
	t.Helper()

	var rows int
	require.NoError(t, f.pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&rows))

	return rows
}

func TestFlush_WritesSamples(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	first := sampleAt(testNow.Add(-10*time.Second), 10)
	second := sampleAt(testNow.Add(-5*time.Second), 20)
	second.Disks = append(second.Disks, tunnel.DiskSample{Mount: "/data", Used: 1, Total: 2})

	f.service.add(f.server, first)
	f.service.add(f.server, second)
	// A server removed while its samples waited: they are dropped and the
	// rest of the batch is written.
	f.service.add(uuid.New(), sampleAt(testNow, 1))

	require.NoError(t, f.service.Flush(t.Context()))
	require.NoError(t, f.service.Flush(t.Context()), "an empty queue is fine")

	assert.Equal(t, 2, f.count(t, "metric_host"))
	assert.Equal(t, 3, f.count(t, "metric_disk"))
	assert.Equal(t, 2, f.count(t, "metric_net"))

	// The same samples written again are stored once.
	f.service.enqueue(queued{serverID: f.server, sample: first})
	require.NoError(t, f.service.Flush(t.Context()))
	assert.Equal(t, 2, f.count(t, "metric_host"))

	history, err := f.service.History(t.Context(), f.server, testNow.Add(-time.Hour), testNow.Add(time.Second))
	require.NoError(t, err)

	assert.Equal(t, ResolutionRaw, history.Resolution)
	require.Len(t, history.Host, 2)
	assert.True(t, first.At.Equal(history.Host[0].At))
	assert.InDelta(t, 20.0, history.Host[1].CPUPercent, 0.001)
	assert.InDelta(t, 20.0, history.Host[1].CPUMax, 0.001, "a raw point is its own maximum")
	assert.Equal(t, int64(4<<30), history.Host[1].MemTotal)

	require.Len(t, history.Disks, 2)
	assert.Equal(t, "/", history.Disks[0].Mount)
	assert.Len(t, history.Disks[0].Points, 2)
	assert.Equal(t, "/data", history.Disks[1].Mount)
	assert.Len(t, history.Disks[1].Points, 1)

	require.Len(t, history.Nets, 1)
	assert.Equal(t, int64(100), history.Nets[0].Points[0].RxBps)
}

func TestFlush_KeepsSamplesWhenTheDatabaseFails(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.service.add(f.server, sampleAt(testNow, 10))

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	require.Error(t, f.service.Flush(cancelled))

	require.NoError(t, f.service.Flush(t.Context()))
	assert.Equal(t, 1, f.count(t, "metric_host"))
}

func TestRollup_AveragesAndMaximums(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	// Two samples in each of two minutes before testNow.
	minute := testNow.Add(-2 * time.Minute)
	for i, cpu := range []float64{10, 30, 50, 90} {
		sample := sampleAt(minute.Add(time.Duration(i)*30*time.Second), cpu)
		sample.Disks[0].Used = uint64(i+1) << 30
		sample.Nets[0].RxBps = uint64(i+1) * 100
		f.service.add(f.server, sample)
	}

	require.NoError(t, f.service.Flush(t.Context()))
	require.NoError(t, f.service.Rollup(t.Context(), testNow))

	// Making them again changes nothing.
	require.NoError(t, f.service.Rollup(t.Context(), testNow))
	assert.Equal(t, 2, f.count(t, "metric_host_1m"))
	assert.Equal(t, 1, f.count(t, "metric_host_1h"))

	// A day is read from the minutes.
	history, err := f.service.History(t.Context(), f.server, testNow.Add(-24*time.Hour), testNow)
	require.NoError(t, err)

	assert.Equal(t, ResolutionMinute, history.Resolution)
	require.Len(t, history.Host, 2)
	assert.True(t, minute.Equal(history.Host[0].At))
	assert.InDelta(t, 20.0, history.Host[0].CPUPercent, 0.001)
	assert.InDelta(t, 30.0, history.Host[0].CPUMax, 0.001)
	assert.InDelta(t, 70.0, history.Host[1].CPUPercent, 0.001)
	assert.InDelta(t, 90.0, history.Host[1].CPUMax, 0.001)

	require.Len(t, history.Disks, 1)
	assert.Equal(t, int64(3<<29), history.Disks[0].Points[0].Used, "the average of 1 and 2 GiB")
	assert.Equal(t, int64(2<<30), history.Disks[0].Points[0].UsedMax)
	require.Len(t, history.Nets, 1)
	assert.Equal(t, int64(350), history.Nets[0].Points[1].RxBps)
	assert.Equal(t, int64(400), history.Nets[0].Points[1].RxBpsMax)

	// A month is read from the hours, which are made from the minutes.
	history, err = f.service.History(t.Context(), f.server, testNow.Add(-30*24*time.Hour), testNow)
	require.NoError(t, err)

	assert.Equal(t, ResolutionHour, history.Resolution)
	require.Len(t, history.Host, 1)
	assert.True(t, testNow.Truncate(time.Hour).Equal(history.Host[0].At))
	assert.InDelta(t, 45.0, history.Host[0].CPUPercent, 0.001)
	assert.InDelta(t, 90.0, history.Host[0].CPUMax, 0.001)
	require.Len(t, history.Disks, 1)
	require.Len(t, history.Nets, 1)
}

func TestRollup_TakesLateSamples(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	minute := testNow.Add(-5 * time.Minute)

	f.service.add(f.server, sampleAt(minute, 10))
	require.NoError(t, f.service.Flush(t.Context()))
	require.NoError(t, f.service.Rollup(t.Context(), testNow))

	// A sample of the same minute arrives late, as after a lost
	// connection.
	f.service.enqueue(queued{serverID: f.server, sample: sampleAt(minute.Add(30*time.Second), 30)})
	require.NoError(t, f.service.Flush(t.Context()))
	require.NoError(t, f.service.Rollup(t.Context(), testNow.Add(time.Minute)))

	history, err := f.service.History(t.Context(), f.server, testNow.Add(-24*time.Hour), testNow)
	require.NoError(t, err)
	require.Len(t, history.Host, 1)
	assert.InDelta(t, 20.0, history.Host[0].CPUPercent, 0.001)
}

// Samples that waited in the queue while the database was away are written
// long after they were measured. The next rollup must still take them into
// the minute and hour history.
func TestRollup_TakesSamplesWrittenAfterAnOutage(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	measured := testNow.Add(-40 * time.Minute)

	f.service.enqueue(queued{serverID: f.server, sample: sampleAt(measured, 10)})
	f.service.enqueue(queued{serverID: f.server, sample: sampleAt(measured.Add(30*time.Second), 30)})
	require.NoError(t, f.service.Flush(t.Context()))
	require.NoError(t, f.service.Rollup(t.Context(), testNow))

	var minutes, hours int

	require.NoError(t, f.pool.QueryRow(t.Context(),
		"SELECT count(*) FROM metric_host_1m WHERE server_id = $1 AND at = $2",
		f.server, measured.Truncate(time.Minute)).Scan(&minutes))
	require.NoError(t, f.pool.QueryRow(t.Context(),
		"SELECT count(*) FROM metric_host_1h WHERE server_id = $1 AND at = $2",
		f.server, measured.Truncate(time.Hour)).Scan(&hours))

	assert.Equal(t, 1, minutes, "the late minute is in the minute history")
	assert.Equal(t, 1, hours, "and in the hour history")

	// Done once: the next rollup looks back the usual window again.
	assert.True(t, f.service.takeLate().IsZero())
}

func TestMaintain_DropsExpiredData(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	// Data from three weeks ago, in partitions made then.
	past := testNow.Add(-21 * 24 * time.Hour)
	pastService := New(f.pool, testRetention, slog.New(slog.DiscardHandler), WithClock(func() time.Time { return past }))
	require.NoError(t, pastService.Maintain(t.Context(), past))

	pastService.add(f.server, sampleAt(past, 10))
	require.NoError(t, pastService.Flush(t.Context()))
	require.NoError(t, pastService.Rollup(t.Context(), past))

	// And a year and a bit ago, in the hours table.
	_, err := f.pool.Exec(t.Context(),
		`INSERT INTO metric_host_1h SELECT server_id, at - interval '400 days', cpu_pct_avg, cpu_pct_max, load1_avg,
		 load1_max, load5_avg, load15_avg, mem_used_avg, mem_used_max, mem_total, swap_used_avg, swap_used_max,
		 swap_total FROM metric_host_1h`)
	require.NoError(t, err)

	// And from now.
	f.service.add(f.server, sampleAt(testNow, 20))
	require.NoError(t, f.service.Flush(t.Context()))
	require.NoError(t, f.service.Rollup(t.Context(), testNow))

	require.NoError(t, f.service.Maintain(t.Context(), testNow))

	assert.Equal(t, 1, f.count(t, "metric_host"), "raw samples are kept a day")
	assert.Equal(t, 1, f.count(t, "metric_host_1m"), "minutes are kept two weeks")
	assert.Equal(t, 2, f.count(t, "metric_host_1h"), "hours are kept a year")

	var partitions int
	require.NoError(t, f.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM pg_class WHERE relkind = 'r' AND relname LIKE 'metric\_host\_p%'`).Scan(&partitions))
	assert.Equal(t, 3, partitions, "yesterday, today and tomorrow")
}

func TestRemovingAServerRemovesItsMetrics(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	f.service.add(f.server, sampleAt(testNow, 10))
	require.NoError(t, f.service.Flush(t.Context()))
	require.NoError(t, f.service.Rollup(t.Context(), testNow))

	_, err := store.New(f.pool).DeleteServer(t.Context(), f.server)
	require.NoError(t, err)

	for _, table := range []string{"metric_host", "metric_disk", "metric_net", "metric_host_1m", "metric_host_1h"} {
		assert.Zero(t, f.count(t, table), table)
	}
}

func TestRun_WritesWhatIsQueuedWhenItStops(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	ctx, cancel := context.WithCancel(t.Context())

	var running sync.WaitGroup

	running.Go(func() { f.service.Run(ctx) })

	f.service.add(f.server, sampleAt(testNow, 10))

	cancel()
	running.Wait()

	assert.Equal(t, 1, f.count(t, "metric_host"))
}

func TestFlush_DropsOnlyTheSampleTheDatabaseRefuses(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	other := createServer(t, f.pool)

	// A name with a NUL byte cannot be stored. The protocol refuses it
	// now; this is the second lock on the same door, for whatever else the
	// database may refuse one day.
	bad := sampleAt(testNow.Add(-20*time.Second), 10)
	bad.Disks = []tunnel.DiskSample{{Mount: "/da\x00ta", Used: 1, Total: 2}}

	f.service.add(f.server, sampleAt(testNow.Add(-30*time.Second), 1))
	f.service.add(f.server, bad)
	f.service.add(f.server, sampleAt(testNow.Add(-10*time.Second), 3))
	f.service.add(other, sampleAt(testNow.Add(-5*time.Second), 4))

	require.NoError(t, f.service.Flush(t.Context()))

	assert.Equal(t, 3, f.count(t, "metric_host"), "every sample but the refused one")
	assert.Equal(t, 3, f.count(t, "metric_disk"))

	f.service.queueMu.Lock()
	defer f.service.queueMu.Unlock()

	assert.Empty(t, f.service.queue, "the refused sample is not tried again")
}

func TestMaintain_MakesNoPartitionThatIsAlreadyExpired(t *testing.T) {
	t.Parallel()

	pool := database.NewPool(t)
	// Raw samples kept for an hour only: yesterday is long past that.
	short := Retention{Raw: time.Hour, Minutes: 14 * 24 * time.Hour, Hours: 365 * 24 * time.Hour}
	service := New(pool, short, slog.New(slog.DiscardHandler), WithClock(func() time.Time { return testNow }))

	count := func(pattern string) int {
		var partitions int

		require.NoError(t, pool.QueryRow(t.Context(),
			`SELECT count(*) FROM pg_class WHERE relkind = 'r' AND relname LIKE $1`, pattern).Scan(&partitions))

		return partitions
	}

	for range 2 {
		require.NoError(t, service.Maintain(t.Context(), testNow))

		assert.Equal(t, 2, count(`metric\_host\_p%`), "today and tomorrow")
		assert.Equal(t, 3, count(`metric\_host\_1m\_p%`), "minutes are kept longer: yesterday too")
	}
}
