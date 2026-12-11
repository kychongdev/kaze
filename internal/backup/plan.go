package backup

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/schedule"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// The modes of a plan: what happens to the containers that use the
// volumes while they are copied.
const (
	ModeRunning = tunnel.BackupWhileRunning
	ModeStop    = tunnel.BackupStopContainers
	ModeCommand = tunnel.BackupRunCommand
)

const (
	maxVolumes    = 64
	maxKeep       = 100
	maxChannels   = 20
	maxCommand    = 4096
	maxProjectLen = 255
)

var (
	volumePattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)
	containerPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)
)

// Plan is a backup plan.
type Plan struct {
	ID uuid.UUID
	PlanParams
	// GroupID and ServerName are those of the plan's server.
	GroupID    uuid.UUID
	ServerName string
	NextRunAt  time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
	// LastRun is the plan's last run that ended, and LastBackupAt when it
	// last stored a backup. ListPlans sets them; nil when there is none.
	LastRun      *Run
	LastBackupAt *time.Time
}

// PlanParams are a plan's settings.
type PlanParams struct {
	Name          string
	ServerID      uuid.UUID
	DestinationID uuid.UUID
	// Project names a Compose project whose volumes are copied; Volumes
	// names the volumes instead. One of the two is set.
	Project *string
	Volumes []string
	// Mode is one of the Mode* constants. Container and Command are set
	// for ModeCommand only.
	Mode      string
	Container *string
	Command   *string
	// Frequency is daily or weekly. Weekday (0 is Sunday) is set for
	// weekly only. Minute is the time of day, in minutes after midnight in
	// Kaze's time zone.
	Frequency string
	Weekday   *int
	Minute    int
	// How many backups to keep: the newest of each of the last KeepDaily
	// days, KeepWeekly weeks and KeepMonthly months.
	KeepDaily   int
	KeepWeekly  int
	KeepMonthly int
	IsEnabled   bool
	// ChannelIDs are the alert channels told when a run fails.
	ChannelIDs []uuid.UUID
}

func (p PlanParams) schedule() schedule.Schedule {
	return schedule.Schedule{Frequency: p.Frequency, Weekday: p.Weekday, Minute: p.Minute}
}

// NextRun returns when a plan's schedule next asks for a run after now.
func NextRun(plan PlanParams, now time.Time, location *time.Location) time.Time {
	return schedule.Next(plan.schedule(), now, location)
}

// ListPlans returns the plans of servers in the groups given, or of every
// server.
func (s *Service) ListPlans(ctx context.Context, allGroups bool, groupIDs []uuid.UUID) ([]Plan, error) {
	if groupIDs == nil {
		groupIDs = []uuid.UUID{}
	}

	rows, err := s.queries.ListBackupPlans(ctx, store.ListBackupPlansParams{AllGroups: allGroups, GroupIds: groupIDs})
	if err != nil {
		return nil, fmt.Errorf("listing backup plans: %w", err)
	}

	links, err := s.queries.ListBackupPlanChannels(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing backup plan channels: %w", err)
	}

	channels := map[uuid.UUID][]uuid.UUID{}
	for _, link := range links {
		channels[link.PlanID] = append(channels[link.PlanID], link.ChannelID)
	}

	lastRuns, lastBackups, err := s.lastOfPlans(ctx)
	if err != nil {
		return nil, err
	}

	plans := make([]Plan, 0, len(rows))
	for _, row := range rows {
		plan := toPlan(row.BackupPlan, channels[row.BackupPlan.ID])
		plan.GroupID, plan.ServerName = row.GroupID, row.ServerName

		if run, isFound := lastRuns[plan.ID]; isFound {
			plan.LastRun = &run
		}

		if at, isFound := lastBackups[plan.ID]; isFound {
			plan.LastBackupAt = &at
		}

		plans = append(plans, plan)
	}

	return plans, nil
}

// lastOfPlans returns the last run that ended of each plan, and when each
// last stored a backup.
func (s *Service) lastOfPlans(ctx context.Context) (map[uuid.UUID]Run, map[uuid.UUID]time.Time, error) {
	runRows, err := s.queries.ListLastBackupRuns(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the last runs of backup plans: %w", err)
	}

	backupRows, err := s.queries.ListLastBackupsOfPlans(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the last backups of plans: %w", err)
	}

	runs := make(map[uuid.UUID]Run, len(runRows))
	for _, row := range runRows {
		runs[*row.PlanID] = toRun(row)
	}

	backups := make(map[uuid.UUID]time.Time, len(backupRows))
	for _, row := range backupRows {
		backups[row.PlanID] = row.CreatedAt
	}

	return runs, backups, nil
}

// GetPlan returns one plan.
func (s *Service) GetPlan(ctx context.Context, id uuid.UUID) (Plan, error) {
	row, err := s.queries.GetBackupPlan(ctx, id)
	if err != nil {
		return Plan{}, notFoundOr(err, "getting backup plan")
	}

	channelIDs, err := s.queries.ListChannelsOfBackupPlan(ctx, id)
	if err != nil {
		return Plan{}, fmt.Errorf("listing channels of backup plan: %w", err)
	}

	plan := toPlan(row.BackupPlan, channelIDs)
	plan.GroupID, plan.ServerName = row.GroupID, row.ServerName

	return plan, nil
}

// CreatePlan adds a plan.
func (s *Service) CreatePlan(ctx context.Context, params PlanParams, createdBy *uuid.UUID) (Plan, error) {
	params, err := s.checkPlan(ctx, params)
	if err != nil {
		return Plan{}, err
	}

	var id uuid.UUID

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		if err := checkChannels(ctx, queries, params.ChannelIDs); err != nil {
			return err
		}

		created, err := queries.CreateBackupPlan(ctx, store.CreateBackupPlanParams{
			ID:               uuid.Must(uuid.NewV7()),
			Name:             params.Name,
			ServerID:         params.ServerID,
			DestinationID:    params.DestinationID,
			Project:          params.Project,
			Volumes:          params.Volumes,
			Mode:             params.Mode,
			CommandContainer: params.Container,
			Command:          params.Command,
			Frequency:        params.Frequency,
			Weekday:          toInt16(params.Weekday),
			MinuteOfDay:      int16(params.Minute),      // #nosec G115 -- checked to be under 1440
			KeepDaily:        int16(params.KeepDaily),   // #nosec G115 -- checked to be at most maxKeep
			KeepWeekly:       int16(params.KeepWeekly),  // #nosec G115 -- checked to be at most maxKeep
			KeepMonthly:      int16(params.KeepMonthly), // #nosec G115 -- checked to be at most maxKeep
			IsEnabled:        params.IsEnabled,
			NextRunAt:        NextRun(params, s.now(), s.location),
			CreatedBy:        createdBy,
		})
		if err != nil {
			return referenceErrorOr(err, "creating backup plan")
		}

		id = created.ID

		return setChannels(ctx, queries, id, params.ChannelIDs)
	})
	if err != nil {
		return Plan{}, err
	}

	return s.GetPlan(ctx, id)
}

// UpdatePlan replaces a plan's settings. Turning it off drops its waiting
// run. readUpdatedAt is the plan's UpdatedAt when the settings were read:
// a plan changed since is refused with ErrChanged.
func (s *Service) UpdatePlan(ctx context.Context, id uuid.UUID, params PlanParams, readUpdatedAt time.Time) (Plan, error) {
	params, err := s.checkPlan(ctx, params)
	if err != nil {
		return Plan{}, err
	}

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		if err := checkChannels(ctx, queries, params.ChannelIDs); err != nil {
			return err
		}

		_, err := queries.UpdateBackupPlan(ctx, store.UpdateBackupPlanParams{
			ID:               id,
			Name:             params.Name,
			ServerID:         params.ServerID,
			DestinationID:    params.DestinationID,
			Project:          params.Project,
			Volumes:          params.Volumes,
			Mode:             params.Mode,
			CommandContainer: params.Container,
			Command:          params.Command,
			Frequency:        params.Frequency,
			Weekday:          toInt16(params.Weekday),
			MinuteOfDay:      int16(params.Minute),      // #nosec G115 -- checked to be under 1440
			KeepDaily:        int16(params.KeepDaily),   // #nosec G115 -- checked to be at most maxKeep
			KeepWeekly:       int16(params.KeepWeekly),  // #nosec G115 -- checked to be at most maxKeep
			KeepMonthly:      int16(params.KeepMonthly), // #nosec G115 -- checked to be at most maxKeep
			IsEnabled:        params.IsEnabled,
			NextRunAt:        NextRun(params, s.now(), s.location),
			ReadUpdatedAt:    readUpdatedAt,
		})
		if err != nil {
			if store.IsNotFound(err) {
				return s.changedOrGone(ctx, queries, id)
			}

			return referenceErrorOr(err, "updating backup plan")
		}

		if !params.IsEnabled {
			if err := queries.DeleteWaitingBackupRunsOfPlan(ctx, &id); err != nil {
				return fmt.Errorf("dropping the waiting run of a backup plan: %w", err)
			}
		}

		if err := queries.ClearBackupPlanChannels(ctx, id); err != nil {
			return fmt.Errorf("clearing backup plan channels: %w", err)
		}

		return setChannels(ctx, queries, id, params.ChannelIDs)
	})
	if err != nil {
		return Plan{}, err
	}

	return s.GetPlan(ctx, id)
}

// changedOrGone is ErrNotFound for a plan that is gone, and ErrChanged
// for one an update found changed.
func (s *Service) changedOrGone(ctx context.Context, queries *store.Queries, id uuid.UUID) error {
	if _, err := queries.GetBackupPlan(ctx, id); store.IsNotFound(err) {
		return ErrNotFound
	}

	return ErrChanged
}

// DeletePlan removes a plan and its waiting run. Its past runs and its
// backups stay; the backups are not deleted by retention anymore.
func (s *Service) DeletePlan(ctx context.Context, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		if err := queries.DeleteWaitingBackupRunsOfPlan(ctx, &id); err != nil {
			return fmt.Errorf("dropping the waiting run of a backup plan: %w", err)
		}

		deleted, err := queries.DeleteBackupPlan(ctx, id)
		if err != nil {
			return fmt.Errorf("deleting backup plan: %w", err)
		}

		if deleted == 0 {
			return ErrNotFound
		}

		return nil
	})
}

// checkPlan checks a plan's settings, and that its destination is in the
// group of its server.
func (s *Service) checkPlan(ctx context.Context, params PlanParams) (PlanParams, error) {
	params.Name = strings.TrimSpace(params.Name)
	if params.Name == "" || len([]rune(params.Name)) > maxNameLength {
		return params, invalid(fmt.Sprintf("Enter a name of at most %d characters.", maxNameLength))
	}

	if len(params.ChannelIDs) > maxChannels {
		return params, invalid(fmt.Sprintf("A plan tells at most %d channels.", maxChannels))
	}

	params, err := checkWhat(params)
	if err != nil {
		return params, err
	}

	if params, err = checkMode(params); err != nil {
		return params, err
	}

	checked, reason := schedule.Check(params.schedule())
	if reason != "" {
		return params, invalid(reason)
	}

	params.Weekday = checked.Weekday

	for _, keep := range []int{params.KeepDaily, params.KeepWeekly, params.KeepMonthly} {
		if keep < 0 || keep > maxKeep {
			return params, invalid(fmt.Sprintf("A plan keeps at most %d backups of each kind.", maxKeep))
		}
	}

	if params.KeepDaily+params.KeepWeekly+params.KeepMonthly == 0 {
		return params, invalid("Keep at least one backup.")
	}

	return params, s.checkPlace(ctx, params)
}

// checkWhat checks what a plan copies.
func checkWhat(params PlanParams) (PlanParams, error) {
	if params.Project != nil {
		project := strings.TrimSpace(*params.Project)
		if project == "" || len(project) > maxProjectLen {
			return params, invalid("Enter the name of the Compose project.")
		}

		params.Project, params.Volumes = &project, []string{}

		return params, nil
	}

	volumes := make([]string, 0, len(params.Volumes))

	for _, volume := range params.Volumes {
		volume = strings.TrimSpace(volume)
		if !volumePattern.MatchString(volume) {
			return params, invalid(fmt.Sprintf("%q is not the name of a volume.", volume))
		}

		if !slices.Contains(volumes, volume) {
			volumes = append(volumes, volume)
		}
	}

	if len(volumes) == 0 {
		return params, invalid("Choose the volumes to back up, or a Compose project.")
	}

	if len(volumes) > maxVolumes {
		return params, invalid(fmt.Sprintf("A plan backs up at most %d volumes.", maxVolumes))
	}

	params.Volumes = volumes

	return params, nil
}

func checkMode(params PlanParams) (PlanParams, error) {
	switch params.Mode {
	case ModeRunning, ModeStop:
		params.Container, params.Command = nil, nil
	case ModeCommand:
		if params.Container == nil || !containerPattern.MatchString(strings.TrimSpace(*params.Container)) {
			return params, invalid("Enter the container the command runs in.")
		}

		container := strings.TrimSpace(*params.Container)
		params.Container = &container

		if params.Command == nil || strings.TrimSpace(*params.Command) == "" || len(*params.Command) > maxCommand {
			return params, invalid(fmt.Sprintf("Enter the command to run, of at most %d characters.", maxCommand))
		}
	default:
		return params, invalid("Choose whether to copy while running, stop the containers, or run a command first.")
	}

	return params, nil
}

// checkPlace checks that the server and destination exist, and that the
// destination is in the server's group.
func (s *Service) checkPlace(ctx context.Context, params PlanParams) error {
	server, err := s.fleet.GetServer(ctx, params.ServerID)
	if errors.Is(err, fleet.ErrServerNotFound) {
		return invalid("The server does not exist anymore.")
	}

	if err != nil {
		return fmt.Errorf("getting the server of a backup plan: %w", err)
	}

	destination, err := s.queries.GetBackupDestination(ctx, params.DestinationID)
	if store.IsNotFound(err) {
		return invalid("The destination does not exist anymore.")
	}

	if err != nil {
		return fmt.Errorf("getting the destination of a backup plan: %w", err)
	}

	if destination.GroupID != server.GroupID {
		return invalid("The destination belongs to another group than the server.")
	}

	return nil
}

func checkChannels(ctx context.Context, queries *store.Queries, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}

	count, err := queries.CountAlertChannels(ctx, ids)
	if err != nil {
		return fmt.Errorf("counting alert channels: %w", err)
	}

	if int(count) != len(ids) {
		return invalid("One of the channels does not exist anymore.")
	}

	return nil
}

func setChannels(ctx context.Context, queries *store.Queries, planID uuid.UUID, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}

	if err := queries.AddBackupPlanChannels(ctx, store.AddBackupPlanChannelsParams{PlanID: planID, ChannelIds: ids}); err != nil {
		return fmt.Errorf("setting backup plan channels: %w", err)
	}

	return nil
}

func referenceErrorOr(err error, doing string) error {
	if store.IsForeignKeyViolation(err) {
		return invalid("The server or destination of the plan does not exist anymore.")
	}

	return fmt.Errorf("%s: %w", doing, err)
}

func toPlan(row store.BackupPlan, channelIDs []uuid.UUID) Plan {
	if channelIDs == nil {
		channelIDs = []uuid.UUID{}
	}

	return Plan{
		ID:            row.ID,
		Name:          row.Name,
		ServerID:      row.ServerID,
		DestinationID: row.DestinationID,
		Project:       row.Project,
		Volumes:       row.Volumes,
		Mode:          row.Mode,
		Container:     row.CommandContainer,
		Command:       row.Command,
		Frequency:     row.Frequency,
		Weekday:       fromInt16(row.Weekday),
		Minute:        int(row.MinuteOfDay),
		KeepDaily:     int(row.KeepDaily),
		KeepWeekly:    int(row.KeepWeekly),
		KeepMonthly:   int(row.KeepMonthly),
		IsEnabled:     row.IsEnabled,
		ChannelIDs:    channelIDs,
		NextRunAt:     row.NextRunAt,
		CreatedAt:     row.CreatedAt,
		UpdatedAt:     row.UpdatedAt,
	}
}

func toInt16(value *int) *int16 {
	if value == nil {
		return nil
	}

	converted := int16(*value) // #nosec G115 -- a weekday, checked to be 0 to 6

	return &converted
}

func fromInt16(value *int16) *int {
	if value == nil {
		return nil
	}

	converted := int(*value)

	return &converted
}
