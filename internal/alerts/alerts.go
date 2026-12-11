// Package alerts watches servers, their containers and uptime checks and
// says when something is wrong.
//
// A rule says what is wrong: a server is offline, or its CPU, memory or
// fullest disk is above a threshold, for at least a while; or an uptime
// check is down, or the certificate of its address runs out soon. Every 15
// seconds Kaze checks each rule against the servers it covers. When a
// condition has lasted long enough the rule fires: Kaze records an event
// and notifies the rule's channels once. When the condition ends Kaze
// notifies once more and closes the event.
//
// A container rule says a container crashed and stayed down, keeps
// restarting, or is unhealthy. Containers that a person switched off on
// their page are left alone.
//
// What is checked is what Kaze already holds: whether the server's agent is
// connected, the newest sample of its metrics, what the uptime checks
// found last, and what Docker's events said of the containers. Nothing is
// asked of a server for alerts.
package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/containerwatch"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// checkInterval is how often every rule is checked.
	checkInterval = 15 * time.Second
	// sendTimeout is how long one attempt to reach a channel may take.
	sendTimeout = 10 * time.Second
	// eventRetention is how long an ended event is kept.
	eventRetention = 365 * 24 * time.Hour
	// maxChannelsPerRule keeps a rule from notifying half the world.
	maxChannelsPerRule = 10
	// minOfflineDuration keeps an offline rule from firing for an agent
	// that reconnects after Kaze or the network restarted.
	minOfflineDuration = time.Minute
	// maxDuration is the longest a condition can be asked to last.
	maxDuration = 24 * time.Hour
	// maxThresholdDays is the most days ahead a certificate rule looks.
	maxThresholdDays = 365
	// minRestarts and maxRestarts bound how many restarts a restart rule
	// waits for, and minRestartWindow how short its window may be.
	minRestarts      = 2
	maxRestarts      = 100
	minRestartWindow = time.Minute
	// maxContainerName is the longest container or project name a rule
	// may name.
	maxContainerName = 255
	// maxCPUPct is the highest threshold of a container CPU rule: 64
	// cores.
	maxCPUPct = 6400
	// rebootHold is how long after a reboot from the dashboard its offline
	// rules wait.
	rebootHold = 5 * time.Minute
	// maxNameLength is the longest name of a rule or channel.
	maxNameLength = 64
	// defaultTelegramBase is where the Telegram bot API is.
	defaultTelegramBase = "https://api.telegram.org"
	// timeFormat is how times are written in notifications.
	timeFormat = time.RFC3339
)

// The kinds of rule.
const (
	RuleOffline = "offline"
	RuleCPU     = "cpu"
	RuleMemory  = "memory"
	RuleDisk    = "disk"
	// RuleCheckDown fires while an uptime check is down.
	RuleCheckDown = "check_down"
	// RuleCertExpiring fires when the certificate of a check's address runs
	// out within a number of days.
	RuleCertExpiring = "cert_expiring"
	// RuleContainerDown fires while a container that crashed has not run
	// again for the rule's time.
	RuleContainerDown = "container_down"
	// RuleContainerRestarting fires when a container started again by
	// itself a number of times within the rule's time.
	RuleContainerRestarting = "container_restarting"
	// RuleContainerUnhealthy fires while Docker's health check has called
	// a container unhealthy for the rule's time.
	RuleContainerUnhealthy = "container_unhealthy"
	// RuleContainerMemory fires while a container uses more than the
	// threshold of its memory limit, or of the server's memory without
	// one, for the rule's time.
	RuleContainerMemory = "container_memory"
	// RuleContainerCPU fires while a container uses more than the
	// threshold of a core, or of its CPU limit, for the rule's time.
	RuleContainerCPU = "container_cpu"
)

// isContainerKind reports whether rules of a kind watch containers.
func isContainerKind(kind string) bool {
	switch kind {
	case RuleContainerDown, RuleContainerRestarting, RuleContainerUnhealthy, RuleContainerMemory, RuleContainerCPU:
		return true
	default:
		return false
	}
}

// isUsageKind reports whether rules of a kind judge what a container
// uses, from readings Kaze takes for them.
func isUsageKind(kind string) bool {
	return kind == RuleContainerMemory || kind == RuleContainerCPU
}

// isCheckKind reports whether rules of a kind watch uptime checks rather
// than servers.
func isCheckKind(kind string) bool {
	return kind == RuleCheckDown || kind == RuleCertExpiring
}

// How an event ended.
const (
	ResolutionRecovered   = "recovered"
	ResolutionRuleChanged = "rule_changed"
)

// Errors returned by this package. Callers match them with errors.Is.
var (
	// ErrNotFound is returned for a rule or channel that does not exist.
	ErrNotFound = errors.New("alerts: not found")
	// ErrInvalid is returned for settings that cannot be used. The error
	// is an *InvalidError that says why, in words for people.
	ErrInvalid = errors.New("alerts: invalid settings")
	// ErrNameTaken is returned for a channel name already in use.
	ErrNameTaken = errors.New("alerts: name already in use")
	// ErrEmailOff is returned for an email channel while Kaze has no SMTP
	// server set up.
	ErrEmailOff = errors.New("alerts: email is not set up")
)

// InvalidError says what is wrong with settings. It matches ErrInvalid.
type InvalidError struct {
	Reason string
}

func (e *InvalidError) Error() string { return "alerts: " + e.Reason }

// Is reports whether target is ErrInvalid.
func (e *InvalidError) Is(target error) bool { return target == ErrInvalid }

func invalid(reason string) error { return &InvalidError{Reason: reason} }

// ServerLister lists the servers Kaze manages.
type ServerLister interface {
	ListServers(ctx context.Context, scope access.Scope) ([]fleet.Server, error)
}

// ContainerSource says what is known of the containers of a server. The
// containerwatch Watcher is one.
type ContainerSource interface {
	Containers(serverID uuid.UUID) (containers []containerwatch.Container, isLive, isKnown bool)
	// Measure asks for what the named containers of a server use to be
	// read. Each call replaces the one before for the server.
	Measure(serverID uuid.UUID, names []string)
}

// RebootSource says whether Kaze rebooted a server lately.
type RebootSource interface {
	RebootedWithin(serverID uuid.UUID, span time.Duration) bool
}

// StatusSource says whether a server's agent is connected.
type StatusSource interface {
	Status(serverID uuid.UUID) hub.Status
}

// SampleSource gives the newest metrics sample of a server, if it arrived
// no longer than maxAge ago.
type SampleSource interface {
	LatestWithin(serverID uuid.UUID, maxAge time.Duration) (tunnel.MetricsSample, bool)
}

// Mailer sends email.
type Mailer interface {
	Send(ctx context.Context, to []string, subject, body string) error
}

// Channel is where notifications go. Its secret settings are never part of
// it: Target says where it sends without them.
type Channel struct {
	ID        uuid.UUID
	Name      string
	Kind      string
	Target    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Rule says when to notify.
type Rule struct {
	ID   uuid.UUID
	Name string
	Kind string
	// ThresholdPct is set for CPU, memory and disk rules.
	ThresholdPct *float64
	// ThresholdDays is set for certificate rules.
	ThresholdDays *int
	// ThresholdCount is set for restart rules: how many restarts within
	// Duration.
	ThresholdCount *int
	Duration       time.Duration
	// ServerID or GroupID limit a server rule to one server or one group,
	// and CheckID or GroupID a check rule to one check or the checks of
	// one group. None means every server, or every check.
	ServerID *uuid.UUID
	CheckID  *uuid.UUID
	GroupID  *uuid.UUID
	// ContainerName or Project limit a container rule on one server to one
	// container, or to the containers of one Compose project.
	ContainerName *string
	Project       *string
	IsEnabled     bool
	ChannelIDs    []uuid.UUID
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// RuleParams describes a rule to create, or what a rule becomes. The kind
// of a rule cannot change.
type RuleParams struct {
	Name           string
	Kind           string
	ThresholdPct   *float64
	ThresholdDays  *int
	ThresholdCount *int
	Duration       time.Duration
	ServerID       *uuid.UUID
	CheckID        *uuid.UUID
	GroupID        *uuid.UUID
	ContainerName  *string
	Project        *string
	IsEnabled      bool
	ChannelIDs     []uuid.UUID
}

// Event is one time a rule fired for a server or an uptime check. Either
// ServerName or CheckName is set.
type Event struct {
	ID         uuid.UUID
	RuleID     *uuid.UUID
	RuleName   string
	Kind       string
	ServerID   *uuid.UUID
	ServerName *string
	CheckID    *uuid.UUID
	CheckName  *string
	// ContainerName is set, with the server, for an alert about a
	// container.
	ContainerName *string
	GroupID       *uuid.UUID
	Message       string
	StartedAt     time.Time
	// ResolvedAt and Resolution are nil while the event is open.
	ResolvedAt    *time.Time
	Resolution    *string
	DeliveryError *string
}

// EventFilter narrows a list of events.
type EventFilter struct {
	AllGroups bool
	GroupIDs  []uuid.UUID
	OnlyOpen  bool
	// BeforeID continues a list after the event with this ID.
	BeforeID *uuid.UUID
	Limit    int
}

// Service manages rules, channels and events, and checks the rules. Create
// one with New and run its checks with Run.
type Service struct {
	pool    *pgxpool.Pool
	queries *store.Queries
	sealer  *secret.Sealer
	servers ServerLister
	status  StatusSource
	samples SampleSource
	// containers and reboots are nil when Kaze does not watch containers.
	containers ContainerSource
	reboots    RebootSource
	mailer     Mailer
	// publicURL is where the dashboard is, for links in notifications.
	publicURL *url.URL
	logger    *slog.Logger

	client       *http.Client
	telegramBase string
	now          func() time.Time
	interval     time.Duration
	retryDelays  []time.Duration

	// outbox holds notifications waiting to be sent.
	outbox chan delivery

	// watches is the state of every rule and server pair, kept by the
	// checks alone.
	watches map[watchKey]*watch

	// checked is closed and replaced after every round of checks, for
	// tests that wait for one.
	checkedMu sync.Mutex
	checked   chan struct{}
}

// Option changes how a Service behaves.
type Option func(*Service)

// WithClock replaces the clock, for tests.
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithInterval changes how often the rules are checked, for tests.
func WithInterval(interval time.Duration) Option {
	return func(s *Service) { s.interval = interval }
}

// WithRetryDelays changes the waits between attempts to reach a channel,
// for tests.
func WithRetryDelays(delays ...time.Duration) Option {
	return func(s *Service) { s.retryDelays = delays }
}

// WithContainers lets container rules judge containers by what source
// knows of them. Without it, container rules never fire.
func WithContainers(source ContainerSource) Option {
	return func(s *Service) { s.containers = source }
}

// WithReboots makes offline rules wait after a reboot from the dashboard.
func WithReboots(source RebootSource) Option {
	return func(s *Service) { s.reboots = source }
}

// WithTelegramBase changes where the Telegram bot API is, for tests.
func WithTelegramBase(base string) Option {
	return func(s *Service) { s.telegramBase = strings.TrimRight(base, "/") }
}

// New returns a Service. mailer may be nil when Kaze has no SMTP server;
// email channels are then refused.
func New(
	pool *pgxpool.Pool,
	sealer *secret.Sealer,
	servers ServerLister,
	status StatusSource,
	samples SampleSource,
	mailer Mailer,
	publicURL *url.URL,
	logger *slog.Logger,
	opts ...Option,
) *Service {
	s := &Service{
		pool:      pool,
		queries:   store.New(pool),
		sealer:    sealer,
		servers:   servers,
		status:    status,
		samples:   samples,
		mailer:    mailer,
		publicURL: publicURL,
		logger:    logger,
		client: &http.Client{
			Timeout: sendTimeout,
			// A redirect is not followed: the address someone entered is
			// the only one Kaze posts to.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		telegramBase: defaultTelegramBase,
		now:          time.Now,
		interval:     checkInterval,
		retryDelays:  defaultRetryDelays,
		outbox:       make(chan delivery, outboxSize),
		watches:      map[watchKey]*watch{},
		checked:      make(chan struct{}),
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// IsEmailEnabled reports whether Kaze can send email.
func (s *Service) IsEmailEnabled() bool { return s.mailer != nil }

// ListChannels returns every channel, by name.
func (s *Service) ListChannels(ctx context.Context) ([]Channel, error) {
	rows, err := s.queries.ListAlertChannels(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing alert channels: %w", err)
	}

	channels := make([]Channel, 0, len(rows))
	for _, row := range rows {
		channels = append(channels, toChannel(row))
	}

	return channels, nil
}

// GetChannel returns one channel.
func (s *Service) GetChannel(ctx context.Context, id uuid.UUID) (Channel, error) {
	row, err := s.queries.GetAlertChannel(ctx, id)
	if err != nil {
		return Channel{}, notFoundOr(err, "getting alert channel")
	}

	return toChannel(row), nil
}

// CreateChannel adds a channel.
func (s *Service) CreateChannel(ctx context.Context, params ChannelParams, createdBy *uuid.UUID) (Channel, error) {
	name, err := checkName(params.Name)
	if err != nil {
		return Channel{}, err
	}

	if !isChannelKind(params.Kind) {
		return Channel{}, invalid("The kind of channel must be webhook, slack, discord, telegram or email.")
	}

	config := cleanConfig(params.Kind, channelConfig{
		URL:       params.URL,
		BotToken:  params.BotToken,
		ChatID:    params.ChatID,
		Addresses: params.Addresses,
	})

	target, err := s.checkConfig(params.Kind, config)
	if err != nil {
		return Channel{}, err
	}

	sealed, err := s.sealConfig(config)
	if err != nil {
		return Channel{}, err
	}

	row, err := s.queries.CreateAlertChannel(ctx, store.CreateAlertChannelParams{
		ID:        uuid.Must(uuid.NewV7()),
		Name:      name,
		Kind:      params.Kind,
		ConfigEnc: sealed,
		Target:    target,
		CreatedBy: createdBy,
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			return Channel{}, ErrNameTaken
		}

		return Channel{}, fmt.Errorf("creating alert channel: %w", err)
	}

	return toChannel(row), nil
}

// UpdateChannel changes a channel.
func (s *Service) UpdateChannel(ctx context.Context, id uuid.UUID, update ChannelUpdate) (Channel, error) {
	row, err := s.queries.GetAlertChannel(ctx, id)
	if err != nil {
		return Channel{}, notFoundOr(err, "getting alert channel")
	}

	config, err := s.openConfig(row.ConfigEnc)
	if err != nil {
		return Channel{}, err
	}

	name := row.Name
	if update.Name != nil {
		if name, err = checkName(*update.Name); err != nil {
			return Channel{}, err
		}
	}

	if update.URL != nil {
		config.URL = *update.URL
	}

	if update.BotToken != nil {
		config.BotToken = *update.BotToken
	}

	if update.ChatID != nil {
		config.ChatID = *update.ChatID
	}

	if update.Addresses != nil {
		config.Addresses = update.Addresses
	}

	config = cleanConfig(row.Kind, config)

	target, err := s.checkConfig(row.Kind, config)
	if err != nil {
		return Channel{}, err
	}

	sealed, err := s.sealConfig(config)
	if err != nil {
		return Channel{}, err
	}

	updated, err := s.queries.UpdateAlertChannel(ctx, store.UpdateAlertChannelParams{
		ID:        id,
		Name:      name,
		ConfigEnc: sealed,
		Target:    target,
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			return Channel{}, ErrNameTaken
		}

		return Channel{}, notFoundOr(err, "updating alert channel")
	}

	return toChannel(updated), nil
}

// DeleteChannel removes a channel. Rules that used it no longer notify it.
func (s *Service) DeleteChannel(ctx context.Context, id uuid.UUID) error {
	deleted, err := s.queries.DeleteAlertChannel(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting alert channel: %w", err)
	}

	if deleted == 0 {
		return ErrNotFound
	}

	return nil
}

// TestChannel sends a test notification to a channel now and says whether
// it arrived.
func (s *Service) TestChannel(ctx context.Context, id uuid.UUID) error {
	row, err := s.queries.GetAlertChannel(ctx, id)
	if err != nil {
		return notFoundOr(err, "getting alert channel")
	}

	config, err := s.openConfig(row.ConfigEnc)
	if err != nil {
		return err
	}

	note := Notification{
		State:   StateTest,
		Message: fmt.Sprintf("A test from Kaze. The channel %q works.", row.Name),
		URL:     s.link("/alerts"),
	}

	return s.deliver(ctx, row.Kind, config, note)
}

// ListRules returns every rule, by name.
func (s *Service) ListRules(ctx context.Context) ([]Rule, error) {
	rows, err := s.queries.ListAlertRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing alert rules: %w", err)
	}

	links, err := s.queries.ListAlertRuleChannels(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing alert rule channels: %w", err)
	}

	channelsOf := map[uuid.UUID][]uuid.UUID{}
	for _, link := range links {
		channelsOf[link.RuleID] = append(channelsOf[link.RuleID], link.ChannelID)
	}

	rules := make([]Rule, 0, len(rows))
	for _, row := range rows {
		rules = append(rules, toRule(row, channelsOf[row.ID]))
	}

	return rules, nil
}

// GetRule returns one rule.
func (s *Service) GetRule(ctx context.Context, id uuid.UUID) (Rule, error) {
	row, err := s.queries.GetAlertRule(ctx, id)
	if err != nil {
		return Rule{}, notFoundOr(err, "getting alert rule")
	}

	channelIDs, err := s.queries.ListChannelsOfRule(ctx, id)
	if err != nil {
		return Rule{}, fmt.Errorf("listing channels of alert rule: %w", err)
	}

	return toRule(row, channelIDs), nil
}

// CreateRule adds a rule.
func (s *Service) CreateRule(ctx context.Context, params RuleParams, createdBy *uuid.UUID) (Rule, error) {
	params, err := checkRule(params)
	if err != nil {
		return Rule{}, err
	}

	var created store.AlertRule

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		if err := checkChannels(ctx, queries, params.ChannelIDs); err != nil {
			return err
		}

		var err error

		created, err = queries.CreateAlertRule(ctx, store.CreateAlertRuleParams{
			ID:              uuid.Must(uuid.NewV7()),
			Name:            params.Name,
			Kind:            params.Kind,
			ThresholdPct:    toFloat32(params.ThresholdPct),
			ThresholdDays:   toInt32(params.ThresholdDays),
			ThresholdCount:  toInt32(params.ThresholdCount),
			DurationSeconds: int32(params.Duration / time.Second), // #nosec G115 -- checked to be at most a day
			ServerID:        params.ServerID,
			CheckID:         params.CheckID,
			GroupID:         params.GroupID,
			ContainerName:   params.ContainerName,
			Project:         params.Project,
			IsEnabled:       params.IsEnabled,
			CreatedBy:       createdBy,
		})
		if err != nil {
			return scopeErrorOr(err, "creating alert rule")
		}

		return setChannels(ctx, queries, created.ID, params.ChannelIDs)
	})
	if err != nil {
		return Rule{}, err
	}

	return toRule(created, params.ChannelIDs), nil
}

// UpdateRule changes a rule. An event of the rule that is open ends
// without a notification: what it was about may no longer apply.
func (s *Service) UpdateRule(ctx context.Context, id uuid.UUID, params RuleParams) (Rule, error) {
	var updated store.AlertRule

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		current, err := queries.LockAlertRule(ctx, id)
		if err != nil {
			return notFoundOr(err, "getting alert rule")
		}

		// The kind stays: a CPU rule that becomes a disk rule is another
		// rule, and its history would read wrong.
		params.Kind = current.Kind

		if params, err = checkRule(params); err != nil {
			return err
		}

		if err := checkChannels(ctx, queries, params.ChannelIDs); err != nil {
			return err
		}

		updated, err = queries.UpdateAlertRule(ctx, store.UpdateAlertRuleParams{
			ID:              id,
			Name:            params.Name,
			ThresholdPct:    toFloat32(params.ThresholdPct),
			ThresholdDays:   toInt32(params.ThresholdDays),
			ThresholdCount:  toInt32(params.ThresholdCount),
			DurationSeconds: int32(params.Duration / time.Second), // #nosec G115 -- checked to be at most a day
			ServerID:        params.ServerID,
			CheckID:         params.CheckID,
			GroupID:         params.GroupID,
			ContainerName:   params.ContainerName,
			Project:         params.Project,
			IsEnabled:       params.IsEnabled,
		})
		if err != nil {
			return scopeErrorOr(err, "updating alert rule")
		}

		if _, err := queries.ResolveOpenAlertEventsOfRule(ctx, &id); err != nil {
			return fmt.Errorf("ending events of alert rule: %w", err)
		}

		if err := queries.ClearAlertRuleChannels(ctx, id); err != nil {
			return fmt.Errorf("clearing alert rule channels: %w", err)
		}

		return setChannels(ctx, queries, id, params.ChannelIDs)
	})
	if err != nil {
		return Rule{}, err
	}

	return toRule(updated, params.ChannelIDs), nil
}

// DeleteRule removes a rule. Its events stay in the history, ended.
func (s *Service) DeleteRule(ctx context.Context, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		if _, err := queries.ResolveOpenAlertEventsOfRule(ctx, &id); err != nil {
			return fmt.Errorf("ending events of alert rule: %w", err)
		}

		deleted, err := queries.DeleteAlertRule(ctx, id)
		if err != nil {
			return fmt.Errorf("deleting alert rule: %w", err)
		}

		if deleted == 0 {
			return ErrNotFound
		}

		return nil
	})
}

// ListEvents returns events, newest first.
func (s *Service) ListEvents(ctx context.Context, filter EventFilter) ([]Event, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}

	params := store.ListAlertEventsParams{
		AllGroups: filter.AllGroups,
		GroupIds:  filter.GroupIDs,
		OnlyOpen:  filter.OnlyOpen,
		MaxRows:   int32(limit), // #nosec G115 -- at most 200
	}

	if params.GroupIds == nil {
		params.GroupIds = []uuid.UUID{}
	}

	if filter.BeforeID != nil {
		// The cursor is the event itself: the list goes on after its
		// start time and ID.
		before, err := s.queries.GetAlertEvent(ctx, *filter.BeforeID)
		if err != nil {
			return nil, notFoundOr(err, "getting alert event")
		}

		params.BeforeStartedAt = &before.StartedAt
		params.BeforeID = &before.ID
	}

	rows, err := s.queries.ListAlertEvents(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("listing alert events: %w", err)
	}

	events := make([]Event, 0, len(rows))
	for _, row := range rows {
		events = append(events, toEvent(row))
	}

	return events, nil
}

// checkRule checks a rule's settings and returns them cleaned up.
func checkRule(params RuleParams) (RuleParams, error) {
	name, err := checkName(params.Name)
	if err != nil {
		return params, err
	}

	params.Name = name
	params.ContainerName = trimmedOrNil(params.ContainerName)
	params.Project = trimmedOrNil(params.Project)

	if err := checkCondition(params); err != nil {
		return params, err
	}

	if params.Duration < 0 || params.Duration > maxDuration {
		return params, invalid("How long it must last is at most a day.")
	}

	params.Duration = params.Duration.Truncate(time.Second)

	if err := checkScope(params); err != nil {
		return params, err
	}

	if len(params.ChannelIDs) > maxChannelsPerRule {
		return params, invalid(fmt.Sprintf("A rule notifies at most %d channels.", maxChannelsPerRule))
	}

	params.ChannelIDs = unique(params.ChannelIDs)

	return params, nil
}

// checkCondition checks what a rule watches for, by its kind.
func checkCondition(params RuleParams) error {
	if err := checkCounts(params); err != nil {
		return err
	}

	switch params.Kind {
	case RuleCheckDown, RuleCertExpiring:
		return checkCheckCondition(params)
	case RuleContainerDown, RuleContainerRestarting, RuleContainerUnhealthy, RuleContainerMemory, RuleContainerCPU:
		return checkContainerCondition(params)
	case RuleOffline:
		if params.ThresholdPct != nil {
			return invalid("An offline rule has no threshold.")
		}

		if params.Duration < minOfflineDuration {
			return invalid("An offline rule waits at least a minute, so an agent that reconnects quickly does not set it off.")
		}
	case RuleCPU, RuleMemory, RuleDisk:
		if params.ThresholdPct == nil || *params.ThresholdPct <= 0 || *params.ThresholdPct > 100 {
			return invalid("The threshold is a percentage above 0 and at most 100.")
		}
	default:
		return invalid("The kind of rule must be offline, cpu, memory, disk, check_down, cert_expiring, " +
			"container_down, container_restarting, container_unhealthy, container_memory or container_cpu.")
	}

	return nil
}

// checkCounts refuses the numbers only other kinds of rules have.
func checkCounts(params RuleParams) error {
	if params.ThresholdDays != nil && params.Kind != RuleCertExpiring {
		return invalid("Only a certificate rule has a number of days.")
	}

	if params.ThresholdCount != nil && params.Kind != RuleContainerRestarting {
		return invalid("Only a restart rule has a number of restarts.")
	}

	return nil
}

// checkUsageThreshold checks the percentage of a container usage rule.
func checkUsageThreshold(params RuleParams) error {
	if params.Kind == RuleContainerCPU {
		// 100 is one core, so a container that may use several goes
		// above 100.
		if params.ThresholdPct == nil || *params.ThresholdPct <= 0 || *params.ThresholdPct > maxCPUPct {
			return invalid(fmt.Sprintf("The threshold is a percentage above 0 and at most %d, where 100 is one core.", maxCPUPct))
		}

		return nil
	}

	if params.ThresholdPct == nil || *params.ThresholdPct <= 0 || *params.ThresholdPct > 100 {
		return invalid("The threshold is a percentage above 0 and at most 100.")
	}

	return nil
}

// checkCheckCondition checks what a rule about uptime checks watches for.
func checkCheckCondition(params RuleParams) error {
	if params.Kind == RuleCheckDown {
		if params.ThresholdPct != nil {
			return invalid("A rule for a check that is down has no threshold.")
		}

		return nil
	}

	if params.ThresholdPct != nil {
		return invalid("A certificate rule has a number of days, not a percentage.")
	}

	if params.ThresholdDays == nil || *params.ThresholdDays < 1 || *params.ThresholdDays > maxThresholdDays {
		return invalid(fmt.Sprintf("A certificate rule looks 1 to %d days ahead.", maxThresholdDays))
	}

	return nil
}

// checkContainerCondition checks what a rule about containers watches for.
func checkContainerCondition(params RuleParams) error {
	if isUsageKind(params.Kind) {
		return checkUsageThreshold(params)
	}

	if params.ThresholdPct != nil {
		return invalid("A container rule of this kind has no percentage.")
	}

	if params.Kind != RuleContainerRestarting {
		return nil
	}

	if params.ThresholdCount == nil || *params.ThresholdCount < minRestarts || *params.ThresholdCount > maxRestarts {
		return invalid(fmt.Sprintf("A restart rule waits for %d to %d restarts.", minRestarts, maxRestarts))
	}

	if params.Duration < minRestartWindow {
		return invalid("A restart rule counts the restarts of at least a minute.")
	}

	return nil
}

// checkScope checks what a rule covers: servers for a server rule, checks
// for a check rule, containers for a container rule.
func checkScope(params RuleParams) error {
	if err := checkContainerScope(params); err != nil {
		return err
	}

	if isCheckKind(params.Kind) {
		if params.ServerID != nil {
			return invalid("A rule about uptime checks covers checks, not a server.")
		}

		if params.CheckID != nil && params.GroupID != nil {
			return invalid("A rule is for one check, one group or every check, not a check and a group.")
		}

		return nil
	}

	if params.CheckID != nil {
		return invalid("A rule about servers covers servers, not an uptime check.")
	}

	if params.ServerID != nil && params.GroupID != nil {
		return invalid("A rule is for one server, one group or every server, not a server and a group.")
	}

	return nil
}

// checkContainerScope checks the container or project a rule names, if
// any.
func checkContainerScope(params RuleParams) error {
	if params.ContainerName == nil && params.Project == nil {
		return nil
	}

	switch {
	case !isContainerKind(params.Kind):
		return invalid("Only a container rule names a container or a project.")
	case params.ServerID == nil:
		return invalid("A container or a project is named on one server: choose the server too.")
	case params.ContainerName != nil && params.Project != nil:
		return invalid("A rule is for one container or one project, not both.")
	}

	for _, name := range []*string{params.ContainerName, params.Project} {
		if name != nil && (len(*name) > maxContainerName || strings.ContainsAny(*name, "/\x00")) {
			return invalid(fmt.Sprintf("A container or project name has 1 to %d characters and no slash.", maxContainerName))
		}
	}

	return nil
}

// trimmedOrNil drops the spaces around a name, and the name when nothing
// is left.
func trimmedOrNil(name *string) *string {
	if name == nil {
		return nil
	}

	trimmed := strings.TrimSpace(*name)
	if trimmed == "" {
		return nil
	}

	return &trimmed
}

func checkName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || len([]rune(name)) > maxNameLength {
		return "", invalid(fmt.Sprintf("Enter a name of at most %d characters.", maxNameLength))
	}

	return name, nil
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

func setChannels(ctx context.Context, queries *store.Queries, ruleID uuid.UUID, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}

	if err := queries.AddAlertRuleChannels(ctx, store.AddAlertRuleChannelsParams{RuleID: ruleID, ChannelIds: ids}); err != nil {
		return fmt.Errorf("setting alert rule channels: %w", err)
	}

	return nil
}

// scopeErrorOr turns a rule's server or group that does not exist into
// words.
func scopeErrorOr(err error, doing string) error {
	if store.IsForeignKeyViolation(err) {
		return invalid("The server, check or group of the rule does not exist anymore.")
	}

	return fmt.Errorf("%s: %w", doing, err)
}

func notFoundOr(err error, doing string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}

	return fmt.Errorf("%s: %w", doing, err)
}

func (s *Service) sealConfig(config channelConfig) ([]byte, error) {
	plain, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("encoding channel settings: %w", err)
	}

	sealed, err := s.sealer.Seal(plain)
	if err != nil {
		return nil, fmt.Errorf("encrypting channel settings: %w", err)
	}

	return sealed, nil
}

func (s *Service) openConfig(sealed []byte) (channelConfig, error) {
	plain, err := s.sealer.Open(sealed)
	if err != nil {
		return channelConfig{}, fmt.Errorf("decrypting channel settings: %w", err)
	}

	var config channelConfig
	if err := json.Unmarshal(plain, &config); err != nil {
		return channelConfig{}, fmt.Errorf("decoding channel settings: %w", err)
	}

	return config, nil
}

// link is an address in the dashboard. path is one of Kaze's own pages.
func (s *Service) link(path string) string {
	if s.publicURL == nil {
		return ""
	}

	return s.publicURL.JoinPath(path).String() // #nosec G125 -- fixed paths and server IDs, never input
}

func toChannel(row store.AlertChannel) Channel {
	return Channel{
		ID:        row.ID,
		Name:      row.Name,
		Kind:      row.Kind,
		Target:    row.Target,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
}

func toRule(row store.AlertRule, channelIDs []uuid.UUID) Rule {
	rule := Rule{
		ID:            row.ID,
		Name:          row.Name,
		Kind:          row.Kind,
		Duration:      time.Duration(row.DurationSeconds) * time.Second,
		ServerID:      row.ServerID,
		CheckID:       row.CheckID,
		GroupID:       row.GroupID,
		ContainerName: row.ContainerName,
		Project:       row.Project,
		IsEnabled:     row.IsEnabled,
		ChannelIDs:    channelIDs,
		CreatedAt:     row.CreatedAt,
		UpdatedAt:     row.UpdatedAt,
	}

	if rule.ChannelIDs == nil {
		rule.ChannelIDs = []uuid.UUID{}
	}

	if row.ThresholdPct != nil {
		threshold := float64(*row.ThresholdPct)
		rule.ThresholdPct = &threshold
	}

	if row.ThresholdDays != nil {
		rule.ThresholdDays = new(int(*row.ThresholdDays))
	}

	if row.ThresholdCount != nil {
		rule.ThresholdCount = new(int(*row.ThresholdCount))
	}

	return rule
}

func toEvent(row store.AlertEvent) Event {
	return Event{
		ID:            row.ID,
		RuleID:        row.RuleID,
		RuleName:      row.RuleName,
		Kind:          row.Kind,
		ServerID:      row.ServerID,
		ServerName:    row.ServerName,
		CheckID:       row.CheckID,
		CheckName:     row.CheckName,
		ContainerName: row.ContainerName,
		GroupID:       row.GroupID,
		Message:       row.Message,
		StartedAt:     row.StartedAt,
		ResolvedAt:    row.ResolvedAt,
		Resolution:    row.Resolution,
		DeliveryError: row.DeliveryError,
	}
}

func toFloat32(value *float64) *float32 {
	if value == nil {
		return nil
	}

	converted := float32(*value)

	return &converted
}

func toInt32(value *int) *int32 {
	if value == nil {
		return nil
	}

	return new(int32(*value)) // #nosec G115 -- checked to be at most 365
}

func unique(ids []uuid.UUID) []uuid.UUID {
	seen := make(map[uuid.UUID]bool, len(ids))
	kept := make([]uuid.UUID, 0, len(ids))

	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			kept = append(kept, id)
		}
	}

	return kept
}
