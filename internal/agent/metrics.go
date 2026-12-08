package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	psnet "github.com/shirou/gopsutil/v4/net"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// defaultSampleInterval is how often the agent measures its server.
	defaultSampleInterval = 5 * time.Second
	// bufferedTime is how much the agent keeps while it cannot reach Kaze.
	// It is sent when the connection is back; anything older is lost.
	bufferedTime = 10 * time.Minute
	// metricsRetry is how long the agent waits before opening the metrics
	// stream again after it broke while the tunnel stayed up.
	metricsRetry = 30 * time.Second
)

// File systems that hold no data of the server's own: kernel views,
// memory, images of packages, and network shares, which a hung server
// elsewhere could make slow to measure.
var skippedFileSystems = map[string]bool{
	"autofs": true, "binfmt_misc": true, "bpf": true, "cgroup": true, "cgroup2": true, "cifs": true,
	"configfs": true, "debugfs": true, "devfs": true, "devpts": true, "devtmpfs": true, "fuse.sshfs": true,
	"fusectl": true, "hugetlbfs": true, "mqueue": true, "nfs": true, "nfs4": true, "nsfs": true,
	"overlay": true, "proc": true, "pstore": true, "ramfs": true, "rpc_pipefs": true, "securityfs": true,
	"smb3": true, "smbfs": true, "squashfs": true, "sysfs": true, "tmpfs": true, "tracefs": true,
}

// Interfaces that carry no traffic of the server's own, or only traffic
// counted again on a real interface: loopback, and the bridges and virtual
// ends Docker makes for containers.
var skippedIfacePrefixes = []string{"lo", "veth", "docker", "br-"}

// sampler measures the server. CPU use and network rates are counted
// between two calls, so it keeps the counters of the call before.
type sampler struct {
	previousAt   time.Time
	previousCPU  cpu.TimesStat
	previousNets map[string]psnet.IOCountersStat
}

// newSampler takes the first counters, so the first real sample already
// has rates.
func newSampler(ctx context.Context) *sampler {
	s := &sampler{}

	// A failure here only means the first sample has no rates.
	_, _ = s.sample(ctx)

	return s
}

// sample measures the server now. A part that cannot be measured is left
// out; only a failure of every part is an error.
func (s *sampler) sample(ctx context.Context) (tunnel.MetricsSample, error) {
	now := time.Now()
	elapsed := now.Sub(s.previousAt).Seconds()
	hasPrevious := !s.previousAt.IsZero() && elapsed > 0

	sample := tunnel.MetricsSample{At: now.UTC()}

	var failures []error

	if err := s.sampleCPU(ctx, &sample, hasPrevious); err != nil {
		failures = append(failures, err)
	}

	if average, err := load.AvgWithContext(ctx); err == nil {
		sample.Load1, sample.Load5, sample.Load15 = finite(average.Load1), finite(average.Load5), finite(average.Load15)
	} else {
		failures = append(failures, fmt.Errorf("reading load: %w", err))
	}

	if memory, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		// Used is what programs hold: what the kernel would not give back
		// without taking it from someone. Caches do not count.
		sample.MemTotal = memory.Total
		sample.MemUsed = memory.Total - min(memory.Available, memory.Total)
	} else {
		failures = append(failures, fmt.Errorf("reading memory: %w", err))
	}

	if swap, err := mem.SwapMemoryWithContext(ctx); err == nil {
		sample.SwapUsed, sample.SwapTotal = min(swap.Used, swap.Total), swap.Total
	} else {
		failures = append(failures, fmt.Errorf("reading swap: %w", err))
	}

	disks, err := sampleDisks(ctx)
	if err != nil {
		failures = append(failures, err)
	}

	sample.Disks = disks

	if err := s.sampleNets(ctx, &sample, elapsed, hasPrevious); err != nil {
		failures = append(failures, err)
	}

	s.previousAt = now

	const parts = 6
	if len(failures) == parts {
		return tunnel.MetricsSample{}, errors.Join(failures...)
	}

	return sample, nil
}

func (s *sampler) sampleCPU(ctx context.Context, sample *tunnel.MetricsSample, hasPrevious bool) error {
	times, err := cpu.TimesWithContext(ctx, false)
	if err != nil || len(times) == 0 {
		return fmt.Errorf("reading cpu times: %w", cmp.Or(err, errors.New("no cpu times")))
	}

	current := times[0]

	if hasPrevious {
		sample.CPUPercent = busyPercent(s.previousCPU, current)
	}

	s.previousCPU = current

	return nil
}

// busyPercent is the share of time the processors were not idle between
// two readings of their counters.
func busyPercent(before, after cpu.TimesStat) float64 {
	total := cpuTotal(after) - cpuTotal(before)
	idle := (after.Idle + after.Iowait) - (before.Idle + before.Iowait)

	if total <= 0 {
		return 0
	}

	return math.Round(min(max((total-idle)/total*100, 0), 100)*100) / 100
}

// cpuTotal adds up the time spent in every state. Guest time is already
// part of user time on Linux, so it is not added again.
func cpuTotal(t cpu.TimesStat) float64 {
	return t.User + t.System + t.Idle + t.Nice + t.Iowait + t.Irq + t.Softirq + t.Steal
}

func sampleDisks(ctx context.Context) ([]tunnel.DiskSample, error) {
	partitions, err := disk.PartitionsWithContext(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("listing disks: %w", err)
	}

	disks := []tunnel.DiskSample{}
	// A device mounted in several places (Docker's bind mounts do this) is
	// counted once, at the first place.
	seenDevices := map[string]bool{}

	for _, partition := range partitions {
		isSkipped := skippedFileSystems[partition.Fstype] || seenDevices[partition.Device] ||
			len(partition.Mountpoint) > tunnel.MaxMountBytes
		if isSkipped {
			continue
		}

		usage, err := disk.UsageWithContext(ctx, partition.Mountpoint)
		if err != nil || usage.Total == 0 {
			continue
		}

		seenDevices[partition.Device] = true

		disks = append(disks, tunnel.DiskSample{
			Mount: partition.Mountpoint,
			Used:  min(usage.Used, usage.Total),
			Total: usage.Total,
		})

		if len(disks) == tunnel.MaxSampleDisks {
			break
		}
	}

	slices.SortFunc(disks, func(a, b tunnel.DiskSample) int { return strings.Compare(a.Mount, b.Mount) })

	return disks, nil
}

func (s *sampler) sampleNets(ctx context.Context, sample *tunnel.MetricsSample, elapsed float64, hasPrevious bool) error {
	counters, err := psnet.IOCountersWithContext(ctx, true)
	if err != nil {
		return fmt.Errorf("reading network counters: %w", err)
	}

	current := make(map[string]psnet.IOCountersStat, len(counters))
	nets := []tunnel.NetSample{}

	for _, counter := range counters {
		if isSkippedIface(counter.Name) {
			continue
		}

		current[counter.Name] = counter

		previous, wasThere := s.previousNets[counter.Name]
		if !hasPrevious || !wasThere {
			// A new interface gets rates from the next sample on.
			continue
		}

		nets = append(nets, tunnel.NetSample{
			Iface: counter.Name,
			RxBps: rate(previous.BytesRecv, counter.BytesRecv, elapsed),
			TxBps: rate(previous.BytesSent, counter.BytesSent, elapsed),
		})
	}

	s.previousNets = current

	slices.SortFunc(nets, func(a, b tunnel.NetSample) int { return strings.Compare(a.Iface, b.Iface) })

	sample.Nets = nets[:min(len(nets), tunnel.MaxSampleNets)]

	return nil
}

func isSkippedIface(name string) bool {
	if name == "" || len(name) > tunnel.MaxIfaceBytes {
		return true
	}

	for _, prefix := range skippedIfacePrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}

	return false
}

// rate is bytes per second between two readings of a counter. A counter
// that went down was reset (the interface came back), so there is no rate.
func rate(before, after uint64, seconds float64) uint64 {
	if after < before || seconds <= 0 {
		return 0
	}

	return uint64(math.Round(float64(after-before) / seconds))
}

// finite turns what is not a number into 0, which Kaze would refuse.
func finite(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}

	return value
}

// sampleBuffer holds the samples Kaze has not been sent yet, oldest first.
// When it is full the oldest sample is dropped. It is safe for use by
// several goroutines.
type sampleBuffer struct {
	mu       sync.Mutex
	samples  []tunnel.MetricsSample
	capacity int
	// ready gets a value when a sample is added.
	ready chan struct{}
}

func newSampleBuffer(capacity int) *sampleBuffer {
	return &sampleBuffer{capacity: max(capacity, 1), ready: make(chan struct{}, 1)}
}

func (b *sampleBuffer) push(sample tunnel.MetricsSample) {
	b.mu.Lock()

	if len(b.samples) == b.capacity {
		b.samples = slices.Delete(b.samples, 0, 1)
	}

	b.samples = append(b.samples, sample)
	b.mu.Unlock()

	select {
	case b.ready <- struct{}{}:
	default:
	}
}

// pending returns a copy of the samples waiting to be sent.
func (b *sampleBuffer) pending() []tunnel.MetricsSample {
	b.mu.Lock()
	defer b.mu.Unlock()

	return slices.Clone(b.samples)
}

// remove forgets the samples that were sent: the oldest ones up to and
// including the one taken at last. Samples added since stay.
func (b *sampleBuffer) remove(last time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()

	sent := 0
	for sent < len(b.samples) && !b.samples[sent].At.After(last) {
		sent++
	}

	b.samples = slices.Delete(b.samples, 0, sent)
}

// runSampler measures the server every interval until ctx ends and puts
// the samples in the buffer.
func (a *Agent) runSampler(ctx context.Context) {
	s := newSampler(ctx)

	ticker := time.NewTicker(a.sampleInterval)
	defer ticker.Stop()

	isFailing := false

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		sample, err := a.measure(ctx, s)
		if err != nil {
			// Logged once until it works again, not every 5 seconds.
			if !isFailing {
				a.logger.WarnContext(ctx, "cannot measure this server", slog.Any("error", err))
			}

			isFailing = true

			continue
		}

		isFailing = false

		// Kaze would close the stream over a sample it cannot take, and
		// the sample would be sent again after every reconnect.
		if err := sample.Validate(); err != nil {
			a.logger.WarnContext(ctx, "dropped a sample kaze would refuse", slog.Any("error", err))

			continue
		}

		a.samples.push(sample)
	}
}

// measure takes one sample, through the test hook when there is one.
func (a *Agent) measure(ctx context.Context, s *sampler) (tunnel.MetricsSample, error) {
	if a.measureHook != nil {
		return a.measureHook(ctx)
	}

	return s.sample(ctx)
}

// sendMetrics keeps a metrics stream open on the session and sends every
// sample to it, until ctx ends or the session closes.
func (a *Agent) sendMetrics(ctx context.Context, session *tunnel.Session) {
	for {
		stream, err := session.Open(ctx, tunnel.StreamMetrics, nil)

		switch {
		case ctx.Err() != nil || errors.Is(err, tunnel.ErrClosed):
			return
		case err != nil:
			if refused, isRefused := errors.AsType[*tunnel.RefusedError](err); isRefused {
				// An older Kaze takes no metrics. That will not change
				// before the next connection.
				a.logger.InfoContext(ctx, "kaze does not take metrics from this agent", slog.String("reason", refused.Reason))

				return
			}

			a.logger.WarnContext(ctx, "cannot open the metrics stream", slog.Any("error", err))
		default:
			err = a.pushSamples(ctx, session, stream)
			_ = stream.Close()

			if ctx.Err() != nil || session.IsClosed() {
				return
			}

			a.logger.WarnContext(ctx, "the metrics stream broke", slog.Any("error", err))
		}

		timer := time.NewTimer(metricsRetry)

		// The session ending must end the wait too: the agent connects
		// again only after this function has returned.
		select {
		case <-ctx.Done():
			timer.Stop()

			return
		case <-session.Done():
			timer.Stop()

			return
		case <-timer.C:
		}
	}
}

// errStreamEnded is why pushSamples returns when Kaze closed the stream.
var errStreamEnded = errors.New("kaze ended the metrics stream")

// pushSamples writes what the buffer holds to the stream, and every sample
// added later, until a write fails, the session closes or ctx ends.
func (a *Agent) pushSamples(ctx context.Context, session *tunnel.Session, stream net.Conn) error {
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()

	// Kaze sends nothing on this stream, so the only thing a read can
	// bring is its end. Without it the agent would not notice that Kaze
	// ended the stream: writing to a stream the other side has closed
	// still works, and every later sample would go nowhere.
	ended := make(chan struct{})

	go func() {
		defer close(ended)

		_, _ = io.Copy(io.Discard, stream)
	}()

	for {
		select {
		case <-ended:
			return errStreamEnded
		default:
		}

		for _, sample := range a.samples.pending() {
			if err := tunnel.WriteSample(stream, &sample); err != nil {
				return err
			}

			a.samples.remove(sample.At)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("sending metrics: %w", context.Cause(ctx))
		case <-session.Done():
			return fmt.Errorf("sending metrics: %w", tunnel.ErrClosed)
		case <-ended:
			return errStreamEnded
		case <-a.samples.ready:
		}
	}
}
