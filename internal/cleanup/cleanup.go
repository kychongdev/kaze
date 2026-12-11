// Package cleanup removes what Docker leaves behind on a schedule: stopped
// containers, unused images, old build cache and unused networks. A plan
// says what and when, for one server, a group or every server; each run on
// a server is recorded. Volumes are never removed.
package cleanup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/schedule"
	"github.com/kychongdev/kaze/internal/serverjob"
	"github.com/kychongdev/kaze/internal/store"
)

// How often a plan runs.
const (
	FrequencyDaily  = schedule.Daily
	FrequencyWeekly = schedule.Weekly
)

// What started a run.
const (
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"
)

const (
	maxNameLength = 64
	maxDays       = 3650
	maxChannels   = 20
	minutesInDay  = 24 * 60
	day           = 24 * time.Hour
)

var (
	// ErrNotFound is returned for a plan or run that does not exist.
	ErrNotFound = errors.New("cleanup: not found")
	// ErrInvalid is returned for settings that cannot be used. The error is
	// an *InvalidError that says why.
	ErrInvalid = errors.New("cleanup: invalid settings")
	// ErrChanged is returned for a change to a plan that someone else
	// changed since it was read.
	ErrChanged = errors.New("cleanup: the plan was changed")
	// ErrChangedSincePreview is returned for a run of a plan that was
	// changed since its preview.
	ErrChangedSincePreview = errors.New("cleanup: the plan was changed since its preview")
	// ErrStarted is returned for cancelling a run that started.
	ErrStarted = errors.New("cleanup: the run started")
)

// InvalidError says what is wrong with a plan's settings. It matches
// ErrInvalid.
type InvalidError struct {
	Reason string
}

func (e *InvalidError) Error() string { return "cleanup: " + e.Reason }

// Is reports whether target is ErrInvalid.
func (e *InvalidError) Is(target error) bool { return target == ErrInvalid }

func invalid(reason string) error { return &InvalidError{Reason: reason} }

// Plan is a cleanup plan.
type Plan struct {
	ID uuid.UUID
	PlanParams
	NextRunAt time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// PlanParams are a plan's settings.
type PlanParams struct {
	Name string
	// ServerID or GroupID say which servers the plan covers; neither means
	// every server.
	ServerID *uuid.UUID
	GroupID  *uuid.UUID
	// Frequency is daily or weekly. Weekday (0 is Sunday) is set for
	// weekly only. Minute is the time of day, in minutes after midnight in
	// Kaze's time zone.
	Frequency string
	Weekday   *int
	Minute    int
	// The days after which each kind goes; nil leaves that kind alone.
	ContainerDays  *int
	ImageDays      *int
	AllImages      bool
	BuildCacheDays *int
	Networks       bool
	IsEnabled      bool
	// ChannelIDs are the alert channels told when a run fails.
	ChannelIDs []uuid.UUID
}

// Rules are what the plan removes, for Docker.
func (p PlanParams) Rules() docker.CleanupRules {
	return docker.CleanupRules{
		Containers:    p.ContainerDays != nil,
		ContainerAge:  days(p.ContainerDays),
		Images:        p.ImageDays != nil,
		AllImages:     p.AllImages,
		ImageAge:      days(p.ImageDays),
		BuildCache:    p.BuildCacheDays != nil,
		BuildCacheAge: days(p.BuildCacheDays),
		Networks:      p.Networks,
	}
}

func days(value *int) time.Duration {
	if value == nil {
		return 0
	}

	return time.Duration(*value) * day
}

// Failure is a run that failed, for the plan's channels.
type Failure struct {
	PlanName   string
	ServerID   uuid.UUID
	ServerName string
	// Message says what went wrong, in words.
	Message string
}

// Notifier tells a plan's channels that a run failed.
type Notifier interface {
	NotifyCleanupFailed(ctx context.Context, channelIDs []uuid.UUID, failure Failure)
}

// Agents says whether a server's agent is connected.
type Agents interface {
	Status(serverID uuid.UUID) hub.Status
}

// Projects names the images that Compose projects run, so they stay.
type Projects interface {
	CurrentImages(ctx context.Context, serverID uuid.UUID) ([]string, error)
}

// Docker finds and removes what a plan removes.
type Docker interface {
	FindUnused(ctx context.Context, serverID uuid.UUID, rules docker.CleanupRules, now time.Time) (docker.Unused, error)
	Cleanup(ctx context.Context, serverID uuid.UUID, rules docker.CleanupRules, now time.Time, pause time.Duration) (docker.CleanupResult, error)
}

// Service keeps the plans and runs them.
type Service struct {
	pool     *pgxpool.Pool
	queries  *store.Queries
	fleet    *fleet.Service
	agents   Agents
	docker   Docker
	projects Projects
	notifier Notifier
	audit    *audit.Log
	logger   *slog.Logger

	location *time.Location
	// kept are images that stay whatever a plan says, such as the one
	// backups mount volumes in.
	kept     []string
	jobs     *serverjob.Locks
	now      func() time.Time
	sweep    time.Duration
	pause    time.Duration
	runLimit time.Duration

	// wake starts a sweep at once, after "Clean up now".
	wake chan struct{}

	// running holds the servers a run is going on for. Only Run's
	// goroutine and the workers it starts use it.
	runningMu sync.Mutex
	running   map[uuid.UUID]bool
	workers   sync.WaitGroup

	sweptMu sync.Mutex
	swept   chan struct{}
}

// Option changes how a Service works, for tests.
type Option func(*Service)

// WithClock sets what the service takes as now.
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithSweep sets how often waiting runs and due plans are looked for.
func WithSweep(interval time.Duration) Option {
	return func(s *Service) { s.sweep = interval }
}

// WithPause sets the pause between two things a run removes.
func WithPause(pause time.Duration) Option {
	return func(s *Service) { s.pause = pause }
}

// WithKeptImages names images that stay whatever a plan says.
func WithKeptImages(images ...string) Option {
	return func(s *Service) {
		for _, image := range images {
			if image = strings.TrimSpace(image); image != "" {
				s.kept = append(s.kept, image)
			}
		}
	}
}

// WithJobs sets what keeps a cleanup apart from the other jobs of the
// same server, such as backups.
func WithJobs(jobs *serverjob.Locks) Option {
	return func(s *Service) { s.jobs = jobs }
}

// WithLocation sets the time zone a plan's time of day is in.
func WithLocation(location *time.Location) Option {
	return func(s *Service) { s.location = location }
}

// New returns a Service. notifier may be nil.
func New(
	pool *pgxpool.Pool,
	fleetService *fleet.Service,
	agents Agents,
	dockerService Docker,
	projects Projects,
	notifier Notifier,
	auditLog *audit.Log,
	logger *slog.Logger,
	opts ...Option,
) *Service {
	s := &Service{
		pool:     pool,
		queries:  store.New(pool),
		fleet:    fleetService,
		agents:   agents,
		docker:   dockerService,
		projects: projects,
		notifier: notifier,
		audit:    auditLog,
		logger:   logger,
		location: time.Local,
		now:      time.Now,
		sweep:    30 * time.Second,
		pause:    200 * time.Millisecond,
		runLimit: time.Hour,
		wake:     make(chan struct{}, 1),
		running:  map[uuid.UUID]bool{},
		swept:    make(chan struct{}),
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// TimeZone is the name of the time zone plans run in, such as "UTC" or
// "Asia/Singapore". Kaze's own zone, which has no name to show, is its
// offset from UTC now, such as "UTC+08:00".
func (s *Service) TimeZone() string {
	return zoneName(s.location, s.now())
}

func zoneName(location *time.Location, now time.Time) string {
	if name := location.String(); name != "Local" {
		return name
	}

	return "UTC" + now.In(location).Format("-07:00")
}

// ListPlans returns every plan.
func (s *Service) ListPlans(ctx context.Context) ([]Plan, error) {
	rows, err := s.queries.ListCleanupPlans(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing cleanup plans: %w", err)
	}

	links, err := s.queries.ListCleanupPlanChannels(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing cleanup plan channels: %w", err)
	}

	channels := map[uuid.UUID][]uuid.UUID{}
	for _, link := range links {
		channels[link.PlanID] = append(channels[link.PlanID], link.ChannelID)
	}

	plans := make([]Plan, 0, len(rows))
	for _, row := range rows {
		plans = append(plans, toPlan(row, channels[row.ID]))
	}

	return plans, nil
}

// GetPlan returns one plan.
func (s *Service) GetPlan(ctx context.Context, id uuid.UUID) (Plan, error) {
	row, err := s.queries.GetCleanupPlan(ctx, id)
	if err != nil {
		return Plan{}, notFoundOr(err, "getting cleanup plan")
	}

	channelIDs, err := s.queries.ListChannelsOfCleanupPlan(ctx, id)
	if err != nil {
		return Plan{}, fmt.Errorf("listing channels of cleanup plan: %w", err)
	}

	return toPlan(row, channelIDs), nil
}

// CreatePlan adds a plan.
func (s *Service) CreatePlan(ctx context.Context, params PlanParams, createdBy *uuid.UUID) (Plan, error) {
	params, err := checkPlan(params)
	if err != nil {
		return Plan{}, err
	}

	var created store.CleanupPlan

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		if err := checkChannels(ctx, queries, params.ChannelIDs); err != nil {
			return err
		}

		var err error

		created, err = queries.CreateCleanupPlan(ctx, store.CreateCleanupPlanParams{
			ID:             uuid.Must(uuid.NewV7()),
			Name:           params.Name,
			ServerID:       params.ServerID,
			GroupID:        params.GroupID,
			Frequency:      params.Frequency,
			Weekday:        toInt16(params.Weekday),
			MinuteOfDay:    int16(params.Minute), // #nosec G115 -- checked to be under 1440
			ContainerDays:  toInt32(params.ContainerDays),
			ImageDays:      toInt32(params.ImageDays),
			AllImages:      params.AllImages,
			BuildCacheDays: toInt32(params.BuildCacheDays),
			Networks:       params.Networks,
			IsEnabled:      params.IsEnabled,
			NextRunAt:      NextRun(params, s.now(), s.location),
			CreatedBy:      createdBy,
		})
		if err != nil {
			return scopeErrorOr(err, "creating cleanup plan")
		}

		return setChannels(ctx, queries, created.ID, params.ChannelIDs)
	})
	if err != nil {
		return Plan{}, err
	}

	return toPlan(created, params.ChannelIDs), nil
}

// UpdatePlan replaces a plan's settings. Runs that wait for a server keep
// waiting, unless the plan is turned off. readUpdatedAt is the plan's
// UpdatedAt when it was read: a plan changed since is ErrChanged.
func (s *Service) UpdatePlan(ctx context.Context, id uuid.UUID, params PlanParams, readUpdatedAt time.Time) (Plan, error) {
	params, err := checkPlan(params)
	if err != nil {
		return Plan{}, err
	}

	var updated store.CleanupPlan

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		if err := checkChannels(ctx, queries, params.ChannelIDs); err != nil {
			return err
		}

		var err error

		updated, err = queries.UpdateCleanupPlan(ctx, store.UpdateCleanupPlanParams{
			ID:             id,
			Name:           params.Name,
			ServerID:       params.ServerID,
			GroupID:        params.GroupID,
			Frequency:      params.Frequency,
			Weekday:        toInt16(params.Weekday),
			MinuteOfDay:    int16(params.Minute), // #nosec G115 -- checked to be under 1440
			ContainerDays:  toInt32(params.ContainerDays),
			ImageDays:      toInt32(params.ImageDays),
			AllImages:      params.AllImages,
			BuildCacheDays: toInt32(params.BuildCacheDays),
			Networks:       params.Networks,
			IsEnabled:      params.IsEnabled,
			NextRunAt:      NextRun(params, s.now(), s.location),
			ReadUpdatedAt:  readUpdatedAt,
		})
		if store.IsNotFound(err) {
			if _, getErr := queries.GetCleanupPlan(ctx, id); getErr != nil {
				return notFoundOr(getErr, "getting cleanup plan")
			}

			return ErrChanged
		}

		if err != nil {
			return scopeErrorOr(err, "updating cleanup plan")
		}

		if !params.IsEnabled {
			if err := queries.DeleteWaitingCleanupRunsOfPlan(ctx, &id); err != nil {
				return fmt.Errorf("dropping the waiting runs of a cleanup plan: %w", err)
			}
		}

		if err := queries.ClearCleanupPlanChannels(ctx, id); err != nil {
			return fmt.Errorf("clearing cleanup plan channels: %w", err)
		}

		return setChannels(ctx, queries, id, params.ChannelIDs)
	})
	if err != nil {
		return Plan{}, err
	}

	return toPlan(updated, params.ChannelIDs), nil
}

// DeletePlan removes a plan and its waiting runs. Its past runs stay.
func (s *Service) DeletePlan(ctx context.Context, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		if err := queries.DeleteWaitingCleanupRunsOfPlan(ctx, &id); err != nil {
			return fmt.Errorf("dropping the waiting runs of a cleanup plan: %w", err)
		}

		deleted, err := queries.DeleteCleanupPlan(ctx, id)
		if err != nil {
			return fmt.Errorf("deleting cleanup plan: %w", err)
		}

		if deleted == 0 {
			return ErrNotFound
		}

		return nil
	})
}

// ServersOf returns the servers a plan covers now.
func (s *Service) ServersOf(ctx context.Context, plan PlanParams) ([]fleet.Server, error) {
	switch {
	case plan.ServerID != nil:
		server, err := s.fleet.GetServer(ctx, *plan.ServerID)
		if errors.Is(err, fleet.ErrServerNotFound) {
			return nil, nil
		}

		if err != nil {
			return nil, fmt.Errorf("getting the server of a cleanup plan: %w", err)
		}

		return []fleet.Server{server}, nil
	case plan.GroupID != nil:
		servers, err := s.fleet.ListServers(ctx, access.Scope{Groups: []uuid.UUID{*plan.GroupID}})
		if err != nil {
			return nil, fmt.Errorf("listing the servers of a cleanup plan: %w", err)
		}

		return servers, nil
	default:
		servers, err := s.fleet.ListServers(ctx, access.Scope{All: true})
		if err != nil {
			return nil, fmt.Errorf("listing the servers of a cleanup plan: %w", err)
		}

		return servers, nil
	}
}

// NextRun returns when a plan's schedule next asks for a run after now:
// the next time its time of day comes, on its weekday for a weekly plan.
func NextRun(plan PlanParams, now time.Time, location *time.Location) time.Time {
	return schedule.Next(plan.schedule(), now, location)
}

func (p PlanParams) schedule() schedule.Schedule {
	return schedule.Schedule{Frequency: p.Frequency, Weekday: p.Weekday, Minute: p.Minute}
}

func checkPlan(params PlanParams) (PlanParams, error) {
	params.Name = strings.TrimSpace(params.Name)
	if params.Name == "" || len([]rune(params.Name)) > maxNameLength {
		return params, invalid(fmt.Sprintf("Enter a name of at most %d characters.", maxNameLength))
	}

	if params.ServerID != nil && params.GroupID != nil {
		return params, invalid("A plan covers one server, one group or every server, not a server and a group.")
	}

	if len(params.ChannelIDs) > maxChannels {
		return params, invalid(fmt.Sprintf("A plan tells at most %d channels.", maxChannels))
	}

	params, err := checkSchedule(params)
	if err != nil {
		return params, err
	}

	return checkRemovals(params)
}

func checkSchedule(params PlanParams) (PlanParams, error) {
	checked, reason := schedule.Check(params.schedule())
	if reason != "" {
		return params, invalid(reason)
	}

	params.Weekday = checked.Weekday

	return params, nil
}

func checkRemovals(params PlanParams) (PlanParams, error) {
	for _, value := range []*int{params.ContainerDays, params.ImageDays, params.BuildCacheDays} {
		if value != nil && (*value < 0 || *value > maxDays) {
			return params, invalid(fmt.Sprintf("A number of days is between 0 and %d.", maxDays))
		}
	}

	if params.ContainerDays == nil && params.ImageDays == nil && params.BuildCacheDays == nil && !params.Networks {
		return params, invalid("Choose at least one thing for the plan to remove.")
	}

	if params.ImageDays == nil {
		params.AllImages = false
	}

	return params, nil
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

	if err := queries.AddCleanupPlanChannels(ctx, store.AddCleanupPlanChannelsParams{PlanID: planID, ChannelIds: ids}); err != nil {
		return fmt.Errorf("setting cleanup plan channels: %w", err)
	}

	return nil
}

func scopeErrorOr(err error, doing string) error {
	if store.IsForeignKeyViolation(err) {
		return invalid("The server or group of the plan does not exist anymore.")
	}

	return fmt.Errorf("%s: %w", doing, err)
}

func notFoundOr(err error, doing string) error {
	if store.IsNotFound(err) {
		return ErrNotFound
	}

	return fmt.Errorf("%s: %w", doing, err)
}

func toPlan(row store.CleanupPlan, channelIDs []uuid.UUID) Plan {
	if channelIDs == nil {
		channelIDs = []uuid.UUID{}
	}

	return Plan{
		ID:             row.ID,
		Name:           row.Name,
		ServerID:       row.ServerID,
		GroupID:        row.GroupID,
		Frequency:      row.Frequency,
		Weekday:        fromInt16(row.Weekday),
		Minute:         int(row.MinuteOfDay),
		ContainerDays:  fromInt32(row.ContainerDays),
		ImageDays:      fromInt32(row.ImageDays),
		AllImages:      row.AllImages,
		BuildCacheDays: fromInt32(row.BuildCacheDays),
		Networks:       row.Networks,
		IsEnabled:      row.IsEnabled,
		ChannelIDs:     channelIDs,
		NextRunAt:      row.NextRunAt,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}
}

func toInt16(value *int) *int16 {
	if value == nil {
		return nil
	}

	converted := int16(*value) // #nosec G115 -- checked to be a weekday

	return &converted
}

func toInt32(value *int) *int32 {
	if value == nil {
		return nil
	}

	converted := int32(*value) // #nosec G115 -- checked to be at most maxDays

	return &converted
}

func fromInt16(value *int16) *int {
	if value == nil {
		return nil
	}

	converted := int(*value)

	return &converted
}

func fromInt32(value *int32) *int {
	if value == nil {
		return nil
	}

	converted := int(*value)

	return &converted
}
