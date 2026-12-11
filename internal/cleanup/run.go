package cleanup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kychongdev/kaze/internal/clamp"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/store"
)

// AuditAction is what each run on a server is written to the audit log as.
const AuditAction = "docker.scheduled_prune"

const (
	// runRetention is how long a run is kept.
	runRetention = 90 * 24 * time.Hour
	// pruneInterval is how often old runs are deleted.
	pruneInterval = time.Hour
	// maxWorkers is how many servers are cleaned up at the same time.
	maxWorkers = 4
	// maxListedRuns is the most runs one page lists.
	maxListedRuns = 200
	// defaultListedRuns is how many runs a page lists unless asked.
	defaultListedRuns = 50
	// maxNames is how many names of each kind a run keeps.
	maxNames = 200
	// maxFailures is how many failures a run keeps.
	maxFailures = 50
	// previewTimeout is how long a preview waits for one server, and
	// previewLimit how long for all of them: a preview answers well within
	// the minute the HTTP server gives it.
	previewTimeout = 20 * time.Second
	previewLimit   = 45 * time.Second
)

// Why a server was left out of a run from "Clean up now".
const (
	reasonOffline   = "The server is offline."
	reasonUncovered = "The plan does not cover this server anymore."
	// reasonTooLong is a server's preview when the preview as a whole ran
	// out of time.
	reasonTooLong = "Kaze stopped waiting for this server: the preview took too long."
)

// Why a run could not finish, as the dashboard shows it.
const (
	reasonStopped     = "Kaze stopped during the run. Some things may have been removed."
	reasonUnexplained = "The run failed. Kaze's log says why."
)

// Removed names what a run removed.
type Removed struct {
	Containers []string `json:"containers,omitempty"`
	Images     []string `json:"images,omitempty"`
	Networks   []string `json:"networks,omitempty"`
	// BuildCache counts the build cache entries removed.
	BuildCache int `json:"build_cache,omitempty"`
}

// Run is one run of a plan on one server.
type Run struct {
	ID          uuid.UUID
	PlanID      *uuid.UUID
	PlanName    string
	ServerID    *uuid.UUID
	ServerName  string
	GroupID     *uuid.UUID
	Trigger     string
	UserID      *uuid.UUID
	RequestedAt time.Time
	// StartedAt is nil while the run waits for its server.
	StartedAt *time.Time
	EndedAt   *time.Time
	Removed   Removed
	// SpaceReclaimed is in bytes.
	SpaceReclaimed int64
	// Failures say what could not be removed.
	Failures []string
	// Error says why the run as a whole failed.
	Error *string
}

// RunFilter narrows down ListRuns.
type RunFilter struct {
	AllGroups bool
	GroupIDs  []uuid.UUID
	PlanID    *uuid.UUID
	BeforeID  *uuid.UUID
	Limit     int
}

// ServerPreview is what a plan would remove from one server now.
type ServerPreview struct {
	ServerID   uuid.UUID
	ServerName string
	// Error says why the server could not be looked at, such as that it is
	// offline; Unused is empty then.
	Error  string
	Unused docker.Unused
}

// Run sweeps for due plans and waiting runs until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	defer s.workers.Wait()

	s.sweepOnce(ctx)
	s.prune(ctx)

	sweeps := time.NewTicker(s.sweep)
	defer sweeps.Stop()

	prunes := time.NewTicker(pruneInterval)
	defer prunes.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-sweeps.C:
		case <-prunes.C:
			s.prune(ctx)

			continue
		}

		s.sweepOnce(ctx)
	}
}

// Swept returns a channel that is closed after the next sweep ends, for
// tests.
func (s *Service) Swept() <-chan struct{} {
	s.sweptMu.Lock()
	defer s.sweptMu.Unlock()

	return s.swept
}

func (s *Service) markSwept() {
	s.sweptMu.Lock()
	defer s.sweptMu.Unlock()

	close(s.swept)
	s.swept = make(chan struct{})
}

func (s *Service) sweepOnce(ctx context.Context) {
	defer s.markSwept()

	if err := s.queueDue(ctx); err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "queueing due cleanup plans failed", slog.Any("error", err))
	}

	if err := s.startWaiting(ctx); err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "starting cleanup runs failed", slog.Any("error", err))
	}
}

// EndInterrupted ends the runs that were running when Kaze stopped. Call
// it when Kaze starts, before Run.
func (s *Service) EndInterrupted(ctx context.Context) (int64, error) {
	reason := reasonStopped

	ended, err := s.queries.EndInterruptedCleanupRuns(ctx, &reason)
	if err != nil {
		return 0, fmt.Errorf("ending interrupted cleanup runs: %w", err)
	}

	return ended, nil
}

// queueDue adds a waiting run on each server of every plan whose time has
// come, and moves the plan on to its next time. A plan whose time came
// several times while Kaze was away runs once.
func (s *Service) queueDue(ctx context.Context) error {
	now := s.now()

	plans, err := s.queries.ListDueCleanupPlans(ctx, now)
	if err != nil {
		return fmt.Errorf("listing due cleanup plans: %w", err)
	}

	for _, row := range plans {
		plan := toPlan(row, nil)

		if _, err := s.queue(ctx, plan, TriggerSchedule, nil); err != nil {
			return err
		}

		err := s.queries.SetCleanupPlanNextRun(ctx, store.SetCleanupPlanNextRunParams{
			ID:        plan.ID,
			NextRunAt: NextRun(plan.PlanParams, now, s.location),
		})
		if err != nil {
			return fmt.Errorf("moving a cleanup plan on: %w", err)
		}
	}

	return nil
}

// RunRequest is a run from "Clean up now", after a preview.
type RunRequest struct {
	PlanID uuid.UUID
	// PlanUpdatedAt is the plan's UpdatedAt the preview was made for.
	PlanUpdatedAt time.Time
	// ServerIDs are the servers the preview showed.
	ServerIDs []uuid.UUID
	UserID    *uuid.UUID
}

// LeftOut is a server a run from "Clean up now" did not go to.
type LeftOut struct {
	ServerID   uuid.UUID
	ServerName string
	Reason     string
}

// Started is what "Clean up now" did.
type Started struct {
	// Runs were queued: a server the plan waits for already is not queued
	// again.
	Runs []Run
	// Waiting are the servers whose run waits for another job there.
	Waiting []uuid.UUID
	LeftOut []LeftOut
}

// RunNow queues a run of a plan now on the servers of its preview that
// the plan still covers and that are online. A plan changed since its
// preview is ErrChangedSincePreview.
func (s *Service) RunNow(ctx context.Context, request RunRequest) (Started, error) {
	plan, err := s.GetPlan(ctx, request.PlanID)
	if err != nil {
		return Started{}, err
	}

	if !plan.UpdatedAt.Equal(request.PlanUpdatedAt) {
		return Started{}, ErrChangedSincePreview
	}

	covered, err := s.ServersOf(ctx, plan.PlanParams)
	if err != nil {
		return Started{}, err
	}

	byID := make(map[uuid.UUID]fleet.Server, len(covered))
	for _, server := range covered {
		byID[server.ID] = server
	}

	var (
		started Started
		servers []fleet.Server
	)

	for _, id := range uniqueIDs(request.ServerIDs) {
		server, isCovered := byID[id]

		switch {
		case !isCovered:
			started.LeftOut = append(started.LeftOut, LeftOut{ServerID: id, Reason: reasonUncovered})
		case s.agents.Status(id) != hub.StatusOnline:
			started.LeftOut = append(started.LeftOut, LeftOut{ServerID: id, ServerName: server.Name, Reason: reasonOffline})
		default:
			servers = append(servers, server)
		}
	}

	started.Runs, err = s.queueOn(ctx, plan, servers, TriggerManual, request.UserID)
	if err != nil {
		return Started{}, err
	}

	for _, server := range servers {
		if s.isBusy(server.ID) {
			started.Waiting = append(started.Waiting, server.ID)
		}
	}

	select {
	case s.wake <- struct{}{}:
	default:
	}

	return started, nil
}

// CancelRun drops a run that waits for its server. A run that started is
// ErrStarted.
func (s *Service) CancelRun(ctx context.Context, runID uuid.UUID) error {
	deleted, err := s.queries.CancelWaitingCleanupRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("cancelling cleanup run: %w", err)
	}

	if deleted > 0 {
		return nil
	}

	if _, err := s.queries.GetCleanupRun(ctx, runID); err != nil {
		return notFoundOr(err, "getting cleanup run")
	}

	return ErrStarted
}

// GetRun returns one run.
func (s *Service) GetRun(ctx context.Context, runID uuid.UUID) (Run, error) {
	row, err := s.queries.GetCleanupRun(ctx, runID)
	if err != nil {
		return Run{}, notFoundOr(err, "getting cleanup run")
	}

	return toRun(row), nil
}

// isBusy reports whether a run on a server would wait now: a cleanup or
// another job runs there.
func (s *Service) isBusy(serverID uuid.UUID) bool {
	s.runningMu.Lock()
	isRunning := s.running[serverID]
	s.runningMu.Unlock()

	return isRunning || s.jobs.IsBusy(serverID)
}

func uniqueIDs(ids []uuid.UUID) []uuid.UUID {
	seen := make(map[uuid.UUID]bool, len(ids))
	result := make([]uuid.UUID, 0, len(ids))

	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			result = append(result, id)
		}
	}

	return result
}

func (s *Service) queue(ctx context.Context, plan Plan, trigger string, userID *uuid.UUID) ([]Run, error) {
	servers, err := s.ServersOf(ctx, plan.PlanParams)
	if err != nil {
		return nil, err
	}

	return s.queueOn(ctx, plan, servers, trigger, userID)
}

func (s *Service) queueOn(ctx context.Context, plan Plan, servers []fleet.Server, trigger string, userID *uuid.UUID) ([]Run, error) {
	runs := make([]Run, 0, len(servers))

	for _, server := range servers {
		row, err := s.queries.QueueCleanupRun(ctx, store.QueueCleanupRunParams{
			ID:         uuid.Must(uuid.NewV7()),
			PlanID:     &plan.ID,
			PlanName:   plan.Name,
			ServerID:   &server.ID,
			ServerName: server.Name,
			GroupID:    &server.GroupID,
			Trigger:    trigger,
			UserID:     userID,
		})
		if store.IsNotFound(err) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("queueing a cleanup run: %w", err)
		}

		runs = append(runs, toRun(row))
	}

	return runs, nil
}

// startWaiting starts the waiting runs of servers that are online and
// have no run going on.
func (s *Service) startWaiting(ctx context.Context) error {
	rows, err := s.queries.ListWaitingCleanupRuns(ctx)
	if err != nil {
		return fmt.Errorf("listing waiting cleanup runs: %w", err)
	}

	for _, row := range rows {
		if row.ServerID == nil || row.PlanID == nil {
			// The server or the plan went; nobody waits for this run.
			if err := s.queries.DeleteWaitingCleanupRun(ctx, row.ID); err != nil {
				return fmt.Errorf("dropping a waiting cleanup run: %w", err)
			}

			continue
		}

		if s.agents.Status(*row.ServerID) != hub.StatusOnline || !s.claim(*row.ServerID) {
			continue
		}

		// A backup, restore or Compose action on the server may have
		// stopped containers, or pulled images it has not started yet:
		// the run waits for it to end.
		done, isStarted := s.jobs.StartCleanup(*row.ServerID)
		if !isStarted {
			s.release(*row.ServerID)

			continue
		}

		s.workers.Go(func() {
			defer s.release(*row.ServerID)
			defer done()

			s.runOne(ctx, row)
		})
	}

	return nil
}

// claim marks a server as being cleaned up. It is false when it is
// already, or when as many servers as may be are being cleaned up.
func (s *Service) claim(serverID uuid.UUID) bool {
	s.runningMu.Lock()
	defer s.runningMu.Unlock()

	if s.running[serverID] || len(s.running) >= maxWorkers {
		return false
	}

	s.running[serverID] = true

	return true
}

func (s *Service) release(serverID uuid.UUID) {
	s.runningMu.Lock()
	defer s.runningMu.Unlock()

	delete(s.running, serverID)
}

// runOne runs a waiting run, if the plan still covers its server.
func (s *Service) runOne(ctx context.Context, waiting store.CleanupRun) {
	plan, server, isWanted := s.prepare(ctx, waiting)
	if !isWanted {
		return
	}

	row, err := s.queries.StartCleanupRun(ctx, waiting.ID)
	if err != nil {
		if !store.IsNotFound(err) && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "starting a cleanup run", slog.Any("error", err))
		}

		return
	}

	run := toRun(row)
	result, runErr := s.execute(ctx, server.ID, plan)

	s.finish(ctx, &run, result, runErr)
	s.record(ctx, plan, server, run)

	if s.notifier != nil && (run.Error != nil || len(run.Failures) > 0) && len(plan.ChannelIDs) > 0 {
		s.notifier.NotifyCleanupFailed(context.WithoutCancel(ctx), plan.ChannelIDs, Failure{
			PlanName:   plan.Name,
			ServerID:   server.ID,
			ServerName: server.Name,
			Message:    failureMessage(run),
		})
	}
}

// prepare returns the plan and server of a waiting run. isWanted is false
// when the run should not go ahead: a run that nobody wants any more is
// dropped.
func (s *Service) prepare(ctx context.Context, waiting store.CleanupRun) (plan Plan, server fleet.Server, isWanted bool) {
	plan, err := s.GetPlan(ctx, *waiting.PlanID)
	if errors.Is(err, ErrNotFound) {
		s.drop(ctx, waiting.ID)

		return Plan{}, fleet.Server{}, false
	}

	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "getting the plan of a cleanup run", slog.Any("error", err))
		}

		return Plan{}, fleet.Server{}, false
	}

	server, isCovered, err := s.covers(ctx, plan, *waiting.ServerID)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "checking the server of a cleanup run", slog.Any("error", err))
		}

		return Plan{}, fleet.Server{}, false
	}

	if !isCovered || !plan.IsEnabled && waiting.Trigger == TriggerSchedule {
		s.drop(ctx, waiting.ID)

		return Plan{}, fleet.Server{}, false
	}

	return plan, server, true
}

func (s *Service) drop(ctx context.Context, runID uuid.UUID) {
	if err := s.queries.DeleteWaitingCleanupRun(ctx, runID); err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "dropping a waiting cleanup run", slog.Any("error", err))
	}
}

// covers reports whether a plan still covers a server, and returns it.
func (s *Service) covers(ctx context.Context, plan Plan, serverID uuid.UUID) (fleet.Server, bool, error) {
	server, err := s.fleet.GetServer(ctx, serverID)
	if errors.Is(err, fleet.ErrServerNotFound) {
		return fleet.Server{}, false, nil
	}

	if err != nil {
		return fleet.Server{}, false, fmt.Errorf("getting server: %w", err)
	}

	switch {
	case plan.ServerID != nil:
		return server, *plan.ServerID == server.ID, nil
	case plan.GroupID != nil:
		return server, *plan.GroupID == server.GroupID, nil
	default:
		return server, true, nil
	}
}

func (s *Service) execute(ctx context.Context, serverID uuid.UUID, plan Plan) (docker.CleanupResult, error) {
	ctx, cancel := context.WithTimeout(ctx, s.runLimit)
	defer cancel()

	rules, err := s.rulesFor(ctx, serverID, plan.PlanParams)
	if err != nil {
		return docker.CleanupResult{}, err
	}

	return s.docker.Cleanup(ctx, serverID, rules, s.now(), s.pause)
}

// rulesFor is what a plan removes from a server: the images its Compose
// projects run stay, and the images Kaze itself needs.
func (s *Service) rulesFor(ctx context.Context, serverID uuid.UUID, plan PlanParams) (docker.CleanupRules, error) {
	rules := plan.Rules()

	if rules.Images {
		kept, err := s.projects.CurrentImages(ctx, serverID)
		if err != nil {
			return docker.CleanupRules{}, err
		}

		rules.KeptImages = append(slices.Clone(s.kept), kept...)
	}

	return rules, nil
}

// finish writes down how a run ended.
func (s *Service) finish(ctx context.Context, run *Run, result docker.CleanupResult, runErr error) {
	run.Removed = Removed{
		Containers: names(result.Removed.Containers),
		Images:     names(result.Removed.Images),
		Networks:   names(result.Removed.Networks),
		BuildCache: result.Removed.BuildCacheRecords,
	}
	run.SpaceReclaimed = result.SpaceReclaimed
	run.Failures = result.Failures

	if len(run.Failures) > maxFailures {
		run.Failures = run.Failures[:maxFailures]
	}

	if runErr != nil {
		reason := s.reasonOf(ctx, runErr)
		run.Error = &reason
	}

	removed, _ := json.Marshal(run.Removed)   //nolint:errchkjson // strings and an int
	failures, _ := json.Marshal(run.Failures) //nolint:errchkjson // strings

	if run.Failures == nil {
		failures = []byte("[]")
	}

	ended := s.now()
	run.EndedAt = &ended

	err := s.queries.FinishCleanupRun(context.WithoutCancel(ctx), store.FinishCleanupRunParams{
		ID:             run.ID,
		Removed:        removed,
		SpaceReclaimed: run.SpaceReclaimed,
		Failures:       failures,
		Error:          run.Error,
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "writing down a cleanup run failed", slog.Any("error", err))
	}
}

// reasonOf is why a run failed, in words for the dashboard.
func (s *Service) reasonOf(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, docker.ErrOffline):
		return "The server went offline during the run."
	case ctx.Err() != nil:
		return reasonStopped
	case errors.Is(err, context.DeadlineExceeded):
		return "The run took longer than an hour and was stopped."
	}

	if dockerErr, ok := errors.AsType[*docker.Error](err); ok {
		return "Docker said: " + dockerErr.Message
	}

	s.logger.ErrorContext(ctx, "cleanup run failed", slog.Any("error", err))

	return reasonUnexplained
}

// record writes a run to the audit log, with the plan as the actor.
func (s *Service) record(ctx context.Context, plan Plan, server fleet.Server, run Run) {
	result := audit.ResultOK
	if run.Error != nil || len(run.Failures) > 0 {
		result = audit.ResultError
	}

	detail := map[string]any{
		"plan":            plan.Name,
		"trigger":         run.Trigger,
		"containers":      len(run.Removed.Containers),
		"images":          len(run.Removed.Images),
		"networks":        len(run.Removed.Networks),
		"build_cache":     run.Removed.BuildCache,
		"space_reclaimed": run.SpaceReclaimed,
		"failures":        len(run.Failures),
	}

	if run.Error != nil {
		detail["error"] = *run.Error
	}

	s.audit.Record(context.WithoutCancel(ctx), audit.Entry{
		UserID:   run.UserID,
		Action:   AuditAction,
		GroupID:  &server.GroupID,
		ServerID: &server.ID,
		Target:   "cleanup_plan:" + plan.ID.String(),
		Detail:   detail,
		Result:   result,
	})
}

// failureMessage says what went wrong in a run, for a notification.
func failureMessage(run Run) string {
	if run.Error != nil {
		return *run.Error
	}

	message := run.Failures[0]
	if len(run.Failures) > 1 {
		message += " (and " + strconv.Itoa(len(run.Failures)-1) + " more)"
	}

	return message
}

func names(items []docker.UnusedItem) []string {
	if len(items) == 0 {
		return nil
	}

	result := make([]string, 0, min(len(items), maxNames))
	for _, item := range items[:min(len(items), maxNames)] {
		result = append(result, item.Name)
	}

	return result
}

func (s *Service) prune(ctx context.Context) {
	deleted, err := s.queries.DeleteOldCleanupRuns(ctx, s.now().Add(-runRetention))
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "deleting old cleanup runs failed", slog.Any("error", err))
		}

		return
	}

	if deleted > 0 {
		s.logger.InfoContext(ctx, "deleted old cleanup runs", slog.Int64("runs", deleted))
	}
}

// ListRuns returns runs, newest first.
func (s *Service) ListRuns(ctx context.Context, filter RunFilter) ([]Run, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultListedRuns
	}

	params := store.ListCleanupRunsParams{
		AllGroups: filter.AllGroups,
		GroupIds:  filter.GroupIDs,
		PlanID:    filter.PlanID,
		MaxRows:   clamp.Int32(int64(min(limit, maxListedRuns))),
	}

	if params.GroupIds == nil {
		params.GroupIds = []uuid.UUID{}
	}

	if filter.BeforeID != nil {
		before, err := s.queries.GetCleanupRun(ctx, *filter.BeforeID)
		if err != nil {
			return nil, notFoundOr(err, "getting cleanup run")
		}

		params.BeforeRequestedAt = &before.RequestedAt
		params.BeforeID = &before.ID
	}

	rows, err := s.queries.ListCleanupRuns(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("listing cleanup runs: %w", err)
	}

	runs := make([]Run, 0, len(rows))
	for _, row := range rows {
		runs = append(runs, toRun(row))
	}

	return runs, nil
}

// Preview returns what a plan would remove from each of its servers now.
// Servers that are offline, or that did not answer in time, say so.
func (s *Service) Preview(ctx context.Context, plan PlanParams) ([]ServerPreview, error) {
	servers, err := s.ServersOf(ctx, plan)
	if err != nil {
		return nil, err
	}

	all, cancel := context.WithTimeout(ctx, previewLimit)
	defer cancel()

	previews := make([]ServerPreview, len(servers))
	limit := make(chan struct{}, maxWorkers)

	var wait sync.WaitGroup

	for i, server := range servers {
		previews[i] = ServerPreview{ServerID: server.ID, ServerName: server.Name}

		if s.agents.Status(server.ID) != hub.StatusOnline {
			previews[i].Error = "The server is offline. It is cleaned up when it is back."

			continue
		}

		wait.Go(func() {
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()

				previews[i].Unused, previews[i].Error = s.previewOne(all, server.ID, plan)
			case <-all.Done():
				previews[i].Error = reasonTooLong
			}
		})
	}

	wait.Wait()

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("previewing a cleanup plan: %w", err)
	}

	return previews, nil
}

func (s *Service) previewOne(all context.Context, serverID uuid.UUID, plan PlanParams) (docker.Unused, string) {
	ctx, cancel := context.WithTimeout(all, previewTimeout)
	defer cancel()

	rules, err := s.rulesFor(ctx, serverID, plan)
	if err == nil {
		var unused docker.Unused

		if unused, err = s.docker.FindUnused(ctx, serverID, rules, s.now()); err == nil {
			return unused, ""
		}
	}

	switch {
	case errors.Is(err, docker.ErrOffline):
		return docker.Unused{}, "The server is offline. It is cleaned up when it is back."
	case all.Err() != nil:
		return docker.Unused{}, reasonTooLong
	case errors.Is(err, context.DeadlineExceeded):
		return docker.Unused{}, "The server did not answer within 20 seconds."
	}

	if dockerErr, ok := errors.AsType[*docker.Error](err); ok {
		return docker.Unused{}, "Docker said: " + dockerErr.Message
	}

	if ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "previewing a cleanup plan failed", slog.Any("error", err))
	}

	return docker.Unused{}, "Kaze could not look at this server. Its log says why."
}

func toRun(row store.CleanupRun) Run {
	run := Run{
		ID:             row.ID,
		PlanID:         row.PlanID,
		PlanName:       row.PlanName,
		ServerID:       row.ServerID,
		ServerName:     row.ServerName,
		GroupID:        row.GroupID,
		Trigger:        row.Trigger,
		UserID:         row.UserID,
		RequestedAt:    row.RequestedAt,
		StartedAt:      row.StartedAt,
		EndedAt:        row.EndedAt,
		SpaceReclaimed: row.SpaceReclaimed,
		Failures:       []string{},
		Error:          row.Error,
	}

	// Both were written by finish; a run that never ended has the
	// defaults.
	_ = json.Unmarshal(row.Removed, &run.Removed)
	_ = json.Unmarshal(row.Failures, &run.Failures)

	if strings.TrimSpace(string(row.Failures)) == "" {
		run.Failures = []string{}
	}

	return run
}
