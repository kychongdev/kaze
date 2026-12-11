package containerwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/kychongdev/kaze/internal/docker"
)

const (
	// measureInterval is how often the containers that usage rules cover
	// are read.
	measureInterval = 30 * time.Second
	// wantedFor is how long a request to measure containers holds. The
	// alert checks ask again every 15 seconds while a rule covers them.
	wantedFor = 2 * measureInterval
	// measureAtOnce is how many containers of a server are read at once.
	measureAtOnce = 4
	// readTimeout bounds one reading. Docker takes two samples a second
	// apart to work out the CPU.
	readTimeout = 15 * time.Second
)

// Usage is one reading of what a container uses.
type Usage struct {
	// At is when Kaze received it, by its own clock.
	At time.Time
	// CPUPercent is 100 for one fully used core, as `docker stats` counts
	// it, or for the container's whole CPU limit when it has one.
	CPUPercent float64
	// CPULimit is the container's CPU limit in cores; 0 when it has none.
	CPULimit float64
	// MemoryUsed leaves out the file cache, as `docker stats` does.
	MemoryUsed uint64
	// MemoryLimit is the container's memory limit, or the server's memory
	// when it has none.
	MemoryLimit uint64
}

// MemoryPercent is the share of its memory limit the container uses.
func (u Usage) MemoryPercent() float64 {
	if u.MemoryLimit == 0 {
		return 0
	}

	return float64(u.MemoryUsed) / float64(u.MemoryLimit) * 100
}

// wanted are the containers of a server to measure, by name.
type wanted struct {
	names map[string]bool
	at    time.Time
}

// Measure asks for the containers of a server with these names to be read
// every 30 seconds while they run. Each call replaces the one before; a
// request that is not made again lapses after a minute.
func (w *Watcher) Measure(serverID uuid.UUID, names []string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(names) == 0 {
		delete(w.wanted, serverID)

		return
	}

	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}

	w.wanted[serverID] = wanted{names: set, at: w.now()}
}

// measureAll starts reading the wanted containers of every server that is
// followed and not being read already.
func (w *Watcher) measureAll(ctx context.Context, measuring *sync.WaitGroup) {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := w.now()

	for serverID, request := range w.wanted {
		if now.Sub(request.at) > wantedFor {
			delete(w.wanted, serverID)

			continue
		}

		known := w.byID[serverID]
		if known == nil || !known.isLive || w.measuring[serverID] {
			continue
		}

		targets := known.state.toMeasure(request.names)
		if len(targets) == 0 {
			continue
		}

		w.measuring[serverID] = true

		measuring.Go(func() {
			defer func() {
				w.mu.Lock()
				delete(w.measuring, serverID)
				w.mu.Unlock()
			}()

			w.measureServer(ctx, serverID, targets)
		})
	}
}

// target is a running container to read.
type target struct {
	id string
	// cpuLimit is its CPU limit in cores, once read.
	cpuLimit     float64
	hasLimitRead bool
}

func (w *Watcher) measureServer(ctx context.Context, serverID uuid.UUID, targets []target) {
	docker, err := w.agents.Client(ctx, serverID)
	if err != nil {
		return
	}

	turns := make(chan struct{}, measureAtOnce)

	var reading sync.WaitGroup

	for _, item := range targets {
		select {
		case turns <- struct{}{}:
		case <-ctx.Done():
			reading.Wait()

			return
		}

		reading.Go(func() {
			defer func() { <-turns }()

			usage, cpuLimit, err := readUsage(ctx, docker, item)
			if err != nil {
				if ctx.Err() == nil && !isNotFound(err) {
					w.logger.DebugContext(ctx, "reading container usage failed",
						slog.String("server_id", serverID.String()), slog.Any("error", err))
				}

				return
			}

			w.mu.Lock()
			defer w.mu.Unlock()

			// The reading is Kaze's: the server's clock may be off.
			usage.At = w.now()

			if known := w.byID[serverID]; known != nil {
				known.state.setUsage(item.id, usage, cpuLimit)
			}
		})
	}

	reading.Wait()
}

// readUsage reads a container once: its CPU limit the first time, then
// what it uses.
func readUsage(ctx context.Context, docker *client.Client, item target) (Usage, float64, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	cpuLimit := item.cpuLimit

	if !item.hasLimitRead {
		inspected, err := docker.ContainerInspect(ctx, item.id, client.ContainerInspectOptions{})
		if err != nil {
			return Usage{}, 0, fmt.Errorf("reading container limits: %w", err)
		}

		cpuLimit = cpuLimitOf(inspected.Container.HostConfig)
	}

	result, err := docker.ContainerStats(ctx, item.id, client.ContainerStatsOptions{IncludePreviousSample: true})
	if err != nil {
		return Usage{}, 0, fmt.Errorf("reading container stats: %w", err)
	}

	defer func() { _ = result.Body.Close() }()

	var sample container.StatsResponse
	if err := json.NewDecoder(result.Body).Decode(&sample); err != nil {
		return Usage{}, 0, fmt.Errorf("decoding container stats: %w", err)
	}

	return usageOf(sample, cpuLimit), cpuLimit, nil
}

// usageOf turns Docker's sample into a reading.
func usageOf(sample container.StatsResponse, cpuLimit float64) Usage {
	usage := Usage{
		CPUPercent:  docker.CPUPercent(sample),
		CPULimit:    cpuLimit,
		MemoryUsed:  docker.MemoryUsed(sample.MemoryStats),
		MemoryLimit: sample.MemoryStats.Limit,
	}

	if cpuLimit > 0 {
		usage.CPUPercent /= cpuLimit
	}

	return usage
}

// cpuLimitOf is a container's CPU limit in cores, set by --cpus or by a
// quota; 0 when it has none.
func cpuLimitOf(host *container.HostConfig) float64 {
	switch {
	case host == nil:
		return 0
	case host.NanoCPUs > 0:
		return float64(host.NanoCPUs) / 1e9
	case host.CPUQuota > 0 && host.CPUPeriod > 0:
		return float64(host.CPUQuota) / float64(host.CPUPeriod)
	default:
		return 0
	}
}
