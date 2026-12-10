package compose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// maxHookName is the longest name a hook may have, in characters.
	maxHookName = 64
	// maxHookChannels is how many alert channels one hook may notify.
	maxHookChannels = 20
	// hookCallsPerMinute is how often one hook may be called. A call while
	// a run waits adds nothing, so this only guards Kaze itself.
	hookCallsPerMinute = 30
	// sweepInterval is how often waiting runs are looked for, in case a
	// call's wake-up was missed.
	sweepInterval = time.Minute
	// pruneInterval is how often old runs are deleted.
	pruneInterval = time.Hour
	// wakeQueue is how many calls may wait to be picked up at once. A call
	// that finds the queue full is picked up by the next sweep.
	wakeQueue = 64
	// askersKept is how long the hooks that asked for a run are remembered
	// when the run never ends, as when its project is removed.
	askersKept = 24 * time.Hour
)

// Errors about hooks. Callers match them with errors.Is.
var (
	// ErrHookNotFound is returned for a hook that does not exist, and for a
	// call with a secret that is unknown or whose hook is turned off.
	ErrHookNotFound = errors.New("compose: hook not found")
	// ErrHookNameTaken is returned when another hook of the project has
	// the name.
	ErrHookNameTaken = errors.New("compose: hook name already in use")
	// ErrInvalidHookName is returned for an empty or too long name.
	ErrInvalidHookName = errors.New("compose: invalid hook name")
	// ErrUnknownChannel is returned when an alert channel does not exist,
	// or there are too many.
	ErrUnknownChannel = errors.New("compose: unknown alert channel")
	// ErrTooManyCalls is returned when a hook is called too often.
	ErrTooManyCalls = errors.New("compose: hook called too often")
	// ErrRunNotFound is returned for a run that does not exist.
	ErrRunNotFound = errors.New("compose: run not found")
)

// Notifier tells alert channels that a hook's run failed. The alerts
// service is the one in production.
type Notifier interface {
	NotifyDeployFailed(ctx context.Context, channelIDs []uuid.UUID, failure DeployFailure)
}

// DeployFailure is what the channels of a hook are told when its run
// failed.
type DeployFailure struct {
	ServerID   uuid.UUID
	ServerName string
	Project    string
	// Hook names the hook that asked for the run; when several did, all
	// of them, by name: "CI, Nightly".
	Hook string
	// Message says what went wrong, as a sentence.
	Message string
}

// Hook is a deploy hook of a project, without its secret.
type Hook struct {
	ID        uuid.UUID
	Name      string
	IsEnabled bool
	// Channels are the alert channels told when its run fails, by name.
	Channels  []HookChannel
	CreatedBy *uuid.UUID
	CreatedAt time.Time
	UpdatedAt time.Time
}

// HookChannel is an alert channel a hook notifies.
type HookChannel struct {
	ID   uuid.UUID
	Name string
}

// HookParams says what a new hook is.
type HookParams struct {
	Name       string
	IsEnabled  bool
	ChannelIDs []uuid.UUID
}

// HookUpdate changes a hook. A nil field is left as it is.
type HookUpdate struct {
	Name       *string
	IsEnabled  *bool
	ChannelIDs *[]uuid.UUID
}

// HookCall is what calling a hook did.
type HookCall struct {
	// RunID is the run that deploys for the call: a new one, or the one
	// that waited already.
	RunID       uuid.UUID
	HookID      uuid.UUID
	HookName    string
	ProjectName string
	ServerID    uuid.UUID
	GroupID     uuid.UUID
}

// Hooks returns the hooks of a managed project, by name.
func (s *Service) Hooks(ctx context.Context, serverID uuid.UUID, name string) ([]Hook, error) {
	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return nil, err
	}

	rows, err := s.queries.ListComposeHooks(ctx, project.ID)
	if err != nil {
		return nil, fmt.Errorf("listing hooks: %w", err)
	}

	links, err := s.queries.ListComposeHookChannels(ctx, project.ID)
	if err != nil {
		return nil, fmt.Errorf("listing hook channels: %w", err)
	}

	channelsOf := map[uuid.UUID][]HookChannel{}
	for _, link := range links {
		channelsOf[link.HookID] = append(channelsOf[link.HookID], HookChannel{ID: link.ID, Name: link.Name})
	}

	hooks := make([]Hook, 0, len(rows))
	for _, row := range rows {
		hooks = append(hooks, toHook(row, channelsOf[row.ID]))
	}

	return hooks, nil
}

// CreateHook adds a hook to a managed project. It returns the hook and its
// secret, which is not stored and cannot be had again.
func (s *Service) CreateHook(
	ctx context.Context,
	serverID uuid.UUID,
	name string,
	params HookParams,
	userID *uuid.UUID,
) (Hook, string, error) {
	hookName, err := checkHookName(params.Name)
	if err != nil {
		return Hook{}, "", err
	}

	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return Hook{}, "", err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Hook{}, "", fmt.Errorf("generating hook id: %w", err)
	}

	token, hash, err := secret.NewToken()
	if err != nil {
		return Hook{}, "", fmt.Errorf("generating hook secret: %w", err)
	}

	err = store.InTx(ctx, s.pool, func(q *store.Queries) error {
		_, err := q.CreateComposeHook(ctx, store.CreateComposeHookParams{
			ID:         id,
			ProjectID:  project.ID,
			Name:       hookName,
			SecretHash: hash,
			IsEnabled:  params.IsEnabled,
			CreatedBy:  userID,
		})
		if store.IsUniqueViolation(err) {
			return ErrHookNameTaken
		}

		if err != nil {
			return fmt.Errorf("creating hook: %w", err)
		}

		return setHookChannels(ctx, q, id, params.ChannelIDs)
	})
	if err != nil {
		return Hook{}, "", err
	}

	hook, err := s.hook(ctx, project.ID, id)
	if err != nil {
		return Hook{}, "", err
	}

	return hook, token, nil
}

// UpdateHook renames a hook, turns it on or off or changes its channels.
func (s *Service) UpdateHook(
	ctx context.Context,
	serverID uuid.UUID,
	name string,
	hookID uuid.UUID,
	update HookUpdate,
) (Hook, error) {
	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return Hook{}, err
	}

	err = store.InTx(ctx, s.pool, func(q *store.Queries) error {
		row, err := q.GetComposeHook(ctx, store.GetComposeHookParams{ID: hookID, ProjectID: project.ID})
		if store.IsNotFound(err) {
			return ErrHookNotFound
		}

		if err != nil {
			return fmt.Errorf("getting hook: %w", err)
		}

		params := store.UpdateComposeHookParams{ID: row.ID, ProjectID: project.ID, Name: row.Name, IsEnabled: row.IsEnabled}

		if update.Name != nil {
			params.Name, err = checkHookName(*update.Name)
			if err != nil {
				return err
			}
		}

		if update.IsEnabled != nil {
			params.IsEnabled = *update.IsEnabled
		}

		_, err = q.UpdateComposeHook(ctx, params)
		if store.IsUniqueViolation(err) {
			return ErrHookNameTaken
		}

		if err != nil {
			return fmt.Errorf("updating hook: %w", err)
		}

		if update.ChannelIDs == nil {
			return nil
		}

		if err := q.ClearComposeHookChannels(ctx, row.ID); err != nil {
			return fmt.Errorf("clearing hook channels: %w", err)
		}

		return setHookChannels(ctx, q, row.ID, *update.ChannelIDs)
	})
	if err != nil {
		return Hook{}, err
	}

	return s.hook(ctx, project.ID, hookID)
}

// DeleteHook removes a hook. Its runs stay, with its name.
func (s *Service) DeleteHook(ctx context.Context, serverID uuid.UUID, name string, hookID uuid.UUID) error {
	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return err
	}

	deleted, err := s.queries.DeleteComposeHook(ctx, store.DeleteComposeHookParams{ID: hookID, ProjectID: project.ID})
	if err != nil {
		return fmt.Errorf("deleting hook: %w", err)
	}

	if deleted == 0 {
		return ErrHookNotFound
	}

	return nil
}

// RotateHook gives a hook a new secret; the old one stops working at once.
// It returns the hook and the new secret, which is not stored.
func (s *Service) RotateHook(ctx context.Context, serverID uuid.UUID, name string, hookID uuid.UUID) (Hook, string, error) {
	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return Hook{}, "", err
	}

	token, hash, err := secret.NewToken()
	if err != nil {
		return Hook{}, "", fmt.Errorf("generating hook secret: %w", err)
	}

	_, err = s.queries.SetComposeHookSecret(ctx, store.SetComposeHookSecretParams{
		ID: hookID, ProjectID: project.ID, SecretHash: hash,
	})
	if store.IsNotFound(err) {
		return Hook{}, "", ErrHookNotFound
	}

	if err != nil {
		return Hook{}, "", fmt.Errorf("setting hook secret: %w", err)
	}

	hook, err := s.hook(ctx, project.ID, hookID)
	if err != nil {
		return Hook{}, "", err
	}

	return hook, token, nil
}

// CallHook asks for a deploy of the project whose hook has token as its
// secret. The call it returns names the hook whenever there is one, also
// with an error. The deploy runs in the background, after any action that runs
// for the project; one that waits already serves this call too.
//
// It returns ErrHookNotFound for an unknown secret and for a hook that is
// turned off, and ErrTooManyCalls when the hook is called too often.
func (s *Service) CallHook(ctx context.Context, token string) (HookCall, error) {
	row, err := s.queries.GetComposeHookBySecret(ctx, secret.HashToken(token))
	if store.IsNotFound(err) {
		return HookCall{}, ErrHookNotFound
	}

	if err != nil {
		return HookCall{}, fmt.Errorf("getting hook: %w", err)
	}

	hook := row.ComposeHook
	if !hook.IsEnabled {
		return HookCall{}, ErrHookNotFound
	}

	call := HookCall{
		HookID:      hook.ID,
		HookName:    hook.Name,
		ProjectName: row.ProjectName,
		ServerID:    row.ServerID,
		GroupID:     row.GroupID,
	}

	if !s.calls.allow(hook.ID, time.Now()) {
		return call, ErrTooManyCalls
	}

	call.RunID, err = s.queueRun(ctx, hook)
	if err != nil {
		return call, err
	}

	// The run names the hook that added it. This one may have joined a run
	// of another hook, and is told of its failure all the same.
	s.askers.add(call.RunID, hook.ID, hook.Name, time.Now())

	select {
	case s.wake <- hook.ProjectID:
	default:
		// Run's next sweep finds the run.
	}

	return call, nil
}

// queueRun adds a waiting run for a hook, or returns the one that waits.
func (s *Service) queueRun(ctx context.Context, hook store.ComposeHook) (uuid.UUID, error) {
	// A run another call added at the same moment may not be seen at the
	// first try; the second sees it.
	for range 2 {
		id, err := uuid.NewV7()
		if err != nil {
			return uuid.Nil, fmt.Errorf("generating run id: %w", err)
		}

		runID, err := s.queries.QueueComposeRun(ctx, store.QueueComposeRunParams{
			ID:        id,
			ProjectID: hook.ProjectID,
			HookID:    &hook.ID,
			HookName:  &hook.Name,
		})
		if store.IsNotFound(err) {
			continue
		}

		if err != nil {
			return uuid.Nil, fmt.Errorf("queueing run: %w", err)
		}

		return runID, nil
	}

	return uuid.Nil, errors.New("compose: queueing run: the waiting run went away")
}

// Run deploys for hook calls until ctx is cancelled: one run per project at
// a time, after any action of the dashboard. It also deletes runs older
// than 90 days.
func (s *Service) Run(ctx context.Context) {
	workers := &dispatcher{
		service: s,
		done:    make(chan uuid.UUID),
		active:  map[uuid.UUID]bool{},
		again:   map[uuid.UUID]bool{},
	}
	// Runs last: the workers start the messages it waits for.
	defer s.notifying.Wait()
	defer workers.wait()

	workers.sweep(ctx)
	s.prune(ctx)

	sweeps := time.NewTicker(sweepInterval)
	defer sweeps.Stop()

	prunes := time.NewTicker(pruneInterval)
	defer prunes.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case projectID := <-s.wake:
			workers.start(ctx, projectID)
		case projectID := <-workers.done:
			workers.finished(ctx, projectID)
		case <-sweeps.C:
			workers.sweep(ctx)
		case <-prunes.C:
			s.prune(ctx)
		}
	}
}

// dispatcher keeps one worker per project with waiting runs. Only Run's
// goroutine uses it.
type dispatcher struct {
	service *Service
	workers sync.WaitGroup
	done    chan uuid.UUID
	active  map[uuid.UUID]bool
	// again holds projects woken while their worker ran: the worker may
	// have looked for a waiting run just before the call added it.
	again map[uuid.UUID]bool
}

func (d *dispatcher) start(ctx context.Context, projectID uuid.UUID) {
	if d.active[projectID] {
		d.again[projectID] = true

		return
	}

	d.active[projectID] = true

	d.workers.Go(func() {
		d.service.work(ctx, projectID)

		select {
		case d.done <- projectID:
		case <-ctx.Done():
		}
	})
}

func (d *dispatcher) finished(ctx context.Context, projectID uuid.UUID) {
	delete(d.active, projectID)

	if d.again[projectID] {
		delete(d.again, projectID)
		d.start(ctx, projectID)
	}
}

// sweep starts a worker for every project with a waiting run.
func (d *dispatcher) sweep(ctx context.Context) {
	projects, err := d.service.queries.ListProjectsWithWaitingRuns(ctx)
	if err != nil {
		if ctx.Err() == nil {
			d.service.logger.ErrorContext(ctx, "listing waiting compose runs", slog.Any("error", err))
		}

		return
	}

	for _, projectID := range projects {
		d.start(ctx, projectID)
	}

	d.service.calls.forget(time.Now())
	d.service.askers.forget(time.Now())
}

func (d *dispatcher) wait() {
	d.workers.Wait()
}

// prune deletes the runs that ended more than runRetention ago.
func (s *Service) prune(ctx context.Context) {
	pruned, err := s.queries.PruneComposeRuns(ctx, time.Now().Add(-runRetention))

	switch {
	case err != nil && ctx.Err() == nil:
		s.logger.ErrorContext(ctx, "deleting old compose runs", slog.Any("error", err))
	case pruned > 0:
		s.logger.InfoContext(ctx, "deleted old compose runs", slog.Int64("runs", pruned))
	}
}

// work runs the waiting runs of a project until none waits.
func (s *Service) work(ctx context.Context, projectID uuid.UUID) {
	for ctx.Err() == nil {
		failure, hasRun := s.runWaiting(ctx, projectID)
		if !hasRun {
			return
		}

		if failure != nil {
			// Not waited for: a channel that does not answer is tried
			// again for a while, and the project's next run is not kept
			// waiting for that.
			s.notifying.Go(func() { s.notify(ctx, failure) })
		}
	}
}

// failedRun is a hook's run that failed, for the channels of the hooks
// that asked for it.
type failedRun struct {
	hookIDs []uuid.UUID
	failure DeployFailure
}

// runWaiting runs the run of a project that waits, once no other action
// runs for it. hasRun is false when none waited. failure is set when the
// run failed and has a hook to tell.
func (s *Service) runWaiting(ctx context.Context, projectID uuid.UUID) (failure *failedRun, hasRun bool) {
	row, err := s.queries.GetProjectForRun(ctx, projectID)
	if err != nil {
		// A removed project took its runs with it.
		if !store.IsNotFound(err) && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "getting the project of a compose run", slog.Any("error", err))
		}

		return nil, false
	}

	project := row.Project
	target := Target{ServerID: project.ServerID, GroupID: row.GroupID}

	unlock, err := s.waitLock(ctx, project.ServerID, project.Name)
	if err != nil {
		return nil, false
	}
	defer unlock()

	if err := s.endLeftover(ctx, projectID); err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "ending the leftover runs of a project", slog.Any("error", err))
		}

		return nil, false
	}

	run, err := s.queries.StartWaitingComposeRun(ctx, projectID)
	if err != nil {
		if !store.IsNotFound(err) && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "starting a compose run", slog.Any("error", err))
		}

		return nil, false
	}

	// Read again under the lock: an action that ran meanwhile may have
	// deployed another version.
	current, err := s.queries.GetProjectByName(ctx, store.GetProjectByNameParams{ServerID: project.ServerID, Name: project.Name})
	if err != nil {
		current = project
	}

	runErr := s.execute(ctx, run.ID, nil, func(output OutputFunc) error {
		return s.deployCurrent(ctx, target, current, run.ID, output)
	})

	return s.failureOf(ctx, row, run, runErr), true
}

// failureOf returns what to tell of a run that ended with runErr, and the
// hooks whose channels to tell: nil when it did not fail or no hook asked
// for it. It forgets who asked.
func (s *Service) failureOf(ctx context.Context, row store.GetProjectForRunRow, run store.ComposeRun, runErr error) *failedRun {
	// Taken when the run has ended: a call that joined it just as it
	// started is in there too.
	asked := s.askers.take(run.ID)

	if runErr == nil {
		return nil
	}

	// After a restart of Kaze only the run itself says who asked.
	if run.HookID != nil {
		asked[*run.HookID] = derefString(run.HookName)
	}

	if len(asked) == 0 {
		return nil
	}

	hookIDs := slices.Collect(maps.Keys(asked))
	names := slices.Sorted(maps.Values(asked))

	return &failedRun{
		hookIDs: hookIDs,
		failure: DeployFailure{
			ServerID:   row.Project.ServerID,
			ServerName: row.ServerName,
			Project:    row.Project.Name,
			Hook:       strings.Join(names, ", "),
			Message:    failureMessage(s.outcome(ctx, runErr)),
		},
	}
}

// deployCurrent pulls the images of the project's current version and
// deploys it again, as the dashboard's Pull and Deploy buttons do.
func (s *Service) deployCurrent(ctx context.Context, target Target, project store.Project, runID uuid.UUID, output OutputFunc) error {
	if project.CurrentVersionID == nil {
		return errNoVersion
	}

	row, err := s.version(ctx, project, 0)
	if err != nil {
		return err
	}

	if err := s.queries.SetComposeRunVersion(ctx, store.SetComposeRunVersionParams{ID: runID, VersionID: &row.ID}); err != nil {
		return fmt.Errorf("recording the version of a run: %w", err)
	}

	files, err := s.open(row)
	if err != nil {
		return err
	}

	header := tunnel.CommandHeader{Name: tunnel.CommandComposePull, Project: project.Name}
	if err := s.run(ctx, target, header, files, output, nil); err != nil {
		return err
	}

	_, err = s.deployVersion(ctx, target, project.Name, row, files, output)

	return err
}

// notify tells the channels of the hooks that asked for a failed run. A
// channel of several of them is told once.
func (s *Service) notify(ctx context.Context, failed *failedRun) {
	if s.notifier == nil {
		return
	}

	var channelIDs []uuid.UUID

	for _, hookID := range failed.hookIDs {
		ids, err := s.queries.ListChannelIDsOfComposeHook(ctx, hookID)
		if err != nil {
			if ctx.Err() == nil {
				s.logger.ErrorContext(ctx, "listing the channels of a hook", slog.Any("error", err))
			}

			return
		}

		for _, id := range ids {
			if !slices.Contains(channelIDs, id) {
				channelIDs = append(channelIDs, id)
			}
		}
	}

	if len(channelIDs) > 0 {
		s.notifier.NotifyDeployFailed(ctx, channelIDs, failed.failure)
	}
}

// failureMessage says in a sentence how a failed run ended.
func failureMessage(exitCode *int32, reason *string) string {
	if reason != nil {
		return *reason
	}

	if exitCode != nil {
		return fmt.Sprintf("docker compose exited with code %d.", *exitCode)
	}

	return reasonUnexplained
}

// hook returns one hook of a project, with its channels.
func (s *Service) hook(ctx context.Context, projectID, hookID uuid.UUID) (Hook, error) {
	row, err := s.queries.GetComposeHook(ctx, store.GetComposeHookParams{ID: hookID, ProjectID: projectID})
	if store.IsNotFound(err) {
		return Hook{}, ErrHookNotFound
	}

	if err != nil {
		return Hook{}, fmt.Errorf("getting hook: %w", err)
	}

	links, err := s.queries.ListComposeHookChannels(ctx, projectID)
	if err != nil {
		return Hook{}, fmt.Errorf("listing hook channels: %w", err)
	}

	var channels []HookChannel

	for _, link := range links {
		if link.HookID == hookID {
			channels = append(channels, HookChannel{ID: link.ID, Name: link.Name})
		}
	}

	return toHook(row, channels), nil
}

// setHookChannels gives a hook the channels; it has none before.
func setHookChannels(ctx context.Context, q *store.Queries, hookID uuid.UUID, channelIDs []uuid.UUID) error {
	unique := map[uuid.UUID]bool{}
	for _, id := range channelIDs {
		unique[id] = true
	}

	if len(unique) == 0 {
		return nil
	}

	if len(unique) > maxHookChannels {
		return ErrUnknownChannel
	}

	ids := make([]uuid.UUID, 0, len(unique))
	for id := range unique {
		ids = append(ids, id)
	}

	found, err := q.CountAlertChannelsByIDs(ctx, ids)
	if err != nil {
		return fmt.Errorf("counting alert channels: %w", err)
	}

	if found != int64(len(ids)) {
		return ErrUnknownChannel
	}

	err = q.AddComposeHookChannels(ctx, store.AddComposeHookChannelsParams{HookID: hookID, ChannelIds: ids})
	if store.IsForeignKeyViolation(err) {
		// A channel was removed meanwhile.
		return ErrUnknownChannel
	}

	if err != nil {
		return fmt.Errorf("adding hook channels: %w", err)
	}

	return nil
}

// checkHookName returns a hook's name without surrounding spaces, or
// ErrInvalidHookName.
func checkHookName(name string) (string, error) {
	name = strings.TrimSpace(name)

	if name == "" || utf8.RuneCountInString(name) > maxHookName {
		return "", ErrInvalidHookName
	}

	return name, nil
}

func toHook(row store.ComposeHook, channels []HookChannel) Hook {
	if channels == nil {
		channels = []HookChannel{}
	}

	return Hook{
		ID:        row.ID,
		Name:      row.Name,
		IsEnabled: row.IsEnabled,
		Channels:  channels,
		CreatedBy: row.CreatedBy,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
}

// askers remembers which hooks asked for each run that waits or runs, so
// that all of them hear of its failure and not only the one that added it.
//
// It is kept in memory: a run that waited through a restart of Kaze tells
// only the hook it names.
type askers struct {
	mu    sync.Mutex
	byRun map[uuid.UUID]runAskers
}

type runAskers struct {
	since time.Time
	// hooks maps the ID of each hook that asked to its name.
	hooks map[uuid.UUID]string
}

// add notes that a hook asked for a run.
func (a *askers) add(runID, hookID uuid.UUID, hookName string, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.byRun == nil {
		a.byRun = map[uuid.UUID]runAskers{}
	}

	asked, isKnown := a.byRun[runID]
	if !isKnown {
		asked = runAskers{since: now, hooks: map[uuid.UUID]string{}}
		a.byRun[runID] = asked
	}

	asked.hooks[hookID] = hookName
}

// take returns the hooks that asked for a run, by ID with their names, and
// forgets them. It is never nil.
func (a *askers) take(runID uuid.UUID) map[uuid.UUID]string {
	a.mu.Lock()
	defer a.mu.Unlock()

	asked := a.byRun[runID].hooks
	delete(a.byRun, runID)

	if asked == nil {
		asked = map[uuid.UUID]string{}
	}

	return asked
}

// forget drops the runs nobody took for askersKept.
func (a *askers) forget(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()

	for runID, asked := range a.byRun {
		if now.Sub(asked.since) >= askersKept {
			delete(a.byRun, runID)
		}
	}
}

// callCounter counts the calls of each hook in the current minute.
type callCounter struct {
	mu     sync.Mutex
	counts map[uuid.UUID]callWindow
}

type callWindow struct {
	start time.Time
	count int
}

// allow counts a call of a hook and says whether it is within the limit.
func (c *callCounter) allow(hookID uuid.UUID, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	window := c.counts[hookID]
	if now.Sub(window.start) >= time.Minute {
		window = callWindow{start: now}
	}

	window.count++
	c.counts[hookID] = window

	return window.count <= hookCallsPerMinute
}

// forget drops the windows that are over.
func (c *callCounter) forget(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for hookID, window := range c.counts {
		if now.Sub(window.start) >= time.Minute {
			delete(c.counts, hookID)
		}
	}
}
