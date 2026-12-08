package agent

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const testSampleInterval = 10 * time.Millisecond

func TestSampler_MeasuresThisMachine(t *testing.T) {
	t.Parallel()

	s := newSampler(t.Context())

	time.Sleep(50 * time.Millisecond)

	sample, err := s.sample(t.Context())
	require.NoError(t, err)

	require.NoError(t, sample.Validate())
	assert.WithinDuration(t, time.Now(), sample.At, time.Minute)
	assert.Positive(t, sample.MemTotal)
	assert.LessOrEqual(t, sample.MemUsed, sample.MemTotal)
	assert.NotEmpty(t, sample.Disks, "every machine that runs tests has a disk")

	for _, iface := range sample.Nets {
		assert.False(t, isSkippedIface(iface.Iface), iface.Iface)
	}
}

func TestBusyPercent(t *testing.T) {
	t.Parallel()

	before := cpu.TimesStat{User: 100, System: 50, Idle: 800, Iowait: 50}

	tests := []struct {
		name  string
		after cpu.TimesStat
		want  float64
	}{
		{name: "a quarter busy", after: cpu.TimesStat{User: 120, System: 55, Idle: 870, Iowait: 55}, want: 25},
		{name: "idle", after: cpu.TimesStat{User: 100, System: 50, Idle: 900, Iowait: 50}, want: 0},
		{name: "fully busy", after: cpu.TimesStat{User: 200, System: 50, Idle: 800, Iowait: 50}, want: 100},
		{name: "no time passed", after: before, want: 0},
		{name: "counters went back", after: cpu.TimesStat{}, want: 0},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assert.InDelta(t, test.want, busyPercent(before, test.after), 0.01)
		})
	}
}

func TestRate(t *testing.T) {
	t.Parallel()

	assert.Equal(t, uint64(200), rate(1000, 2000, 5))
	assert.Equal(t, uint64(0), rate(2000, 1000, 5), "a reset counter has no rate")
	assert.Equal(t, uint64(0), rate(1000, 2000, 0))
}

func TestIsSkippedIface(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"lo", "lo0", "veth12ab", "docker0", "br-0a1b2c", ""} {
		assert.True(t, isSkippedIface(name), name)
	}

	for _, name := range []string{"eth0", "ens3", "en0", "wg0", "bond0"} {
		assert.False(t, isSkippedIface(name), name)
	}
}

func sampleAt(at time.Time) tunnel.MetricsSample {
	return tunnel.MetricsSample{At: at, MemTotal: 100}
}

func TestSampleBuffer(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	buffer := newSampleBuffer(3)

	for i := range 5 {
		buffer.push(sampleAt(start.Add(time.Duration(i) * time.Second)))
	}

	pending := buffer.pending()
	require.Len(t, pending, 3, "a full buffer drops the oldest")
	assert.Equal(t, start.Add(2*time.Second), pending[0].At)

	buffer.remove(start.Add(3 * time.Second))

	pending = buffer.pending()
	require.Len(t, pending, 1)
	assert.Equal(t, start.Add(4*time.Second), pending[0].At)
}

// fakeMeasure hands out samples one second apart, so a test can tell
// which ones arrived. It counts how many it handed out.
type fakeMeasure struct {
	next  atomic.Int64
	start time.Time
}

func (f *fakeMeasure) measure(context.Context) (tunnel.MetricsSample, error) {
	n := f.next.Add(1)

	return sampleAt(f.start.Add(time.Duration(n) * time.Second)), nil
}

// runMetricsAgent runs an agent that measures with fake every few
// milliseconds.
func runMetricsAgent(t *testing.T, kaze *fakeKaze, fake *fakeMeasure) *syncBuffer {
	t.Helper()

	logs := &syncBuffer{}

	runner, err := New(
		Config{ServerURL: kaze.server.URL, ServerID: uuid.New(), Credential: testCredential, DockerHost: fakeDaemon(t, "")},
		testVersion,
		slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		WithBackoff(testMinBackoff, testMaxBackoff),
		WithSampleInterval(testSampleInterval),
	)
	require.NoError(t, err)

	runner.measureHook = fake.measure

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))

	var running sync.WaitGroup

	running.Go(func() { _ = runner.Run(ctx) })

	t.Cleanup(func() {
		cancel()
		running.Wait()
	})

	return logs
}

// serveMetrics accepts the metrics stream on the session and passes on
// every sample that arrives.
func serveMetrics(t *testing.T, session *tunnel.Session) <-chan tunnel.MetricsSample {
	t.Helper()

	samples := make(chan tunnel.MetricsSample, 1024)

	go func() {
		_ = session.Serve(t.Context(), func(_ context.Context, stream *tunnel.Incoming) {
			if stream.Type != tunnel.StreamMetrics {
				_ = stream.Refuse("not in this test")

				return
			}

			conn, err := stream.Accept()
			if err != nil {
				return
			}

			reader := tunnel.NewSampleReader(conn)

			for {
				sample, err := reader.Read()
				if err != nil {
					return
				}

				samples <- sample
			}
		})
	}()

	return samples
}

func nextSample(t *testing.T, samples <-chan tunnel.MetricsSample) tunnel.MetricsSample {
	t.Helper()

	select {
	case sample := <-samples:
		return sample
	case <-time.After(waitFor):
		require.FailNow(t, "no sample arrived")

		return tunnel.MetricsSample{}
	}
}

func TestAgent_SendsSamples(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	fake := &fakeMeasure{start: time.Now().UTC()}
	runMetricsAgent(t, kaze, fake)

	samples := serveMetrics(t, kaze.nextSession())

	previous := nextSample(t, samples)

	for range 5 {
		sample := nextSample(t, samples)
		assert.Equal(t, time.Second, sample.At.Sub(previous.At), "every sample arrives once, in order")

		previous = sample
	}
}

func TestAgent_SendsWhatItMeasuredWhileAway(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	kaze.answerWith(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	fake := &fakeMeasure{start: time.Now().UTC()}
	runMetricsAgent(t, kaze, fake)

	require.Eventually(t, func() bool { return fake.next.Load() >= 20 }, waitFor, testSampleInterval)

	kaze.refuse.Store(nil)

	samples := serveMetrics(t, kaze.nextSession())

	first := nextSample(t, samples)
	assert.Equal(t, fake.start.Add(time.Second), first.At, "the first sample measured is the first sent")
}

func TestAgent_StopsSendingWhenKazeTakesNoMetrics(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	logs := runMetricsAgent(t, kaze, &fakeMeasure{start: time.Now().UTC()})

	session := kaze.nextSession()

	var opened atomic.Int64

	go func() {
		_ = session.Serve(t.Context(), func(_ context.Context, stream *tunnel.Incoming) {
			opened.Add(1)

			_ = stream.Refuse("Kaze does not accept metrics streams from agents.")
		})
	}()

	require.Eventually(t, func() bool {
		return opened.Load() == 1 && strings.Contains(logs.String(), "kaze does not take metrics from this agent")
	}, waitFor, testSampleInterval)

	// The agent does not try again on the same connection, and its other
	// streams keep working.
	time.Sleep(20 * testSampleInterval)
	assert.Equal(t, int64(1), opened.Load())
	assert.False(t, session.IsClosed())
}

func TestAgent_ReconnectsAtOnceWhileWaitingToRetryMetrics(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	logs := runMetricsAgent(t, kaze, &fakeMeasure{start: time.Now().UTC()})

	session := kaze.nextSession()

	// Kaze takes the metrics stream and ends it at once, as it does when a
	// sample is not one. The agent then waits half a minute before it
	// opens the stream again.
	go func() {
		_ = session.Serve(t.Context(), func(_ context.Context, stream *tunnel.Incoming) {
			if conn, err := stream.Accept(); err == nil {
				_ = conn.Close()
			}
		})
	}()

	require.Eventually(t, func() bool {
		return strings.Contains(logs.String(), "the metrics stream broke")
	}, waitFor, testSampleInterval)

	// The connection is lost during that wait. The wait must not hold the
	// agent back from connecting again.
	lost := time.Now()

	require.NoError(t, session.Close())
	kaze.nextSession()

	assert.Less(t, time.Since(lost), metricsRetry/3, "the agent waited out its metrics retry before reconnecting")
}
