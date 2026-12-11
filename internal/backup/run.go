package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/bucket"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// AuditAction is what each run is written to the audit log as.
const AuditAction = "volume.backup"

// What started a run.
const (
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"
)

const (
	// runRetention is how long runs and restores are kept.
	runRetention = 90 * 24 * time.Hour
	// pruneInterval is how often old runs are deleted.
	pruneInterval = time.Hour
	// maxWorkers is how many plans run at the same time.
	maxWorkers = 4
	// maxListed is the most runs, backups or restores one page lists.
	maxListed = 200
	// defaultListed is how many one page lists unless asked.
	defaultListed = 50
	// deleteTimeout bounds deleting one old backup.
	deleteTimeout = time.Minute
	// projectLabel is the label Compose puts on a project's volumes.
	projectLabel = "com.docker.compose.project"
	// stampFormat names a backup by when it was made.
	stampFormat = "20060102T150405Z"
)

// Why a run could not finish, as the dashboard shows it.
const (
	reasonStopped     = "Kaze stopped during the run. The backup may not be complete."
	reasonUnexplained = "The run failed. Kaze's log says why."
	reasonTooOld      = "The agent on this server is too old to make backups. Upgrade it first."
	reasonNoAgent     = "Backups need a Kaze agent on the server."
)

// Run is one run of a plan.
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
	// Size is the bytes stored, over all volumes.
	Size int64
	// Failures say which volumes failed, and old backups that could not
	// be deleted.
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

// Wait waits for the runs and restores going on, for tests.
func (s *Service) Wait() {
	s.workers.Wait()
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
		s.logger.ErrorContext(ctx, "queueing due backup plans failed", slog.Any("error", err))
	}

	if err := s.startWaiting(ctx); err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "starting backup runs failed", slog.Any("error", err))
	}
}

// EndInterrupted ends the runs and restores that were going on when Kaze
// stopped. Call it when Kaze starts, before Run.
func (s *Service) EndInterrupted(ctx context.Context) error {
	reason := reasonStopped
	if _, err := s.queries.EndInterruptedBackupRuns(ctx, &reason); err != nil {
		return fmt.Errorf("ending interrupted backup runs: %w", err)
	}

	reason = "Kaze stopped during the restore. The volume may hold part of the backup."
	if _, err := s.queries.EndInterruptedBackupRestores(ctx, &reason); err != nil {
		return fmt.Errorf("ending interrupted restores: %w", err)
	}

	return nil
}

// queueDue adds a waiting run for every plan whose time has come, and
// moves the plan on to its next time. A plan whose time came several times
// while Kaze was away runs once.
func (s *Service) queueDue(ctx context.Context) error {
	now := s.now()

	rows, err := s.queries.ListDueBackupPlans(ctx, now)
	if err != nil {
		return fmt.Errorf("listing due backup plans: %w", err)
	}

	for _, row := range rows {
		plan, err := s.GetPlan(ctx, row.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}

		if err != nil {
			return err
		}

		if _, _, err := s.queue(ctx, plan, TriggerSchedule, nil); err != nil {
			return err
		}

		err = s.queries.SetBackupPlanNextRun(ctx, store.SetBackupPlanNextRunParams{
			ID:        plan.ID,
			NextRunAt: NextRun(plan.PlanParams, now, s.location),
		})
		if err != nil {
			return fmt.Errorf("moving a backup plan on: %w", err)
		}
	}

	return nil
}

// RunNow queues a run of a plan now. It returns false when the plan waits
// for its server already.
func (s *Service) RunNow(ctx context.Context, planID uuid.UUID, userID *uuid.UUID) (Run, bool, error) {
	plan, err := s.GetPlan(ctx, planID)
	if err != nil {
		return Run{}, false, err
	}

	run, isQueued, err := s.queue(ctx, plan, TriggerManual, userID)
	if err != nil || !isQueued {
		return run, isQueued, err
	}

	select {
	case s.wake <- struct{}{}:
	default:
	}

	return run, true, nil
}

func (s *Service) queue(ctx context.Context, plan Plan, trigger string, userID *uuid.UUID) (Run, bool, error) {
	row, err := s.queries.QueueBackupRun(ctx, store.QueueBackupRunParams{
		ID:         uuid.Must(uuid.NewV7()),
		PlanID:     &plan.ID,
		PlanName:   plan.Name,
		ServerID:   &plan.ServerID,
		ServerName: plan.ServerName,
		GroupID:    &plan.GroupID,
		Trigger:    trigger,
		UserID:     userID,
	})
	if store.IsNotFound(err) {
		return Run{}, false, nil
	}

	if err != nil {
		return Run{}, false, fmt.Errorf("queueing a backup run: %w", err)
	}

	return toRun(row), true, nil
}

// startWaiting starts the waiting runs of servers that are online and
// have no run going on.
func (s *Service) startWaiting(ctx context.Context) error {
	rows, err := s.queries.ListWaitingBackupRuns(ctx)
	if err != nil {
		return fmt.Errorf("listing waiting backup runs: %w", err)
	}

	for _, row := range rows {
		if row.ServerID == nil || row.PlanID == nil {
			// The server or the plan went; nobody waits for this run.
			s.drop(ctx, row.ID)

			continue
		}

		if s.agents.Status(*row.ServerID) != hub.StatusOnline || !s.claim(*row.ServerID) {
			continue
		}

		// A cleanup that runs on the server could remove the containers
		// a backup stops: the run waits for it.
		done, isStarted := s.jobs.Start(*row.ServerID)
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

// claim marks a server as being backed up. It is false when it is
// already, or when as many plans as may be are running.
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

func (s *Service) drop(ctx context.Context, runID uuid.UUID) {
	if err := s.queries.DeleteWaitingBackupRun(ctx, runID); err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "dropping a waiting backup run", slog.Any("error", err))
	}
}

// runOne runs a waiting run, if its plan still wants it.
func (s *Service) runOne(ctx context.Context, waiting store.BackupRun) {
	plan, err := s.GetPlan(ctx, *waiting.PlanID)
	if errors.Is(err, ErrNotFound) {
		s.drop(ctx, waiting.ID)

		return
	}

	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "getting the plan of a backup run", slog.Any("error", err))
		}

		return
	}

	if plan.ServerID != *waiting.ServerID || !plan.IsEnabled && waiting.Trigger == TriggerSchedule {
		s.drop(ctx, waiting.ID)

		return
	}

	row, err := s.queries.StartBackupRun(ctx, waiting.ID)
	if err != nil {
		if !store.IsNotFound(err) && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "starting a backup run", slog.Any("error", err))
		}

		return
	}

	run := toRun(row)

	made, failures, runErr := s.execute(ctx, plan, run)
	failures = append(failures, s.applyRetention(ctx, plan, made)...)
	run.Failures = failures

	s.finish(ctx, &run, made, runErr)
	s.record(ctx, plan, run, len(made))
	s.notify(ctx, plan, run)
}

// notify tells the plan's channels about a run that failed.
func (s *Service) notify(ctx context.Context, plan Plan, run Run) {
	if s.notifier == nil || run.Error == nil && len(run.Failures) == 0 || len(plan.ChannelIDs) == 0 {
		return
	}

	s.notifier.NotifyBackupFailed(context.WithoutCancel(ctx), plan.ChannelIDs, Failure{
		PlanName:   plan.Name,
		ServerID:   plan.ServerID,
		ServerName: plan.ServerName,
		Message:    failureMessage(run),
	})
}

// made is a backup a run stored.
type made struct {
	volume string
	key    string
	size   int64
}

// execute asks the agent to copy the plan's volumes, and writes down each
// backup it stored. Volumes that failed are in the run's failures.
func (s *Service) execute(ctx context.Context, plan Plan, run Run) (stored []made, failures []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.runLimit)
	defer cancel()

	header, err := s.headerFor(ctx, plan)
	if err != nil {
		return nil, nil, err
	}

	result, err := askAgent(ctx, func() (net.Conn, error) {
		return s.agents.OpenBackup(ctx, plan.ServerID, header)
	}, tunnel.ReadBackupResult)
	if err != nil {
		return nil, nil, err
	}

	for i, volume := range result.Volumes {
		if i >= len(header.Volumes) || volume.Volume != header.Volumes[i].Volume {
			return stored, failures, errors.New("backup: the agent answered for other volumes than it was asked")
		}

		if volume.Error != "" {
			failures = append(failures, volume.Volume+": "+volume.Error)

			continue
		}

		backup := made{volume: volume.Volume, key: header.Volumes[i].Key, size: volume.Size}

		if err := s.addBackup(ctx, plan, run, backup); err != nil {
			return stored, failures, err
		}

		stored = append(stored, backup)
	}

	if result.Error != "" {
		return stored, failures, &agentError{message: result.Error}
	}

	return stored, failures, nil
}

// headerFor is what the agent is asked to do for a plan.
func (s *Service) headerFor(ctx context.Context, plan Plan) (tunnel.BackupHeader, error) {
	version, isConnected := s.agents.Protocol(plan.ServerID)

	switch {
	case !isConnected:
		return tunnel.BackupHeader{}, docker.ErrOffline
	case version < tunnel.ProtocolBackups:
		return tunnel.BackupHeader{}, errTooOld
	}

	destination, storage, _, err := s.openDestination(ctx, plan.DestinationID)
	if err != nil {
		return tunnel.BackupHeader{}, err
	}

	volumes, err := s.volumesOf(ctx, plan)
	if err != nil {
		return tunnel.BackupHeader{}, err
	}

	stamp := s.now().UTC().Format(stampFormat)
	header := tunnel.BackupHeader{
		Storage:     storage,
		Recipient:   destination.Recipient,
		Mode:        plan.Mode,
		HelperImage: s.helperImage,
	}

	if plan.Mode == ModeCommand {
		header.Container, header.Command = *plan.Container, *plan.Command
	}

	for _, volume := range volumes {
		header.Volumes = append(header.Volumes, tunnel.BackupVolume{
			Volume: volume,
			Key:    bucket.Join(destination.Prefix, plan.ServerID.String(), volume, stamp+bucket.Extension),
		})
	}

	return header, nil
}

// askAgent opens a stream with open and waits for the agent's answer,
// read with read. The work is cancelled on the agent when ctx ends.
func askAgent[R any](ctx context.Context, open func() (net.Conn, error), read func(io.Reader) (R, error)) (R, error) {
	var none R

	stream, err := open()
	if err != nil {
		return none, err
	}

	defer func() { _ = stream.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()

	result, err := read(stream)
	if err != nil {
		if ctx.Err() != nil {
			return none, ctx.Err()
		}

		return none, fmt.Errorf("backup: reading the agent's answer: %w", err)
	}

	return result, nil
}

func (s *Service) addBackup(ctx context.Context, plan Plan, run Run, backup made) error {
	_, err := s.queries.AddBackup(context.WithoutCancel(ctx), store.AddBackupParams{
		ID:            uuid.Must(uuid.NewV7()),
		DestinationID: plan.DestinationID,
		PlanID:        &plan.ID,
		RunID:         &run.ID,
		ServerID:      &plan.ServerID,
		ServerName:    plan.ServerName,
		GroupID:       &plan.GroupID,
		Volume:        backup.volume,
		ObjectKey:     backup.key,
		Size:          backup.size,
	})
	if err != nil {
		return fmt.Errorf("writing down a backup: %w", err)
	}

	return nil
}

// volumesOf returns the volumes a plan copies: those it names, or those of
// its Compose project now.
func (s *Service) volumesOf(ctx context.Context, plan Plan) ([]string, error) {
	if plan.Project == nil {
		return plan.Volumes, nil
	}

	all, err := s.volumes.ListVolumes(ctx, plan.ServerID)
	if err != nil {
		return nil, err
	}

	var names []string

	for _, volume := range all {
		if volume.Labels[projectLabel] == *plan.Project {
			names = append(names, volume.Name)
		}
	}

	if len(names) == 0 {
		return nil, &agentError{message: "The Compose project " + *plan.Project + " has no volumes on this server."}
	}

	if len(names) > maxVolumes {
		names = names[:maxVolumes]
	}

	return names, nil
}

// applyRetention deletes the backups of each volume the run copied that
// the plan does not keep, and returns what could not be deleted.
func (s *Service) applyRetention(ctx context.Context, plan Plan, stored []made) []string {
	if len(stored) == 0 {
		return nil
	}

	ctx = context.WithoutCancel(ctx)

	_, storage, _, err := s.openDestination(ctx, plan.DestinationID)
	if err != nil {
		s.logger.ErrorContext(ctx, "opening a destination to delete old backups", slog.Any("error", err))

		return []string{"Old backups were not deleted. Kaze's log says why."}
	}

	open, err := bucket.Open(storage)
	if err != nil {
		return []string{"Old backups were not deleted: " + err.Error()}
	}

	var failures []string

	for _, backup := range stored {
		rows, err := s.queries.ListBackupsOfPlanVolume(ctx, store.ListBackupsOfPlanVolumeParams{PlanID: &plan.ID, Volume: backup.volume})
		if err != nil {
			s.logger.ErrorContext(ctx, "listing backups for retention", slog.Any("error", err))

			continue
		}

		times := make([]time.Time, len(rows))
		for i, row := range rows {
			times[i] = row.CreatedAt
		}

		kept := Keep(times, plan.KeepDaily, plan.KeepWeekly, plan.KeepMonthly, s.location)

		for i, row := range rows {
			if kept[i] {
				continue
			}

			if err := s.deleteBackup(ctx, open, row); err != nil {
				failures = append(failures, "An old backup of "+row.Volume+" was not deleted: "+bucket.Describe(err))
			}
		}
	}

	return failures
}

func (s *Service) deleteBackup(ctx context.Context, storage *bucket.Bucket, row store.Backup) error {
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()

	if err := storage.Delete(ctx, row.ObjectKey); err != nil {
		return err //nolint:wrapcheck // described for the dashboard by the caller
	}

	if err := s.queries.DeleteBackup(ctx, row.ID); err != nil {
		return fmt.Errorf("forgetting a deleted backup: %w", err)
	}

	return nil
}

// finish writes down how a run ended.
func (s *Service) finish(ctx context.Context, run *Run, stored []made, runErr error) {
	for _, backup := range stored {
		run.Size += backup.size
	}

	if runErr != nil {
		reason := s.reasonOf(ctx, runErr)
		run.Error = &reason
	}

	failures, _ := json.Marshal(run.Failures) //nolint:errchkjson // strings
	if run.Failures == nil {
		failures = []byte("[]")
	}

	ended := s.now()
	run.EndedAt = &ended

	err := s.queries.FinishBackupRun(context.WithoutCancel(ctx), store.FinishBackupRunParams{
		ID:       run.ID,
		Size:     run.Size,
		Failures: failures,
		Error:    run.Error,
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "writing down a backup run failed", slog.Any("error", err))
	}
}

var errTooOld = errors.New("backup: the agent is too old")

// agentError is a failure the agent, or Kaze, put in words.
type agentError struct {
	message string
}

func (e *agentError) Error() string { return "backup: " + e.message }

// reasonOf is why a run failed, in words for the dashboard.
func (s *Service) reasonOf(ctx context.Context, err error) string {
	if agentErr, ok := errors.AsType[*agentError](err); ok {
		return capitalize(agentErr.message)
	}

	if refused, ok := errors.AsType[*tunnel.RefusedError](err); ok {
		return "The agent refused: " + refused.Reason
	}

	switch {
	case errors.Is(err, errTooOld):
		return reasonTooOld
	case errors.Is(err, hub.ErrNoAgent):
		return reasonNoAgent
	case errors.Is(err, docker.ErrOffline):
		return "The server went offline during the run."
	case ctx.Err() != nil:
		return reasonStopped
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "The run took longer than " + strconv.Itoa(int(s.runLimit.Hours())) + " hours and was stopped."
	}

	if dockerErr, ok := errors.AsType[*docker.Error](err); ok {
		return "Docker said: " + dockerErr.Message
	}

	s.logger.ErrorContext(ctx, "backup run failed", slog.Any("error", err))

	return reasonUnexplained
}

// record writes a run to the audit log, with the plan as the actor.
func (s *Service) record(ctx context.Context, plan Plan, run Run, volumes int) {
	result := audit.ResultOK
	if run.Error != nil || len(run.Failures) > 0 {
		result = audit.ResultError
	}

	detail := map[string]any{
		"plan":     plan.Name,
		"trigger":  run.Trigger,
		"volumes":  volumes,
		"size":     run.Size,
		"failures": len(run.Failures),
	}

	if run.Error != nil {
		detail["error"] = *run.Error
	}

	s.audit.Record(context.WithoutCancel(ctx), audit.Entry{
		UserID:   run.UserID,
		Action:   AuditAction,
		GroupID:  &plan.GroupID,
		ServerID: &plan.ServerID,
		Target:   "backup_plan:" + plan.ID.String(),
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

func (s *Service) prune(ctx context.Context) {
	before := s.now().Add(-runRetention)

	if _, err := s.queries.DeleteOldBackupRuns(ctx, before); err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "deleting old backup runs failed", slog.Any("error", err))
	}

	if _, err := s.queries.DeleteOldBackupRestores(ctx, before); err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "deleting old restores failed", slog.Any("error", err))
	}
}

// ListRuns returns runs, newest first.
func (s *Service) ListRuns(ctx context.Context, filter RunFilter) ([]Run, error) {
	params := store.ListBackupRunsParams{
		AllGroups: filter.AllGroups,
		GroupIds:  filter.GroupIDs,
		PlanID:    filter.PlanID,
		MaxRows:   pageSize(filter.Limit),
	}

	if params.GroupIds == nil {
		params.GroupIds = []uuid.UUID{}
	}

	if filter.BeforeID != nil {
		before, err := s.queries.GetBackupRun(ctx, *filter.BeforeID)
		if err != nil {
			return nil, notFoundOr(err, "getting backup run")
		}

		params.BeforeRequestedAt = &before.RequestedAt
		params.BeforeID = &before.ID
	}

	rows, err := s.queries.ListBackupRuns(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("listing backup runs: %w", err)
	}

	runs := make([]Run, 0, len(rows))
	for _, row := range rows {
		runs = append(runs, toRun(row))
	}

	return runs, nil
}

func pageSize(limit int) int32 {
	if limit <= 0 {
		limit = defaultListed
	}

	return int32(min(limit, maxListed)) // #nosec G115 -- at most maxListed
}

func toRun(row store.BackupRun) Run {
	run := Run{
		ID:          row.ID,
		PlanID:      row.PlanID,
		PlanName:    row.PlanName,
		ServerID:    row.ServerID,
		ServerName:  row.ServerName,
		GroupID:     row.GroupID,
		Trigger:     row.Trigger,
		UserID:      row.UserID,
		RequestedAt: row.RequestedAt,
		StartedAt:   row.StartedAt,
		EndedAt:     row.EndedAt,
		Size:        row.Size,
		Error:       row.Error,
	}

	// Written by finish; a run that never ended has the default.
	_ = json.Unmarshal(row.Failures, &run.Failures)

	if run.Failures == nil {
		run.Failures = []string{}
	}

	return run
}

// capitalize starts a sentence the agent wrote with a capital letter.
func capitalize(message string) string {
	if message == "" || message[0] < 'a' || message[0] > 'z' {
		return message
	}

	return string(message[0]-'a'+'A') + message[1:]
}
