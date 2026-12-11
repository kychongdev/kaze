package containerwatch

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
)

const (
	// projectLabel names the Compose project a container belongs to.
	projectLabel = "com.docker.compose.project"
	// askedWindow is how long after a kill that someone asked for an end
	// counts as asked for: a stop waits for the container this long at
	// most before Docker kills it.
	askedWindow = 5 * time.Minute
	// removedKeep is how long a removed container stays listed, so a rule
	// about it can end.
	removedKeep = 10 * time.Minute
	// restartsKeep is how far back restarts are remembered: the longest
	// time a restart rule counts over.
	restartsKeep = 24 * time.Hour
	// maxRestarts is how many restarts of one container are remembered.
	// A rule counts at most 100.
	maxRestarts = 200
)

// Container is what Kaze knows of one container of a server.
type Container struct {
	Name    string
	Project string
	// IsRunning is Docker's word for a container whose process runs.
	IsRunning bool
	// IsRemoved is set for a container removed lately. It stays listed a
	// while so that a rule about it can end.
	IsRemoved bool
	// HasCrashed is set for a container that is not running because it
	// ended by itself, with an exit code other than 0 or out of memory.
	// A stop or kill that someone asked for is not a crash.
	HasCrashed bool
	// IsEndUnknown is set for a container that is not running and that
	// Kaze did not see end: it was listed so after Kaze started, or after
	// a reboot from the dashboard. Whether it crashed is not known until
	// it starts or ends again.
	IsEndUnknown  bool
	ExitCode      int
	IsOutOfMemory bool
	// EndedAt is when it last ended.
	EndedAt time.Time
	// Health is Docker's health state: empty for a container without a
	// health check, or starting, healthy or unhealthy.
	Health      string
	HealthSince time.Time
	// Restarts are the times it started again after ending by itself,
	// oldest first, for the last day.
	Restarts []time.Time
	// WatchedSince is when Kaze began to follow it. Restarts before then
	// were not seen.
	WatchedSince time.Time
	// Usage is its last reading, while it runs and a usage rule covers
	// it; nil otherwise.
	Usage *Usage
}

// RestartsSince counts the restarts at or after a time.
func (c Container) RestartsSince(since time.Time) int {
	count := 0

	for _, at := range c.Restarts {
		if !at.Before(since) {
			count++
		}
	}

	return count
}

// entry is a container and what its events said so far.
type entry struct {
	Container
	// lastKill is when someone last asked Docker to end it.
	lastKill time.Time
	// hasEndedByItself is set after an end nobody asked for, until it
	// starts again.
	hasEndedByItself bool
	sawOutOfMemory   bool
	removedAt        time.Time
	// cpuLimit is its CPU limit in cores, once read for a usage rule.
	cpuLimit     float64
	hasLimitRead bool
}

// state is what Kaze knows of the containers of one server, by ID.
type state struct {
	entries map[string]*entry
}

func newState() *state {
	return &state{entries: map[string]*entry{}}
}

// terminating are the signals of a kill that ends a container, by name and
// number.
var terminating = map[string]bool{
	"KILL": true, "SIGKILL": true, "9": true,
	"TERM": true, "SIGTERM": true, "15": true,
	"INT": true, "SIGINT": true, "2": true,
	"QUIT": true, "SIGQUIT": true, "3": true,
}

// apply moves the state on by one Docker event, which Kaze received at
// a time of its own clock. The server's clock may be off; events are
// taken in the order they arrive.
func (s *state) apply(message events.Message, at time.Time) {
	if message.Type != events.ContainerEventType || message.Actor.ID == "" {
		return
	}

	attributes := message.Actor.Attributes
	action := string(message.Action)

	current := s.entries[message.Actor.ID]
	if current == nil {
		if action == "destroy" {
			return
		}

		current = &entry{}
		current.Name, current.Project = attributes["name"], attributes[projectLabel]
		current.WatchedSince = at
		s.entries[message.Actor.ID] = current
	}

	if name := attributes["name"]; name != "" {
		current.Name = name
	}

	current.handle(action, attributes, at)
}

// handle moves an entry on by one of its events.
func (e *entry) handle(action string, attributes map[string]string, at time.Time) {
	switch {
	case action == "start":
		e.start(at)
	case action == "kill":
		if terminating[strings.ToUpper(attributes["signal"])] {
			e.lastKill = at
		}
	case action == "oom":
		e.sawOutOfMemory = true
	case action == "die":
		exitCode, _ := strconv.Atoi(attributes["exitCode"])
		e.end(at, exitCode)
	case action == "stop":
		// Docker says "stop" after a stop that was asked for has ended
		// the container.
		e.hasEndedByItself = false
		e.HasCrashed = false
	case action == "destroy":
		e.IsRunning = false
		e.HasCrashed = false
		e.hasEndedByItself = false
		e.IsRemoved = true
		e.removedAt = at
	case strings.HasPrefix(action, "health_status"):
		health := strings.TrimSpace(strings.TrimPrefix(action, "health_status:"))
		if health != e.Health {
			e.Health = health
			e.HealthSince = at
		}
	}
}

func (e *entry) start(at time.Time) {
	if e.hasEndedByItself {
		e.Restarts = append(e.Restarts, at)
		if len(e.Restarts) > maxRestarts {
			e.Restarts = slices.Delete(e.Restarts, 0, len(e.Restarts)-maxRestarts)
		}
	}

	e.IsEndUnknown = false
	e.IsRunning = true
	e.Usage = nil
	e.IsRemoved = false
	e.HasCrashed = false
	e.hasEndedByItself = false
	e.sawOutOfMemory = false
	e.IsOutOfMemory = false
	e.Health = ""
	e.HealthSince = at
}

func (e *entry) end(at time.Time, exitCode int) {
	isAsked := !e.lastKill.IsZero() && at.Sub(e.lastKill) < askedWindow && !at.Before(e.lastKill)

	e.IsRunning = false
	e.Usage = nil
	e.IsEndUnknown = false
	e.ExitCode = exitCode
	e.EndedAt = at
	e.IsOutOfMemory = e.sawOutOfMemory
	e.hasEndedByItself = !isAsked
	e.HasCrashed = !isAsked && (exitCode != 0 || e.sawOutOfMemory)
	e.lastKill = time.Time{}
	e.Health = ""
	e.HealthSince = at
}

// baseline replaces the state with what Docker lists now. With
// sawBefore, the state before was read while Kaze could still see the
// server, up to lastSeen: a container that was running then and ended
// by itself since counts as crashed from when it ended. Without it, Kaze
// cannot know why a container that is not running ended. skew is how far
// the server's clock is ahead of Kaze's; the times Docker lists are moved
// back by it.
func (s *state) baseline(items []container.InspectResponse, sawBefore bool, lastSeen, now time.Time, skew time.Duration) {
	previous := s.entries
	s.entries = make(map[string]*entry, len(items))

	for _, item := range items {
		current := fromInspect(item, now, skew)

		if before, wasKnown := previous[item.ID]; wasKnown {
			current.carryOver(before, sawBefore, lastSeen)
		}

		s.entries[item.ID] = current
	}

	// What went away while Kaze could not see it was removed.
	for id, before := range previous {
		if _, isThere := s.entries[id]; isThere || before.IsRemoved {
			continue
		}

		gone := *before
		gone.IsRunning = false
		gone.HasCrashed = false
		gone.IsRemoved = true
		gone.removedAt = now
		s.entries[id] = &gone
	}
}

// carryOver keeps what was known of a container before it was listed
// again. See baseline.
func (e *entry) carryOver(before *entry, sawBefore bool, lastSeen time.Time) {
	e.Restarts = before.Restarts
	e.lastKill = before.lastKill
	e.WatchedSince = before.WatchedSince
	e.cpuLimit, e.hasLimitRead = before.cpuLimit, before.hasLimitRead

	if e.IsRunning && before.IsRunning {
		e.Usage = before.Usage
	}

	if sawBefore && before.IsRunning && !e.IsRunning && e.EndedAt.After(lastSeen) {
		// It ended while Kaze could not see it, and Docker says how.
		e.IsEndUnknown = false
		e.HasCrashed = e.ExitCode != 0 || e.IsOutOfMemory
		e.hasEndedByItself = e.HasCrashed
	}

	if !before.IsRunning && !e.IsRunning {
		// Nothing new: what was known of its end still holds.
		e.HasCrashed = before.HasCrashed
		e.hasEndedByItself = before.hasEndedByItself
		e.IsEndUnknown = before.IsEndUnknown
	}
}

func fromInspect(item container.InspectResponse, now time.Time, skew time.Duration) *entry {
	current := &entry{}
	current.Name = strings.TrimPrefix(item.Name, "/")
	current.WatchedSince = now

	if item.Config != nil {
		current.Project = item.Config.Labels[projectLabel]
	}

	if item.State == nil {
		return current
	}

	current.IsRunning = item.State.Running
	current.IsEndUnknown = !item.State.Running
	current.ExitCode = item.State.ExitCode
	current.IsOutOfMemory = item.State.OOMKilled

	if ended, err := time.Parse(time.RFC3339Nano, item.State.FinishedAt); err == nil && ended.Year() > 1 {
		current.EndedAt = ended.Add(-skew).UTC()
	}

	if item.State.Health != nil && item.State.Running {
		current.Health = string(item.State.Health.Status)
		current.HealthSince = now
	}

	return current
}

// toMeasure lists the running containers with these names.
func (s *state) toMeasure(names map[string]bool) []target {
	var targets []target

	for id, current := range s.entries {
		if current.IsRunning && !current.IsRemoved && names[current.Name] {
			targets = append(targets, target{id: id, cpuLimit: current.cpuLimit, hasLimitRead: current.hasLimitRead})
		}
	}

	return targets
}

// setUsage keeps the newest reading of a container that still runs.
func (s *state) setUsage(id string, usage Usage, cpuLimit float64) {
	current := s.entries[id]
	if current == nil {
		return
	}

	current.cpuLimit, current.hasLimitRead = cpuLimit, true

	if current.IsRunning && !current.IsRemoved {
		current.Usage = &usage
	}
}

// prune forgets removed containers and restarts that are old.
func (s *state) prune(now time.Time) {
	for id, current := range s.entries {
		if current.IsRemoved && now.Sub(current.removedAt) > removedKeep {
			delete(s.entries, id)

			continue
		}

		current.Restarts = slices.DeleteFunc(current.Restarts, func(at time.Time) bool { return now.Sub(at) > restartsKeep })
	}
}

// containers lists the containers by name. A name used by a removed
// container and a new one is the new one.
func (s *state) containers() []Container {
	byName := map[string]Container{}

	for _, current := range s.entries {
		if current.Name == "" {
			continue
		}

		if other, isTaken := byName[current.Name]; isTaken && !other.IsRemoved {
			continue
		}

		copied := current.Container
		copied.Restarts = slices.Clone(current.Restarts)
		byName[current.Name] = copied
	}

	return slices.SortedFunc(maps.Values(byName), func(a, b Container) int { return strings.Compare(a.Name, b.Name) })
}
