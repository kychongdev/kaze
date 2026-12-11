// Package containerwatch follows the containers of every connected server
// through Docker's events, so that alert rules can say when one crashed,
// keeps restarting or is unhealthy.
//
// When a server's agent connects, Kaze lists its containers once, then
// follows Docker's events for as long as the agent stays. Nothing is
// stored: after Kaze starts, it knows only what it sees from then on. It
// tells a container that ended by itself from one that someone stopped by
// what Docker reports before the end: a stop or kill that was asked for,
// by the dashboard, a Compose command, a backup or a person on the server,
// is not a crash.
package containerwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/client"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/fleet"
)

const (
	// scanInterval is how often Kaze looks for servers to follow.
	scanInterval = 5 * time.Second
	// callTimeout bounds listing and reading the containers of a server.
	callTimeout = 30 * time.Second
	// inspectAtOnce is how many containers of a server are read at once.
	inspectAtOnce = 4
	// rebootHold is how long after a reboot from the dashboard the
	// containers that ended during it are not counted as crashed.
	rebootHold = 10 * time.Minute
	// loopRestarts within loopWindow mark a restart loop.
	loopRestarts = 3
	loopWindow   = 10 * time.Minute
	// retryFirst is how long Kaze waits to follow a server again after it
	// could not; the wait doubles with every failure up to retryMost.
	retryFirst = 5 * time.Second
	retryMost  = 5 * time.Minute
)

// retry is how a server that could not be followed is tried again.
type retry struct {
	// connectedSince is the connection that failed: a new one starts over.
	connectedSince time.Time
	failures       int
	next           time.Time
}

// Servers lists the servers Kaze manages.
type Servers interface {
	ListServers(ctx context.Context, scope access.Scope) ([]fleet.Server, error)
}

// Agents reaches the Docker daemon of a connected server.
type Agents interface {
	ConnectedSince(serverID uuid.UUID) (since time.Time, isConnected bool)
	Client(ctx context.Context, serverID uuid.UUID) (*client.Client, error)
}

// Reboots says whether Kaze rebooted a server lately.
type Reboots interface {
	RebootedWithin(serverID uuid.UUID, span time.Duration) bool
}

// server is what is known of one server.
type server struct {
	state *state
	// isLive is true while its events are followed.
	isLive bool
	// connectedSince is the connection being followed.
	connectedSince time.Time
	// lastSeen is when its events were last followed, for what happened
	// while they were not.
	lastSeen time.Time
	// hasBaseline is set once its containers were listed.
	hasBaseline bool
}

// Watcher follows the containers of every connected server.
type Watcher struct {
	servers Servers
	agents  Agents
	reboots Reboots
	logger  *slog.Logger
	now     func() time.Time

	mu      sync.Mutex
	byID    map[uuid.UUID]*server
	running map[uuid.UUID]time.Time
	// wanted are the containers usage rules cover, by server, and
	// measuring the servers being read now.
	wanted    map[uuid.UUID]wanted
	measuring map[uuid.UUID]bool
	retries   map[uuid.UUID]*retry
}

// New returns a Watcher. Run starts it.
func New(servers Servers, agents Agents, reboots Reboots, logger *slog.Logger) *Watcher {
	return &Watcher{
		servers:   servers,
		agents:    agents,
		reboots:   reboots,
		logger:    logger,
		now:       time.Now,
		byID:      map[uuid.UUID]*server{},
		running:   map[uuid.UUID]time.Time{},
		wanted:    map[uuid.UUID]wanted{},
		measuring: map[uuid.UUID]bool{},
		retries:   map[uuid.UUID]*retry{},
	}
}

// Run follows servers until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	var following sync.WaitGroup
	defer following.Wait()

	ticker := time.NewTicker(scanInterval)
	defer ticker.Stop()

	measureTicker := time.NewTicker(measureInterval)
	defer measureTicker.Stop()

	w.scan(ctx, &following)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.scan(ctx, &following)
		case <-measureTicker.C:
			w.measureAll(ctx, &following)
		}
	}
}

// scan starts following every connected server that is not followed yet,
// or whose agent connected again.
func (w *Watcher) scan(ctx context.Context, following *sync.WaitGroup) {
	all, err := w.servers.ListServers(ctx, access.Scope{All: true})
	if err != nil {
		if ctx.Err() == nil {
			w.logger.ErrorContext(ctx, "listing servers to watch failed", slog.Any("error", err))
		}

		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	now := w.now()

	for _, item := range all {
		since, isConnected := w.agents.ConnectedSince(item.ID)
		if !isConnected {
			continue
		}

		if followed, isRunning := w.running[item.ID]; isRunning && followed.Equal(since) {
			continue
		}

		if waiting := w.retries[item.ID]; waiting != nil && waiting.connectedSince.Equal(since) && now.Before(waiting.next) {
			continue
		}

		w.running[item.ID] = since

		following.Go(func() { w.follow(ctx, item.ID, since) })
	}

	for _, known := range w.byID {
		known.state.prune(now)
	}
}

// follow lists the containers of a server, then follows its events until
// they end.
func (w *Watcher) follow(ctx context.Context, serverID uuid.UUID, connectedSince time.Time) {
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()

		if w.running[serverID].Equal(connectedSince) {
			delete(w.running, serverID)
		}

		if known := w.byID[serverID]; known != nil && known.connectedSince.Equal(connectedSince) {
			known.isLive = false
			known.lastSeen = w.now()
		}
	}()

	err := w.followOnce(ctx, serverID, connectedSince)
	if err != nil && ctx.Err() == nil {
		w.failed(ctx, serverID, connectedSince, err)
	}
}

// failed waits longer before each new try. Only the first failure in a
// row is logged: a server without a working Docker would fill the log.
func (w *Watcher) failed(ctx context.Context, serverID uuid.UUID, connectedSince time.Time, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	waiting := w.retries[serverID]
	if waiting == nil || !waiting.connectedSince.Equal(connectedSince) {
		waiting = &retry{connectedSince: connectedSince}
		w.retries[serverID] = waiting
	}

	waiting.failures++

	wait := retryMost
	if waiting.failures < 8 {
		wait = min(retryFirst<<(waiting.failures-1), retryMost)
	}

	waiting.next = w.now().Add(wait)

	if waiting.failures == 1 {
		w.logger.WarnContext(ctx, "following containers stopped; trying again with longer waits",
			slog.String("server_id", serverID.String()), slog.Any("error", err))
	}
}

func (w *Watcher) followOnce(ctx context.Context, serverID uuid.UUID, connectedSince time.Time) error {
	docker, err := w.agents.Client(ctx, serverID)
	if err != nil {
		return fmt.Errorf("reaching docker: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	skew := serverSkew(ctx, docker, w.now)

	// Events are asked for from just before the list, so nothing that
	// happens while the list is read is missed. Seeing an event the list
	// already shows does no harm. The server's clock may be off.
	started := w.now().Add(skew - time.Second)

	filters := client.Filters{}
	filters.Add("type", string(events.ContainerEventType))

	stream := docker.Events(ctx, client.EventsListOptions{
		Since:   strconv.FormatInt(started.Unix(), 10),
		Filters: filters,
	})

	items, err := inspectAll(ctx, docker)
	if err != nil {
		return err
	}

	w.applyBaseline(ctx, serverID, connectedSince, items, skew)

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-stream.Err:
			return fmt.Errorf("reading docker events: %w", err)
		case message := <-stream.Messages:
			w.mu.Lock()
			if known := w.byID[serverID]; known != nil {
				known.state.apply(message, w.now())
			}
			w.mu.Unlock()
		}
	}
}

func (w *Watcher) applyBaseline(
	ctx context.Context,
	serverID uuid.UUID,
	connectedSince time.Time,
	items []container.InspectResponse,
	skew time.Duration,
) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if waiting := w.retries[serverID]; waiting != nil {
		delete(w.retries, serverID)

		w.logger.InfoContext(ctx, "following containers again",
			slog.String("server_id", serverID.String()), slog.Int("failures", waiting.failures))
	}

	known := w.byID[serverID]
	if known == nil {
		known = &server{state: newState()}
		w.byID[serverID] = known
	}

	sawBefore := known.hasBaseline && !w.reboots.RebootedWithin(serverID, rebootHold)

	known.state.baseline(items, sawBefore, known.lastSeen, w.now(), skew)
	known.hasBaseline = true
	known.isLive = true
	known.connectedSince = connectedSince
}

// serverSkew is how far the server's clock is ahead of Kaze's; 0 when
// the server does not say.
func serverSkew(ctx context.Context, docker *client.Client, now func() time.Time) time.Duration {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	asked := now()

	result, err := docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return 0
	}

	serverTime, err := time.Parse(time.RFC3339Nano, result.Info.SystemTime)
	if err != nil {
		return 0
	}

	// The answer was written halfway through the call, near enough.
	return serverTime.Sub(asked.Add(now().Sub(asked) / 2))
}

// inspectAll reads every container of a server, a few at a time.
func inspectAll(ctx context.Context, docker *client.Client) ([]container.InspectResponse, error) {
	listCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	list, err := docker.ContainerList(listCtx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}

	items := make([]container.InspectResponse, len(list.Items))
	found := make([]bool, len(list.Items))
	turns := make(chan struct{}, inspectAtOnce)

	var (
		reading sync.WaitGroup
		failure error
		mu      sync.Mutex
	)

	for index, summary := range list.Items {
		turns <- struct{}{}

		reading.Go(func() {
			defer func() { <-turns }()

			result, err := docker.ContainerInspect(listCtx, summary.ID, client.ContainerInspectOptions{})

			switch {
			case err == nil:
				items[index], found[index] = result.Container, true
			case isNotFound(err):
				// Removed since the list was read.
			default:
				mu.Lock()
				failure = errors.Join(failure, err)
				mu.Unlock()
			}
		})
	}

	reading.Wait()

	if failure != nil {
		return nil, fmt.Errorf("reading containers: %w", failure)
	}

	kept := items[:0]

	for index, item := range items {
		if found[index] {
			kept = append(kept, item)
		}
	}

	return kept, nil
}

// Containers returns what is known of the containers of a server.
// isKnown is false until they were listed once since Kaze started; isLive
// is false while Kaze cannot follow them, such as while the server is
// offline, and what is returned is what was known last.
func (w *Watcher) Containers(serverID uuid.UUID) (containers []Container, isLive, isKnown bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	known := w.byID[serverID]
	if known == nil || !known.hasBaseline {
		return nil, false, false
	}

	return known.state.containers(), known.isLive, true
}

// RestartLoops names the containers of a server that started again by
// themselves at least three times in the last ten minutes and still do:
// they run, or ended by themselves and wait to start again. A container
// someone stopped is not in a loop.
func (w *Watcher) RestartLoops(serverID uuid.UUID) map[string]bool {
	containers, _, isKnown := w.Containers(serverID)
	if !isKnown {
		return nil
	}

	since := w.now().Add(-loopWindow)
	loops := map[string]bool{}

	for _, item := range containers {
		isLooping := item.IsRunning || item.HasCrashed
		if !item.IsRemoved && isLooping && item.RestartsSince(since) >= loopRestarts {
			loops[item.Name] = true
		}
	}

	return loops
}

func isNotFound(err error) bool {
	return cerrdefs.IsNotFound(err)
}
