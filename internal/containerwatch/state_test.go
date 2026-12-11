package containerwatch

import (
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var start = time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)

// feed applies events to a container named web, one second apart, and
// returns it.
func feed(t *testing.T, s *state, actions ...string) Container {
	t.Helper()

	for index, action := range actions {
		attributes := map[string]string{"name": "web", projectLabel: "shop"}

		switch action {
		case "die 0", "die 1", "die 137":
			attributes["exitCode"] = action[4:]
			action = "die"
		case "kill TERM", "kill HUP":
			attributes["signal"] = action[5:]
			action = "kill"
		}

		s.apply(events.Message{
			Type:     events.ContainerEventType,
			Action:   events.Action(action),
			Actor:    events.Actor{ID: "c1", Attributes: attributes},
			TimeNano: start.Add(time.Duration(index) * time.Second).UnixNano(),
		})
	}

	containers := s.containers()
	require.Len(t, containers, 1)

	return containers[0]
}

func TestState_Ends(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		actions    []string
		isCrashed  bool
		isOOM      bool
		isRunning  bool
		isRemoved  bool
		restartCnt int
	}{
		{name: "runs", actions: []string{"create", "start"}, isRunning: true},
		{name: "crash", actions: []string{"create", "start", "die 1"}, isCrashed: true},
		{name: "a job that finished", actions: []string{"create", "start", "die 0"}},
		{name: "out of memory", actions: []string{"create", "start", "oom", "die 137"}, isCrashed: true, isOOM: true},
		{name: "docker stop", actions: []string{"create", "start", "kill TERM", "die 0", "stop"}},
		{name: "docker stop that had to kill", actions: []string{"create", "start", "kill TERM", "die 137", "stop"}},
		{name: "docker kill", actions: []string{"create", "start", "kill TERM", "die 137"}},
		{name: "a reload signal is no stop", actions: []string{"create", "start", "kill HUP", "die 1"}, isCrashed: true},
		{name: "restarted by its policy", actions: []string{"create", "start", "die 1", "start"}, isRunning: true, restartCnt: 1},
		{name: "docker restart is no crash", actions: []string{"create", "start", "kill TERM", "die 0", "stop", "start", "restart"}, isRunning: true},
		{name: "removed", actions: []string{"create", "start", "die 1", "destroy"}, isRemoved: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := feed(t, newState(), test.actions...)

			assert.Equal(t, test.isCrashed, got.HasCrashed, "crashed")
			assert.Equal(t, test.isOOM, got.IsOutOfMemory, "out of memory")
			assert.Equal(t, test.isRunning, got.IsRunning, "running")
			assert.Equal(t, test.isRemoved, got.IsRemoved, "removed")
			assert.Len(t, got.Restarts, test.restartCnt)
			assert.Equal(t, "shop", got.Project)
		})
	}
}

func TestState_RestartLoopAndHealth(t *testing.T) {
	t.Parallel()

	s := newState()
	got := feed(t, s, "create", "start", "die 1", "start", "die 1", "start", "die 1", "start",
		"health_status: unhealthy")

	assert.Equal(t, 3, got.RestartsSince(start))
	assert.Equal(t, 0, got.RestartsSince(start.Add(time.Hour)))
	assert.Equal(t, "unhealthy", got.Health)
	assert.Equal(t, start.Add(8*time.Second), got.HealthSince)

	s.prune(start.Add(2 * time.Hour))
	assert.Empty(t, s.containers()[0].Restarts, "old restarts are forgotten")
}

func inspected(id, name string, isRunning bool, exitCode int, finished time.Time) container.InspectResponse {
	return container.InspectResponse{
		ID:     id,
		Name:   "/" + name,
		Config: &container.Config{Labels: map[string]string{}},
		State: &container.State{
			Running:    isRunning,
			ExitCode:   exitCode,
			FinishedAt: finished.Format(time.RFC3339Nano),
		},
	}
}

func TestState_Baseline(t *testing.T) {
	t.Parallel()

	s := newState()

	// The first list says nothing of why a container is not running.
	s.baseline([]container.InspectResponse{
		inspected("a", "api", true, 0, time.Time{}),
		inspected("b", "worker", true, 0, time.Time{}),
		inspected("c", "old", false, 1, start.Add(-time.Hour)),
		inspected("d", "gone", true, 0, time.Time{}),
	}, false, time.Time{}, start)

	byName := func() map[string]Container {
		named := map[string]Container{}
		for _, item := range s.containers() {
			named[item.Name] = item
		}

		return named
	}

	assert.False(t, byName()["old"].HasCrashed, "an old end is not news")

	// Kaze could not see the server for a while. The API crashed, the
	// worker finished its job, and gone was removed.
	lastSeen := start.Add(time.Minute)
	s.baseline([]container.InspectResponse{
		inspected("a", "api", false, 2, start.Add(2*time.Minute)),
		inspected("b", "worker", false, 0, start.Add(2*time.Minute)),
		inspected("c", "old", false, 1, start.Add(-time.Hour)),
	}, true, lastSeen, start.Add(5*time.Minute))

	named := byName()
	assert.True(t, named["api"].HasCrashed)
	assert.Equal(t, start.Add(2*time.Minute), named["api"].EndedAt)
	assert.False(t, named["worker"].HasCrashed)
	assert.False(t, named["old"].HasCrashed)
	assert.True(t, named["gone"].IsRemoved)

	// After a reboot from the dashboard, what ended during it is not a
	// crash.
	s.baseline([]container.InspectResponse{
		inspected("e", "cache", true, 0, time.Time{}),
	}, false, time.Time{}, start.Add(6*time.Minute))
	s.baseline([]container.InspectResponse{
		inspected("e", "cache", false, 137, start.Add(7*time.Minute)),
	}, false, start.Add(6*time.Minute), start.Add(8*time.Minute))
	assert.False(t, byName()["cache"].HasCrashed)
}

func TestUsage(t *testing.T) {
	t.Parallel()

	assert.Zero(t, cpuLimitOf(nil))
	assert.Zero(t, cpuLimitOf(&container.HostConfig{}))
	assert.InDelta(t, 1.5, cpuLimitOf(&container.HostConfig{NanoCPUs: 1_500_000_000}), 0.001)
	assert.InDelta(t, 0.5, cpuLimitOf(&container.HostConfig{CPUQuota: 50_000, CPUPeriod: 100_000}), 0.001)

	sample := container.StatsResponse{
		CPUStats:    container.CPUStats{CPUUsage: container.CPUUsage{TotalUsage: 2_000}, SystemUsage: 20_000, OnlineCPUs: 4},
		PreCPUStats: container.CPUStats{CPUUsage: container.CPUUsage{TotalUsage: 1_000}, SystemUsage: 10_000},
		MemoryStats: container.MemoryStats{Usage: 300, Limit: 1_000, Stats: map[string]uint64{"inactive_file": 100}},
	}

	// A tenth of four cores is 40% of one core, and 80% of half a core.
	assert.InDelta(t, 40, usageOf(sample, 0).CPUPercent, 0.001)
	assert.InDelta(t, 80, usageOf(sample, 0.5).CPUPercent, 0.001)

	usage := usageOf(sample, 0)
	assert.Equal(t, uint64(200), usage.MemoryUsed, "the file cache does not count")
	assert.InDelta(t, 20, usage.MemoryPercent(), 0.001)
	assert.Zero(t, Usage{}.MemoryPercent())

	s := newState()
	got := feed(t, s, "create", "start")
	assert.Nil(t, got.Usage)

	s.setUsage("c1", usage, 0.5)
	assert.NotNil(t, s.containers()[0].Usage)
	assert.Equal(t, []target{{id: "c1", cpuLimit: 0.5, hasLimitRead: true}}, s.toMeasure(map[string]bool{"web": true}))
	assert.Empty(t, s.toMeasure(map[string]bool{"api": true}))

	feed(t, s, "die 1")
	assert.Nil(t, s.containers()[0].Usage, "a reading ends with the container")
	assert.Empty(t, s.toMeasure(map[string]bool{"web": true}))
}
