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
	"strings"
	"time"

	"github.com/kychongdev/kaze/internal/clamp"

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
	// Volumes is how many volumes the run asked the agent for; 0 before
	// it asked.
	Volumes int
	// Failures say which volumes failed.
	Failures []string
	// RetentionFailures say which old backups could not be deleted.
	RetentionFailures []string
	// Error says why the run as a whole failed.
	Error *string
}

// planned is one volume a run asks the agent for, and where it goes.
type planned struct {
	Volume string `json:"volume"`
	Key    string `json:"key"`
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

	s.RecoverInterrupted(ctx)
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
// stopped. Call it when Kaze starts, before Run: Run then looks in the
// storage for the backups those runs had stored.
func (s *Service) EndInterrupted(ctx context.Context) error {
	reason := reasonStopped

	rows, err := s.queries.EndInterruptedBackupRuns(ctx, &reason)
	if err != nil {
		return fmt.Errorf("ending interrupted backup runs: %w", err)
	}

	s.runningMu.Lock()
	s.interrupted = append(s.interrupted, rows...)
	s.runningMu.Unlock()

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

	s.wakeUp()

	return run, true, nil
}

// wakeUp starts a sweep of the waiting runs at once: after "Back up now",
// and when a run or restore ends, since a run may wait for that server.
func (s *Service) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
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
// have no run or restore going on.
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

		if s.agents.Status(*row.ServerID) != hub.StatusOnline {
			continue
		}

		plan, isWanted := s.planOf(ctx, row)
		if !isWanted || !s.claim(*row.ServerID, true) {
			continue
		}

		// A cleanup could remove the containers a backup stops, and a
		// Compose action would start them again: the run waits for them.
		done, isStarted := s.startJob(*row.ServerID, plan.Mode == ModeStop)
		if !isStarted {
			s.release(*row.ServerID)

			continue
		}

		s.workers.Go(func() {
			defer s.wakeUp()
			defer s.release(*row.ServerID)
			defer done()

			s.runOne(ctx, row, plan)
		})
	}

	return nil
}

// planOf returns the plan of a waiting run, and drops the run when its
// plan does not want it anymore.
func (s *Service) planOf(ctx context.Context, waiting store.BackupRun) (Plan, bool) {
	plan, err := s.GetPlan(ctx, *waiting.PlanID)
	if errors.Is(err, ErrNotFound) {
		s.drop(ctx, waiting.ID)

		return Plan{}, false
	}

	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "getting the plan of a backup run", slog.Any("error", err))
		}

		return Plan{}, false
	}

	if plan.ServerID != *waiting.ServerID || !plan.IsEnabled && waiting.Trigger == TriggerSchedule {
		s.drop(ctx, waiting.ID)

		return Plan{}, false
	}

	return plan, true
}

// startJob marks a backup or restore as running on a server for the jobs
// of other services. One that stops containers keeps Compose actions off
// the server too.
func (s *Service) startJob(serverID uuid.UUID, stopsContainers bool) (done func(), isStarted bool) {
	if stopsContainers {
		return s.jobs.StartStopping(serverID)
	}

	return s.jobs.Start(serverID)
}

// claim marks a server as having a backup run or a restore. It is false
// when it has one already, or, for a run, when as many as may be are
// running. A server has one at a time: a backup must not copy a volume
// that a restore writes, nor start containers a restore stopped.
func (s *Service) claim(serverID uuid.UUID, isRun bool) bool {
	s.runningMu.Lock()
	defer s.runningMu.Unlock()

	if s.running[serverID] || isRun && len(s.running) >= maxWorkers {
		return false
	}

	s.running[serverID] = true

	return true
}

// WaitingFor says why a waiting run of a server has not started:
// "offline" when the server is not online, "busy" when it is and a run,
// restore, cleanup or Compose action keeps it.
func (s *Service) WaitingFor(serverID uuid.UUID) string {
	if s.agents.Status(serverID) != hub.StatusOnline {
		return "offline"
	}

	return "busy"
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

// runOne runs a waiting run of plan.
func (s *Service) runOne(ctx context.Context, waiting store.BackupRun, plan Plan) {
	row, err := s.queries.StartBackupRun(ctx, waiting.ID)
	if err != nil {
		if !store.IsNotFound(err) && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "starting a backup run", slog.Any("error", err))
		}

		return
	}

	run := toRun(row)

	made, failures, runErr := s.execute(ctx, plan, &run)
	run.Failures = failures
	run.RetentionFailures = s.applyRetention(ctx, plan, made)

	s.finish(ctx, &run, made, runErr)
	s.record(ctx, plan, run, len(made))
	s.notify(ctx, plan, run)
}

// notify tells the plan's channels about a run that failed.
func (s *Service) notify(ctx context.Context, plan Plan, run Run) {
	if s.notifier == nil || run.Error == nil && len(run.Failures)+len(run.RetentionFailures) == 0 || len(plan.ChannelIDs) == 0 {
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
// backup it stored. Volumes that failed are in the run's failures. When
// the agent's answer does not come, the backups it had stored are found
// in the storage.
func (s *Service) execute(ctx context.Context, plan Plan, run *Run) (stored []made, failures []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.runLimit)
	defer cancel()

	header, failures, err := s.headerFor(ctx, plan)
	if err != nil {
		return nil, failures, err
	}

	asked := s.writePlanned(ctx, plan, run, header)

	result, err := askAgent(ctx, func() (net.Conn, error) {
		return s.agents.OpenBackup(ctx, plan.ServerID, header)
	}, tunnel.ReadBackupResult)
	if err != nil {
		if asked {
			stored = s.findStored(ctx, runOf(*run, plan))
		}

		return stored, failures, err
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

		if err := s.addBackup(ctx, runOf(*run, plan), backup); err != nil {
			s.logger.ErrorContext(ctx, "writing down a backup", slog.Any("error", err))

			failures = append(failures, volume.Volume+": stored, but Kaze could not record it. Kaze's log says why.")

			continue
		}

		stored = append(stored, backup)
	}

	if result.Error != "" {
		return stored, failures, &agentError{message: result.Error}
	}

	return stored, failures, nil
}

// writePlanned writes down on the run what it asks the agent for, so the
// backups can be found when the answer never comes. It is false when that
// failed.
func (s *Service) writePlanned(ctx context.Context, plan Plan, run *Run, header tunnel.BackupHeader) bool {
	volumes := make([]planned, 0, len(header.Volumes))
	for _, volume := range header.Volumes {
		volumes = append(volumes, planned{Volume: volume.Volume, Key: volume.Key})
	}

	encoded, _ := json.Marshal(volumes) //nolint:errchkjson // strings
	run.Volumes = len(volumes)

	err := s.queries.SetBackupRunPlanned(ctx, store.SetBackupRunPlannedParams{
		ID:            run.ID,
		Planned:       encoded,
		DestinationID: &plan.DestinationID,
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "writing down what a backup run asks for", slog.Any("error", err))

		return false
	}

	return true
}

// headerFor is what the agent is asked to do for a plan. The failures say
// which volumes were left out.
func (s *Service) headerFor(ctx context.Context, plan Plan) (tunnel.BackupHeader, []string, error) {
	version, isConnected := s.agents.Protocol(plan.ServerID)

	switch {
	case !isConnected:
		return tunnel.BackupHeader{}, nil, docker.ErrOffline
	case version < tunnel.ProtocolBackups:
		return tunnel.BackupHeader{}, nil, errTooOld
	}

	destination, storage, _, err := s.openDestination(ctx, plan.DestinationID)
	if err != nil {
		return tunnel.BackupHeader{}, nil, err
	}

	volumes, failures, err := s.volumesOf(ctx, plan)
	if err != nil {
		return tunnel.BackupHeader{}, nil, err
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

	return header, failures, nil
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

// runPlace is what a backup is written down with: the run that made it,
// and the plan, server and destination of that run.
type runPlace struct {
	runID         uuid.UUID
	planID        *uuid.UUID
	serverID      *uuid.UUID
	serverName    string
	groupID       *uuid.UUID
	destinationID uuid.UUID
	planned       []planned
}

func runOf(run Run, plan Plan) runPlace {
	return runPlace{
		runID:         run.ID,
		planID:        &plan.ID,
		serverID:      &plan.ServerID,
		serverName:    plan.ServerName,
		groupID:       &plan.GroupID,
		destinationID: plan.DestinationID,
	}
}

func (s *Service) addBackup(ctx context.Context, place runPlace, backup made) error {
	_, err := s.queries.AddBackup(context.WithoutCancel(ctx), store.AddBackupParams{
		ID:            uuid.Must(uuid.NewV7()),
		DestinationID: place.destinationID,
		PlanID:        place.planID,
		RunID:         &place.runID,
		ServerID:      place.serverID,
		ServerName:    place.serverName,
		GroupID:       place.groupID,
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
// its Compose project now. A project with more volumes than a run copies
// has the others named in the failures.
func (s *Service) volumesOf(ctx context.Context, plan Plan) ([]string, []string, error) {
	if plan.Project == nil {
		return plan.Volumes, nil, nil
	}

	all, err := s.volumes.ListVolumes(ctx, plan.ServerID)
	if err != nil {
		return nil, nil, err
	}

	var names []string

	for _, volume := range all {
		if volume.Labels[projectLabel] == *plan.Project {
			names = append(names, volume.Name)
		}
	}

	if len(names) == 0 {
		return nil, nil, &agentError{message: "The Compose project " + *plan.Project + " has no volumes on this server."}
	}

	if len(names) > maxVolumes {
		left := names[maxVolumes:]
		failure := fmt.Sprintf("The project has %d volumes and a run backs up at most %d; %d were not backed up: %s.",
			len(names), maxVolumes, len(left), strings.Join(left, ", "))

		return names[:maxVolumes], []string{failure}, nil
	}

	return names, nil, nil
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
		rows, err := s.queries.ListBackupsOfPlanVolume(ctx, store.ListBackupsOfPlanVolumeParams{
			PlanID:        &plan.ID,
			ServerID:      &plan.ServerID,
			DestinationID: plan.DestinationID,
			Volume:        backup.volume,
		})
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

	ended := s.now()
	run.EndedAt = &ended

	err := s.queries.FinishBackupRun(context.WithoutCancel(ctx), store.FinishBackupRunParams{
		ID:                run.ID,
		Size:              run.Size,
		Failures:          jsonList(run.Failures),
		RetentionFailures: jsonList(run.RetentionFailures),
		Error:             run.Error,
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
		"failures": len(run.Failures) + len(run.RetentionFailures),
	}

	if run.Error != nil {
		detail["error"] = WithoutCommandOutput(*run.Error)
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

// failureMessage says what went wrong in a run, for a notification. The
// output of a failed command is left out: it may hold secrets, and the
// channels may reach people who may not see the plan.
func failureMessage(run Run) string {
	if run.Error != nil {
		return WithoutCommandOutput(*run.Error)
	}

	all := append(append([]string{}, run.Failures...), run.RetentionFailures...)

	message := all[0]
	if len(all) > 1 {
		message += " (and " + strconv.Itoa(len(all)-1) + " more)"
	}

	return message
}

// commandFailed starts the words of a command before a backup that
// failed; its output follows after commandOutputSep.
const (
	commandFailed    = "The command before the backup exited with code "
	commandOutputSep = ": "
)

// WithoutCommandOutput is a run's error without the output of the command
// before the backup, which may hold secrets: "The command before the
// backup exited with code 1".
func WithoutCommandOutput(message string) string {
	rest, isCommand := strings.CutPrefix(message, commandFailed)
	if !isCommand {
		return message
	}

	code, _, _ := strings.Cut(rest, commandOutputSep)

	return commandFailed + code
}

func jsonList(items []string) json.RawMessage {
	if items == nil {
		return json.RawMessage("[]")
	}

	encoded, _ := json.Marshal(items) //nolint:errchkjson // strings

	return encoded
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

	return clamp.Int32(int64(min(limit, maxListed)))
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

	// Written by finish; a run that never ended has the defaults.
	_ = json.Unmarshal(row.Failures, &run.Failures)
	_ = json.Unmarshal(row.RetentionFailures, &run.RetentionFailures)

	var asked []planned

	_ = json.Unmarshal(row.Planned, &asked)
	run.Volumes = len(asked)

	if run.Failures == nil {
		run.Failures = []string{}
	}

	if run.RetentionFailures == nil {
		run.RetentionFailures = []string{}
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
