//go:build integration

package alerts

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/containerwatch"
)

// fakeContainers is what the container rules see of each server.
type fakeContainers struct {
	mu       sync.Mutex
	byServer map[uuid.UUID][]containerwatch.Container
	offline  map[uuid.UUID]bool
	measured map[uuid.UUID][]string
}

func (f *fakeContainers) Measure(serverID uuid.UUID, names []string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.measured == nil {
		f.measured = map[uuid.UUID][]string{}
	}

	f.measured[serverID] = names
}

func (f *fakeContainers) measuring(serverID uuid.UUID) []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.measured[serverID]
}

func (f *fakeContainers) Containers(serverID uuid.UUID) ([]containerwatch.Container, bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	containers, isKnown := f.byServer[serverID]

	return containers, !f.offline[serverID], isKnown
}

func (f *fakeContainers) set(serverID uuid.UUID, containers ...containerwatch.Container) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.byServer[serverID] = containers
}

func (f *fakeContainers) setOffline(serverID uuid.UUID, isOffline bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.offline == nil {
		f.offline = map[uuid.UUID]bool{}
	}

	f.offline[serverID] = isOffline
}

func running(name, project string) containerwatch.Container {
	return containerwatch.Container{Name: name, Project: project, IsRunning: true}
}

func crashed(name, project string, exitCode int, endedAt time.Time) containerwatch.Container {
	return containerwatch.Container{Name: name, Project: project, HasCrashed: true, ExitCode: exitCode, EndedAt: endedAt}
}

func (f *fixture) containerRule(t *testing.T, params RuleParams) Rule {
	t.Helper()

	channel := f.webhook(t)
	params.IsEnabled = true
	params.ChannelIDs = []uuid.UUID{channel.ID}

	rule, err := f.service.CreateRule(t.Context(), params, &f.user)
	require.NoError(t, err)

	return rule
}

func TestCheck_ContainerDown(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{Name: "Crashed", Kind: RuleContainerDown, Duration: time.Minute, ServerID: &f.server.ID})

	f.containers.set(f.server.ID, running("web", "shop"), running("job", ""))
	f.checkAt(t, 0)

	// The job finished; web crashed ten seconds in.
	finished := containerwatch.Container{Name: "job", ExitCode: 0, EndedAt: f.start}
	f.containers.set(f.server.ID, crashed("web", "shop", 1, f.start.Add(10*time.Second)), finished)
	f.checkAt(t, 30*time.Second)
	f.checkAt(t, 65*time.Second)
	assert.Empty(t, f.hook.received(), "down for less than its minute")

	f.checkAt(t, 75*time.Second)

	received := f.hook.received()
	require.Len(t, received, 1, "only the crash counts, once")
	assert.Equal(t, "alert.firing", received[0]["event"])
	assert.Equal(t, "exited with code 1 and has not run for 1 minute", received[0]["message"])
	assert.Equal(t, "web", field(t, received[0], "container", "name"))
	assert.Equal(t, "https://kaze.example.com/servers/"+f.server.ID.String()+"/containers/web", received[0]["url"])

	events := f.events(t)
	require.Len(t, events, 1)
	assert.Equal(t, "web", valueOf(events[0].ContainerName))

	// While Kaze cannot see the server, nothing changes.
	f.containers.setOffline(f.server.ID, true)
	f.containers.set(f.server.ID, running("web", "shop"))
	f.checkAt(t, 2*time.Minute)
	assert.Len(t, f.hook.received(), 1)

	f.containers.setOffline(f.server.ID, false)
	f.checkAt(t, 3*time.Minute)

	received = f.hook.received()
	require.Len(t, received, 2)
	assert.Equal(t, "alert.resolved", received[1]["event"])
	assert.Equal(t, "running again after 1 minute", received[1]["message"])
}

func TestCheck_ContainerOutOfMemoryAndRemoved(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{Name: "Crashed", Kind: RuleContainerDown, Duration: 0, ServerID: &f.server.ID, ContainerName: new("api")})

	other := crashed("web", "", 1, f.start)
	gone := crashed("api", "", 137, f.start)
	gone.IsOutOfMemory = true
	f.containers.set(f.server.ID, gone, other)
	f.checkAt(t, 0)

	received := f.hook.received()
	require.Len(t, received, 1, "the rule names one container")
	assert.Equal(t, "ran out of memory and has not run for 0 seconds", received[0]["message"])

	gone.IsRemoved = true
	f.containers.set(f.server.ID, gone, other)
	f.checkAt(t, time.Minute)

	received = f.hook.received()
	require.Len(t, received, 2)
	assert.Equal(t, "removed after 1 minute", received[1]["message"])
}

func TestCheck_ContainerRestarting(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{
		Name: "Loop", Kind: RuleContainerRestarting, ThresholdCount: new(3), Duration: 10 * time.Minute, GroupID: &f.group,
	})

	web := running("web", "shop")
	web.Restarts = []time.Time{f.start.Add(-9 * time.Minute), f.start.Add(-time.Minute)}
	f.containers.set(f.server.ID, web)
	f.checkAt(t, 0)
	assert.Empty(t, f.hook.received(), "two restarts are not three")

	web.Restarts = append(web.Restarts, f.start.Add(30*time.Second))
	f.containers.set(f.server.ID, web)
	f.checkAt(t, 31*time.Second)

	received := f.hook.received()
	require.Len(t, received, 1, "the third fires at once")
	assert.Equal(t, "restarted by itself 3 times in the last 10 minutes", received[0]["message"])

	// One restart is still in the window: it keeps firing.
	f.checkAt(t, 5*time.Minute)
	assert.Len(t, f.hook.received(), 1)

	f.checkAt(t, 11*time.Minute)

	received = f.hook.received()
	require.Len(t, received, 2)
	assert.Equal(t, "alert.resolved", received[1]["event"])
	assert.Equal(t, "no restart in the last 10 minutes after 10 minutes", received[1]["message"])
}

func TestCheck_ContainerUnhealthy(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{Name: "Sick", Kind: RuleContainerUnhealthy, Duration: 2 * time.Minute, ServerID: &f.server.ID})

	web := running("web", "")
	web.Health, web.HealthSince = "unhealthy", f.start
	f.containers.set(f.server.ID, web)
	f.checkAt(t, time.Minute)
	assert.Empty(t, f.hook.received())

	f.checkAt(t, 2*time.Minute)

	received := f.hook.received()
	require.Len(t, received, 1)
	assert.Equal(t, "unhealthy for 2 minutes", received[0]["message"])
}

func TestCheck_ContainerWatchSwitch(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{Name: "Crashed", Kind: RuleContainerDown, Duration: 0})

	f.containers.set(f.server.ID, crashed("web", "shop", 1, f.start), crashed("db", "shop", 1, f.start))
	f.checkAt(t, 0)
	require.Len(t, f.hook.received(), 2, "one notification per container")

	changed, err := f.service.SetWatched(t.Context(), ExclusionTarget{ServerID: f.server.ID, Project: new("shop")}, false, &f.user)
	require.NoError(t, err)
	assert.True(t, changed)

	changed, err = f.service.SetWatched(t.Context(), ExclusionTarget{ServerID: f.server.ID, Project: new("shop")}, false, &f.user)
	require.NoError(t, err)
	assert.False(t, changed, "it was off already")

	f.checkAt(t, time.Minute)
	assert.Len(t, f.hook.received(), 2, "switching off ends the alerts without a word")

	for _, event := range f.events(t) {
		require.NotNil(t, event.Resolution)
		assert.Equal(t, ResolutionRuleChanged, *event.Resolution)
	}

	exclusions, err := f.service.ListExclusions(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Len(t, exclusions, 1)
	assert.Equal(t, "shop", valueOf(exclusions[0].Project))

	// Back on, with web alone switched off.
	_, err = f.service.SetWatched(t.Context(), ExclusionTarget{ServerID: f.server.ID, ContainerName: new("web")}, false, &f.user)
	require.NoError(t, err)

	changed, err = f.service.SetWatched(t.Context(), ExclusionTarget{ServerID: f.server.ID, Project: new("shop")}, true, &f.user)
	require.NoError(t, err)
	assert.True(t, changed)

	f.checkAt(t, 2*time.Minute)

	received := f.hook.received()
	require.Len(t, received, 3)
	assert.Equal(t, "db", field(t, received[2], "container", "name"))

	_, err = f.service.SetWatched(t.Context(), ExclusionTarget{ServerID: f.server.ID, ContainerName: new("web"), Project: new("shop")}, false, &f.user)
	require.ErrorIs(t, err, ErrInvalid)
}

func TestCheck_ContainersNotYetKnown(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{Name: "Crashed", Kind: RuleContainerDown, Duration: 0, ServerID: &f.server.ID})

	f.containers.set(f.server.ID, crashed("web", "", 1, f.start))
	f.checkAt(t, 0)
	require.Len(t, f.hook.received(), 1)

	// Kaze started again and has not listed the server's containers yet.
	f.restart(t)
	f.service.containers = &fakeContainers{byServer: map[uuid.UUID][]containerwatch.Container{}}
	f.checkAt(t, time.Minute)

	events := f.events(t)
	require.Len(t, events, 1)
	assert.Nil(t, events[0].ResolvedAt, "an alert stays open until Kaze knows")
}

func TestRules_ContainerSettings(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	tests := []struct {
		name   string
		params RuleParams
	}{
		{name: "a container needs its server", params: RuleParams{Kind: RuleContainerDown, ContainerName: new("web"), GroupID: &f.group}},
		{name: "a container or a project", params: RuleParams{Kind: RuleContainerDown, ServerID: &f.server.ID, ContainerName: new("web"), Project: new("shop")}},
		{name: "a server rule names no container", params: RuleParams{Kind: RuleOffline, ServerID: &f.server.ID, ContainerName: new("web")}},
		{name: "a restart rule needs its count", params: RuleParams{Kind: RuleContainerRestarting, Duration: 10 * time.Minute}},
		{name: "a count of one is too few", params: RuleParams{Kind: RuleContainerRestarting, ThresholdCount: new(1), Duration: 10 * time.Minute}},
		{name: "only restart rules count", params: RuleParams{Kind: RuleContainerDown, ThresholdCount: new(3)}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			params := test.params
			params.Name = "Rule"

			_, err := f.service.CreateRule(t.Context(), params, &f.user)
			require.ErrorIs(t, err, ErrInvalid)
		})
	}

	rule, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "Shop loops", Kind: RuleContainerRestarting, ThresholdCount: new(3), Duration: 10 * time.Minute,
		ServerID: &f.server.ID, Project: new(" shop "),
	}, &f.user)
	require.NoError(t, err)
	assert.Equal(t, "shop", valueOf(rule.Project))
	assert.Equal(t, 3, *rule.ThresholdCount)
}

// using is a running container with a reading of what it uses.
func using(name string, at time.Time, cpu, cpuLimit float64, memoryUsed, memoryLimit uint64) containerwatch.Container {
	item := running(name, "")
	item.Usage = &containerwatch.Usage{
		At: at, CPUPercent: cpu, CPULimit: cpuLimit, MemoryUsed: memoryUsed, MemoryLimit: memoryLimit,
	}

	return item
}

const mib = 1024 * 1024

func TestCheck_ContainerMemory(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{
		Name: "Memory", Kind: RuleContainerMemory, ThresholdPct: pct(90), Duration: 5 * time.Minute, ServerID: &f.server.ID,
	})

	_, err := f.service.SetWatched(t.Context(), ExclusionTarget{ServerID: f.server.ID, ContainerName: new("quiet")}, false, &f.user)
	require.NoError(t, err)

	// Not read yet: nothing to judge, and the readings are asked for.
	f.containers.set(f.server.ID, running("api", ""), running("quiet", ""))
	f.checkAt(t, 0)
	assert.Equal(t, []string{"api"}, f.containers.measuring(f.server.ID), "a switched-off container is not read")

	for _, offset := range []time.Duration{time.Minute, 3 * time.Minute, 6 * time.Minute} {
		f.containers.set(f.server.ID, using("api", f.start.Add(offset), 1, 0, 480*mib, 512*mib))
		f.checkAt(t, offset)
	}

	received := f.hook.received()
	require.Len(t, received, 1)
	assert.Equal(t, "memory at 480 MiB of 512 MiB (93.8%), above 90% for 5 minutes", received[0]["message"])
	assert.Equal(t, "api", field(t, received[0], "container", "name"))

	// An old reading says nothing about now.
	f.checkAt(t, 10*time.Minute)
	assert.Len(t, f.hook.received(), 1)

	f.containers.set(f.server.ID, using("api", f.start.Add(11*time.Minute), 1, 0, 100*mib, 512*mib))
	f.checkAt(t, 11*time.Minute)

	received = f.hook.received()
	require.Len(t, received, 2)
	assert.Equal(t, "memory at 100 MiB of 512 MiB (19.5%), back below 90% after 5 minutes", received[1]["message"])

	// Without a usage rule nothing is read.
	rules, err := f.service.ListRules(t.Context())
	require.NoError(t, err)
	require.NoError(t, f.service.DeleteRule(t.Context(), rules[0].ID))
	f.checkAt(t, 12*time.Minute)
	assert.Empty(t, f.containers.measuring(f.server.ID))
}

func TestCheck_ContainerCPU(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{Name: "CPU", Kind: RuleContainerCPU, ThresholdPct: pct(90), Duration: 0, GroupID: &f.group})

	f.containers.set(f.server.ID,
		using("busy", f.start, 150, 0, mib, 512*mib),
		using("capped", f.start, 95, 2, mib, 512*mib),
		using("calm", f.start, 20, 0, mib, 512*mib),
	)
	f.checkAt(t, 0)

	messages := map[any]any{}
	for _, body := range f.hook.received() {
		messages[field(t, body, "container", "name")] = body["message"]
	}

	assert.Equal(t, map[any]any{
		"busy":   "CPU at 150%, above 90%",
		"capped": "CPU at 95% of its limit of 2 cores, above 90%",
	}, messages)

	// A container that stops ends its alert.
	stopped := using("busy", f.start, 150, 0, mib, 512*mib)
	stopped.IsRunning = false
	f.containers.set(f.server.ID, stopped, using("capped", f.start.Add(time.Minute), 95, 2, mib, 512*mib))
	f.checkAt(t, time.Minute)

	received := f.hook.received()
	require.Len(t, received, 3)
	assert.Equal(t, "stopped running after 1 minute", received[2]["message"])
}

func TestRules_ContainerUsageSettings(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.CreateRule(t.Context(), RuleParams{Name: "Memory", Kind: RuleContainerMemory, Duration: time.Minute}, &f.user)
	require.ErrorIs(t, err, ErrInvalid, "a usage rule needs its percentage")

	_, err = f.service.CreateRule(t.Context(), RuleParams{
		Name: "Memory", Kind: RuleContainerMemory, ThresholdPct: pct(90), Duration: time.Minute,
		ServerID: &f.server.ID, Project: new("shop"),
	}, &f.user)
	require.NoError(t, err)

	other := f.addServer(t, f.group, "web-2")
	f.containers.set(f.server.ID, running("shop-web-1", "shop"), running("shop-db-1", "shop"), running("blog", ""),
		containerwatch.Container{Name: "old", Project: "shop"})

	count, err := f.service.CountContainers(t.Context(), []uuid.UUID{f.server.ID, other.ID}, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, ContainerCount{Containers: 3, ServersUnknown: 1}, count, "only running containers count")

	_, err = f.service.SetWatched(t.Context(), ExclusionTarget{ServerID: f.server.ID, ContainerName: new("shop-db-1")}, false, &f.user)
	require.NoError(t, err)

	count, err = f.service.CountContainers(t.Context(), []uuid.UUID{f.server.ID}, nil, new("shop"))
	require.NoError(t, err)
	assert.Equal(t, ContainerCount{Containers: 1}, count)
}

func TestCheck_ContainerAlertsOutliveARestartOfKaze(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.containerRule(t, RuleParams{Name: "Crashed", Kind: RuleContainerDown, Duration: 0, ServerID: &f.server.ID})
	f.containerRule(t, RuleParams{
		Name: "Loop", Kind: RuleContainerRestarting, ThresholdCount: new(3), Duration: 10 * time.Minute, ServerID: &f.server.ID,
	})

	loop := running("loop", "")
	loop.Restarts = []time.Time{f.start.Add(-3 * time.Minute), f.start.Add(-2 * time.Minute), f.start.Add(-time.Minute)}
	f.containers.set(f.server.ID, crashed("web", "", 1, f.start), loop)
	f.checkAt(t, 0)
	require.Len(t, f.hook.received(), 2)

	// Kaze starts again. It lists web as exited with code 1, without
	// knowing why it ended, and knows no restarts of loop.
	f.restart(t)

	fresh := &fakeContainers{byServer: map[uuid.UUID][]containerwatch.Container{}}
	f.service.containers = fresh

	unknown := containerwatch.Container{Name: "web", ExitCode: 1, EndedAt: f.start, IsEndUnknown: true}
	since := f.start.Add(time.Minute)
	freshLoop := running("loop", "")
	freshLoop.WatchedSince = since
	fresh.set(f.server.ID, unknown, freshLoop)

	f.checkAt(t, 2*time.Minute)
	f.checkAt(t, 5*time.Minute)

	assert.Len(t, f.hook.received(), 2, "no notification")

	for _, event := range f.events(t) {
		assert.Nil(t, event.ResolvedAt, "%s stays open", valueOf(event.ContainerName))
	}

	// After a whole window without a restart, the loop has ended.
	f.checkAt(t, 12*time.Minute)

	received := f.hook.received()
	require.Len(t, received, 3)
	assert.Equal(t, "loop", field(t, received[2], "container", "name"))
	assert.Equal(t, "alert.resolved", received[2]["event"])
}

func TestRules_ContainerThresholdsAndNames(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "Two cores", Kind: RuleContainerCPU, ThresholdPct: pct(200), Duration: time.Minute,
	}, &f.user)
	require.NoError(t, err, "a CPU rule may go above one core")

	for _, params := range []RuleParams{
		{Name: "Too many", Kind: RuleContainerCPU, ThresholdPct: pct(6401), Duration: time.Minute},
		{Name: "Memory", Kind: RuleContainerMemory, ThresholdPct: pct(101), Duration: time.Minute},
		{Name: "Server", Kind: RuleCPU, ThresholdPct: pct(101), Duration: time.Minute},
		{Name: "Slash", Kind: RuleContainerDown, ServerID: &f.server.ID, ContainerName: new("/web")},
	} {
		_, err := f.service.CreateRule(t.Context(), params, &f.user)
		require.ErrorIs(t, err, ErrInvalid, params.Name)
	}
}
