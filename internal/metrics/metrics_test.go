package metrics

import (
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const waitFor = 10 * time.Second

// testNow is the clock of the tests: half past ten on a day in December.
var testNow = time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)

var testRetention = Retention{Raw: 24 * time.Hour, Minutes: 14 * 24 * time.Hour, Hours: 365 * 24 * time.Hour}

// newMemoryService returns a Service with no database, for what happens in
// memory only.
func newMemoryService(now time.Time) *Service {
	return New(nil, testRetention, slog.New(slog.DiscardHandler), WithClock(func() time.Time { return now }))
}

func sampleAt(at time.Time, cpu float64) Sample {
	return Sample{
		At:         at,
		CPUPercent: cpu,
		MemUsed:    1 << 30,
		MemTotal:   4 << 30,
		Disks:      []tunnel.DiskSample{{Mount: "/", Used: 5 << 30, Total: 20 << 30}},
		Nets:       []tunnel.NetSample{{Iface: "eth0", RxBps: 100, TxBps: 50}},
	}
}

// ingest runs Ingest on one end of a pipe and returns the other end and a
// channel with what Ingest returned.
func ingest(t *testing.T, service *Service, serverID uuid.UUID) (agent net.Conn, done <-chan error) {
	t.Helper()

	kazeSide, agentSide := net.Pipe()
	result := make(chan error, 1)

	go func() { result <- service.Ingest(t.Context(), serverID, kazeSide) }()

	t.Cleanup(func() { _ = agentSide.Close() })

	return agentSide, result
}

func send(t *testing.T, conn net.Conn, samples ...Sample) {
	t.Helper()

	for _, sample := range samples {
		require.NoError(t, tunnel.WriteSample(conn, &sample))
	}
}

func finish(t *testing.T, conn net.Conn, done <-chan error) error {
	t.Helper()

	require.NoError(t, conn.Close())

	select {
	case err := <-done:
		return err
	case <-time.After(waitFor):
		require.FailNow(t, "Ingest did not return")

		return nil
	}
}

func TestIngest_KeepsTheNewestSamples(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	serverID := uuid.New()

	_, hasSample := service.Latest(serverID)
	assert.False(t, hasSample)

	conn, done := ingest(t, service, serverID)
	send(t, conn,
		sampleAt(testNow.Add(-10*time.Second), 10),
		sampleAt(testNow.Add(-5*time.Second), 20),
		// Sent again after a lost connection: dropped.
		sampleAt(testNow.Add(-10*time.Second), 99),
	)
	require.NoError(t, finish(t, conn, done), "an agent that ends the stream is no failure")

	latest, hasSample := service.Latest(serverID)
	require.True(t, hasSample)
	assert.InDelta(t, 20.0, latest.CPUPercent, 0.001)

	recent, _, stop := service.Watch(serverID)
	stop()
	assert.Len(t, recent, 2)

	service.queueMu.Lock()
	defer service.queueMu.Unlock()

	assert.Len(t, service.queue, 2, "every new sample is queued for writing")
}

func TestIngest_SkipsSamplesOfAWrongClock(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	serverID := uuid.New()

	conn, done := ingest(t, service, serverID)
	send(t, conn,
		sampleAt(testNow.Add(-time.Hour), 1),
		sampleAt(testNow.Add(10*time.Minute), 2),
		sampleAt(testNow, 3),
	)
	require.NoError(t, finish(t, conn, done))

	recent, _, stop := service.Watch(serverID)
	stop()

	require.Len(t, recent, 1)
	assert.InDelta(t, 3.0, recent[0].CPUPercent, 0.001)
}

func TestIngest_EndsOnWhatIsNotASample(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	conn, done := ingest(t, service, uuid.New())

	_, err := io.WriteString(conn, "{\"cpu_pct\": 500}\n")
	require.NoError(t, err)

	select {
	case err := <-done:
		require.ErrorIs(t, err, tunnel.ErrBadSample)
	case <-time.After(waitFor):
		require.FailNow(t, "Ingest did not return")
	}
}

func TestWatch_GetsEveryNewSample(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	serverID := uuid.New()
	other := uuid.New()

	service.add(serverID, sampleAt(testNow.Add(-time.Minute), 1))

	recent, samples, stop := service.Watch(serverID)
	require.Len(t, recent, 1)

	service.add(other, sampleAt(testNow, 50))
	service.add(serverID, sampleAt(testNow, 2))

	select {
	case sample := <-samples:
		assert.InDelta(t, 2.0, sample.CPUPercent, 0.001, "samples of other servers are not sent")
	case <-time.After(waitFor):
		require.FailNow(t, "no sample arrived")
	}

	stop()

	service.add(serverID, sampleAt(testNow.Add(time.Second), 3))
	assert.Empty(t, samples, "a stopped viewer gets nothing more")

	service.mu.Lock()
	defer service.mu.Unlock()

	assert.Empty(t, service.watchers)
}

func TestWatch_ASlowViewerHoldsNobodyUp(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	serverID := uuid.New()

	_, _, stop := service.Watch(serverID)
	defer stop()

	for i := range subscriberBuffer * 3 {
		service.add(serverID, sampleAt(testNow.Add(time.Duration(i)*time.Second), 1))
	}

	latest, _ := service.Latest(serverID)
	assert.Equal(t, testNow.Add(time.Duration(subscriberBuffer*3-1)*time.Second), latest.At)
}

func TestAdd_KeepsOnlyTheLiveWindow(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	serverID := uuid.New()

	start := testNow.Add(-time.Hour)
	for i := range 1000 {
		service.add(serverID, sampleAt(start.Add(time.Duration(i)*5*time.Second), 1))
	}

	recent, _, stop := service.Watch(serverID)
	stop()

	last := recent[len(recent)-1].At
	assert.LessOrEqual(t, len(recent), maxLiveSamples)
	assert.False(t, recent[0].At.Before(last.Add(-liveWindow)))

	service.Forget(serverID)

	_, hasSample := service.Latest(serverID)
	assert.False(t, hasSample)
	assert.Empty(t, service.received, "nothing is kept about a removed server")
}

func TestEnqueue_DropsTheOldestWhenFull(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	serverID := uuid.New()

	for i := range maxQueued + 10 {
		service.enqueue(queued{serverID: serverID, sample: sampleAt(testNow.Add(time.Duration(i)*time.Second), 1)})
	}

	service.queueMu.Lock()
	defer service.queueMu.Unlock()

	require.Len(t, service.queue, maxQueued)
	assert.Equal(t, testNow.Add(10*time.Second), service.queue[0].sample.At)
	assert.Len(t, service.isFull, 1, "a full queue asks for a write")
}

func TestPickResolution(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)

	tests := []struct {
		name string
		from time.Duration
		to   time.Duration
		want Resolution
	}{
		{name: "the last hour", from: -time.Hour, to: 0, want: ResolutionRaw},
		{name: "two hours", from: -2 * time.Hour, to: 0, want: ResolutionRaw},
		{name: "a day", from: -24 * time.Hour, to: 0, want: ResolutionMinute},
		{name: "an hour two days ago", from: -48 * time.Hour, to: -47 * time.Hour, want: ResolutionMinute},
		{name: "a week", from: -7 * 24 * time.Hour, to: 0, want: ResolutionHour},
		{name: "an hour a month ago", from: -30 * 24 * time.Hour, to: -30*24*time.Hour + time.Hour, want: ResolutionHour},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := service.pickResolution(testNow.Add(test.from), testNow.Add(test.to), testNow)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestHistory_RefusesBadRanges(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)

	for _, span := range [][2]time.Time{
		{testNow, testNow},
		{testNow, testNow.Add(-time.Hour)},
		{testNow.Add(-401 * 24 * time.Hour), testNow},
	} {
		_, err := service.History(t.Context(), uuid.New(), span[0], span[1])
		assert.ErrorIs(t, err, ErrBadRange)
	}
}

func TestAdd_DropsSamplesThatComeTooFast(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	serverID := uuid.New()
	start := testNow.Add(-time.Minute)

	// An agent that was broken into sends a thousand samples a second.
	for step := range 1000 {
		service.add(serverID, sampleAt(start.Add(time.Duration(step)*time.Millisecond), 1))
	}

	// And then one at an honest pace.
	service.add(serverID, sampleAt(start.Add(5*time.Second), 2))

	recent, _, stop := service.Watch(serverID)
	stop()

	require.Len(t, recent, 2, "the first of the burst and the honest one")

	service.queueMu.Lock()
	defer service.queueMu.Unlock()

	assert.Len(t, service.queue, 2, "what is dropped is not written either")
}

func TestClockAhead(t *testing.T) {
	t.Parallel()

	service := newMemoryService(testNow)
	serverID := uuid.New()

	_, isOff := service.ClockAhead(serverID)
	assert.False(t, isOff, "nothing is known about a server that sent nothing")

	conn, done := ingest(t, service, serverID)
	send(t, conn, sampleAt(testNow.Add(10*time.Minute), 1))
	require.NoError(t, finish(t, conn, done))

	ahead, isOff := service.ClockAhead(serverID)
	require.True(t, isOff)
	assert.Equal(t, 10*time.Minute, ahead)

	// A sample that is taken means the clock was set right.
	service.add(serverID, sampleAt(testNow, 2))

	_, isOff = service.ClockAhead(serverID)
	assert.False(t, isOff)

	// A removed server is forgotten.
	service.noteClock(serverID, -time.Hour, testNow)
	service.Forget(serverID)

	_, isOff = service.ClockAhead(serverID)
	assert.False(t, isOff)
}

func TestClockAhead_IsForgottenAfterAWhile(t *testing.T) {
	t.Parallel()

	now := testNow
	service := New(nil, testRetention, slog.New(slog.DiscardHandler), WithClock(func() time.Time { return now }))
	serverID := uuid.New()

	service.noteClock(serverID, -time.Hour, now)

	now = now.Add(clockNoteAge + time.Second)

	_, isOff := service.ClockAhead(serverID)
	assert.False(t, isOff, "an agent that went away says nothing about its clock any more")
}

// A rule is judged only by a sample Kaze received lately, by its own clock:
// not by one from an agent whose samples stopped while it stays connected.
func TestLatestWithin_OnlyRecentlyReceived(t *testing.T) {
	t.Parallel()

	now := testNow
	service := New(nil, testRetention, slog.New(slog.DiscardHandler), WithClock(func() time.Time { return now }))
	serverID := uuid.New()

	_, hasSample := service.LatestWithin(serverID, time.Minute)
	assert.False(t, hasSample, "nothing received yet")

	service.add(serverID, sampleAt(now, 40))

	latest, hasSample := service.LatestWithin(serverID, time.Minute)
	require.True(t, hasSample)
	assert.InDelta(t, 40.0, latest.CPUPercent, 0.001)

	now = now.Add(2 * time.Minute)

	_, hasSample = service.LatestWithin(serverID, time.Minute)
	assert.False(t, hasSample, "two minutes without a sample")

	_, hasSample = service.Latest(serverID)
	assert.True(t, hasSample, "Latest still has it, for views that show its age")
}
