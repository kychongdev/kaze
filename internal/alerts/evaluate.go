package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/containerwatch"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

type tunnelDisk = tunnel.DiskSample

const (
	// outboxSize is how many notifications may wait to be sent. More are
	// dropped, and their events say so.
	outboxSize = 256
	// senders is how many notifications are sent at the same time.
	senders = 4
	// pruneInterval is how often old events are deleted.
	pruneInterval = time.Hour
	// sampleMaxAge is the oldest metrics sample a rule is judged by. Agents
	// send one every 5 seconds.
	sampleMaxAge = time.Minute
)

// defaultRetryDelays are the waits before the second and third attempt to
// reach a channel.
var defaultRetryDelays = []time.Duration{5 * time.Second, 30 * time.Second}

// The states of a notification.
const (
	StateFiring   = "firing"
	StateResolved = "resolved"
	StateTest     = "test"
	// StateDeployFailed says that a deploy hook's run failed.
	StateDeployFailed = "deploy_failed"
	// StateCleanupFailed says that a cleanup plan's run failed.
	StateCleanupFailed = "cleanup_failed"
	// StateBackupFailed says that a backup plan's run failed.
	StateBackupFailed = "backup_failed"
)

// Notification is what a channel is told.
type Notification struct {
	State      string
	RuleID     uuid.UUID
	RuleName   string
	Kind       string
	ServerID   uuid.UUID
	ServerName string
	// CheckID and CheckName are set instead of the server for an alert
	// about an uptime check.
	CheckID   uuid.UUID
	CheckName string
	// ContainerName is set, with the server, for an alert about a
	// container.
	ContainerName string
	// Message says what was seen, such as "CPU at 97%".
	Message    string
	StartedAt  time.Time
	ResolvedAt *time.Time
	// URL is the server's or the check's page in the dashboard, or the
	// project's page for a failed deploy.
	URL string
	// Project and Hook name the Compose project and its deploy hook, for
	// a failed deploy.
	Project string
	Hook    string
	// Plan names the cleanup plan, for a failed cleanup.
	Plan string
}

// about names what the notification is about: the check, the container
// and its server, or the server.
func (n Notification) about() string {
	switch {
	case n.CheckName != "":
		return n.CheckName
	case n.ContainerName != "":
		return n.ContainerName + " on " + n.ServerName
	default:
		return n.ServerName
	}
}

// Subject is a one-line summary, for the subject of an email.
func (n Notification) Subject() string {
	switch n.State {
	case StateFiring:
		return fmt.Sprintf("[Kaze] %s: %s", n.about(), n.RuleName)
	case StateResolved:
		return fmt.Sprintf("[Kaze] Recovered: %s: %s", n.about(), n.RuleName)
	case StateDeployFailed:
		return fmt.Sprintf("[Kaze] %s: deploy of %s failed", n.ServerName, n.Project)
	case StateCleanupFailed:
		return fmt.Sprintf("[Kaze] %s: cleanup %s failed", n.ServerName, n.Plan)
	case StateBackupFailed:
		return fmt.Sprintf("[Kaze] %s: backup %s failed", n.ServerName, n.Plan)
	default:
		return "[Kaze] Test notification"
	}
}

// Text is the whole notification as plain text.
func (n Notification) Text() string {
	var text strings.Builder

	switch n.State {
	case StateFiring:
		fmt.Fprintf(&text, "Alert on %s: %s.\nRule: %s.", n.about(), n.Message, n.RuleName)
	case StateResolved:
		fmt.Fprintf(&text, "Recovered on %s: %s.\nRule: %s.", n.about(), n.Message, n.RuleName)
	case StateDeployFailed:
		fmt.Fprintf(&text, "The deploy of %s on %s failed: %s\nHook: %s.", n.Project, n.ServerName, n.Message, n.Hook)
	case StateCleanupFailed:
		fmt.Fprintf(&text, "The cleanup of %s did not go through: %s\nPlan: %s.", n.ServerName, n.Message, n.Plan)
	case StateBackupFailed:
		fmt.Fprintf(&text, "The backup of %s did not go through: %s\nPlan: %s.", n.ServerName, n.Message, n.Plan)
	default:
		text.WriteString(n.Message)
	}

	if n.URL != "" {
		text.WriteString("\n" + n.URL)
	}

	return text.String()
}

// delivery is what is waiting to be sent to the channels of a rule about
// one event: its firing, its recovery, or both in that order.
type delivery struct {
	eventID    uuid.UUID
	channelIDs []uuid.UUID
	notes      []Notification
}

type watchKey struct {
	ruleID uuid.UUID
	// subjectID is the server's or the uptime check's.
	subjectID uuid.UUID
	// container is the container's name, for a container rule.
	container string
}

// subject is what a rule watches: a server, a container of a server, or
// an uptime check.
type subject struct {
	id      uuid.UUID
	name    string
	groupID uuid.UUID
	// check is set for an uptime check.
	check *store.ListUptimeChecksForAlertsRow
	// container is set for a container of the server; isLive says whether
	// Kaze follows it now.
	container *containerwatch.Container
	isLive    bool
}

func serverSubject(server fleet.Server) subject {
	return subject{id: server.ID, name: server.Name, groupID: server.GroupID}
}

func checkSubject(check store.ListUptimeChecksForAlertsRow) subject {
	return subject{id: check.ID, name: check.Name, groupID: check.GroupID, check: &check}
}

// path is the subject's page in the dashboard.
func (s subject) path() string {
	switch {
	case s.check != nil:
		return "/uptime/" + s.id.String()
	case s.container != nil:
		return containerPath(s.id, s.container.Name)
	default:
		return "/servers/" + s.id.String()
	}
}

// containerPath is a container's page in the dashboard, by its name, which
// outlives its ID.
func containerPath(serverID uuid.UUID, name string) string {
	return "/servers/" + serverID.String() + "/containers/" + url.PathEscape(name)
}

// key is the watch of a rule on the subject.
func (s subject) key(ruleID uuid.UUID) watchKey {
	key := watchKey{ruleID: ruleID, subjectID: s.id}
	if s.container != nil {
		key.container = s.container.Name
	}

	return key
}

// note is a notification about the subject, with what it is about filled
// in.
func (s subject) note(note Notification) Notification {
	if s.check != nil {
		note.CheckID, note.CheckName = s.id, s.name
	} else {
		note.ServerID, note.ServerName = s.id, s.name
	}

	if s.container != nil {
		note.ContainerName = s.container.Name
	}

	return note
}

// watch is what the checks know about one rule and one subject.
type watch struct {
	// since is when the condition was first seen in a row; zero while it
	// does not hold.
	since time.Time
	// eventID is the open event while the rule fires; zero otherwise.
	eventID   uuid.UUID
	startedAt time.Time
	// ruleUpdatedAt is the version of the rule the watch belongs to. A
	// changed rule starts from nothing; zero adopts the current version.
	ruleUpdatedAt time.Time
}

// reading is what a check found.
type reading struct {
	// isKnown is false when there is nothing to judge by, such as no
	// metrics from a server that is offline. Nothing changes then.
	isKnown     bool
	isBreaching bool
	// since is when the condition began, when the reading knows; zero
	// counts from the first check that sees it.
	since time.Time
	// message says what was seen, in words.
	message string
}

// Run checks the rules every interval and sends notifications, until ctx
// is cancelled.
func (s *Service) Run(ctx context.Context) {
	if err := s.loadOpen(ctx); err != nil {
		s.logger.ErrorContext(ctx, "loading open alerts failed", slog.Any("error", err))
	}

	if err := s.queueUnnotified(ctx); err != nil {
		s.logger.ErrorContext(ctx, "loading unsent alert notifications failed", slog.Any("error", err))
	}

	var workers sync.WaitGroup

	for range senders {
		workers.Go(func() { s.send(ctx) })
	}

	defer workers.Wait()

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	lastPrune := time.Time{}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		now := s.now()

		if err := s.check(ctx, now); err != nil && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "checking alert rules failed", slog.Any("error", err))
		}

		if now.Sub(lastPrune) >= pruneInterval {
			lastPrune = now
			s.prune(ctx, now)
		}

		s.markChecked()
	}
}

// Checked returns a channel that is closed after the next round of checks
// ends, for tests.
func (s *Service) Checked() <-chan struct{} {
	s.checkedMu.Lock()
	defer s.checkedMu.Unlock()

	return s.checked
}

func (s *Service) markChecked() {
	s.checkedMu.Lock()
	defer s.checkedMu.Unlock()

	close(s.checked)
	s.checked = make(chan struct{})
}

// loadOpen picks up the events that were open when Kaze stopped, so a
// restart does not notify again.
func (s *Service) loadOpen(ctx context.Context) error {
	rows, err := s.queries.ListOpenAlertEvents(ctx)
	if err != nil {
		return fmt.Errorf("listing open alert events: %w", err)
	}

	for _, row := range rows {
		subjectID := row.ServerID
		if row.CheckID != nil {
			subjectID = row.CheckID
		}

		if row.RuleID == nil || subjectID == nil {
			s.resolveQuietly(ctx, row.ID)

			continue
		}

		s.watches[watchKey{ruleID: *row.RuleID, subjectID: *subjectID, container: valueOf(row.ContainerName)}] = &watch{
			since:     row.StartedAt,
			eventID:   row.ID,
			startedAt: row.StartedAt,
		}
	}

	return nil
}

// queueUnnotified queues the notifications Kaze had not finished sending
// when it stopped. A channel that got one just before may get it again:
// twice is better than never.
func (s *Service) queueUnnotified(ctx context.Context) error {
	rows, err := s.queries.ListUnnotifiedAlertEvents(ctx)
	if err != nil {
		return fmt.Errorf("listing unsent alert notifications: %w", err)
	}

	for _, row := range rows {
		// Without its rule the event has nobody to tell.
		var channelIDs []uuid.UUID

		if row.RuleID != nil {
			channelIDs, err = s.queries.ListChannelsOfRule(ctx, *row.RuleID)
			if err != nil {
				return fmt.Errorf("listing the channels of rule %s: %w", *row.RuleID, err)
			}
		}

		note := Notification{
			RuleName:      row.RuleName,
			Kind:          row.Kind,
			ServerName:    valueOf(row.ServerName),
			CheckName:     valueOf(row.CheckName),
			ContainerName: valueOf(row.ContainerName),
			StartedAt:     row.StartedAt,
		}

		if row.RuleID != nil {
			note.RuleID = *row.RuleID
		}

		if row.ServerID != nil {
			note.ServerID = *row.ServerID
			note.URL = s.link("/servers/" + row.ServerID.String())

			if row.ContainerName != nil {
				note.URL = s.link(containerPath(*row.ServerID, *row.ContainerName))
			}
		}

		if row.CheckID != nil {
			note.CheckID = *row.CheckID
			note.URL = s.link("/uptime/" + row.CheckID.String())
		}

		var notes []Notification

		if row.FiringNotifiedAt == nil {
			firing := note
			firing.State = StateFiring
			firing.Message = row.Message
			notes = append(notes, firing)
		}

		if row.ResolvedAt != nil && row.RecoveryNotifiedAt == nil {
			recovery := note
			recovery.State = StateResolved
			// What was measured at the recovery was not kept.
			recovery.Message = "back to normal after " + spanWords(row.ResolvedAt.Sub(row.StartedAt))
			recovery.ResolvedAt = row.ResolvedAt
			notes = append(notes, recovery)
		}

		s.queue(ctx, delivery{eventID: row.ID, channelIDs: channelIDs, notes: notes})
	}

	return nil
}

// check runs every enabled rule against the servers or uptime checks it
// covers.
func (s *Service) check(ctx context.Context, now time.Time) error {
	rules, err := s.queries.ListAlertRules(ctx)
	if err != nil {
		return fmt.Errorf("listing alert rules: %w", err)
	}

	channelsOf, err := s.ruleChannels(ctx)
	if err != nil {
		return err
	}

	servers, checks, err := s.subjects(ctx, rules)
	if err != nil {
		return err
	}

	covered := map[watchKey]bool{}
	// measured are the containers usage rules cover, by server.
	measured := map[uuid.UUID][]string{}

	containers, unknown, err := s.containerSubjects(ctx, rules, servers)
	if err != nil {
		return err
	}

	for _, row := range rules {
		if !row.IsEnabled {
			continue
		}

		rule := toRule(row, channelsOf[row.ID])

		candidates := servers

		switch {
		case isCheckKind(rule.Kind):
			candidates = checks
		case isContainerKind(rule.Kind):
			candidates = containers

			s.keepUnknown(rule.ID, unknown, covered)
		}

		for _, candidate := range candidates {
			if !covers(rule, candidate) {
				continue
			}

			key := candidate.key(rule.ID)
			covered[key] = true

			if isUsageKind(rule.Kind) {
				measured[candidate.id] = append(measured[candidate.id], candidate.container.Name)
			}

			s.step(ctx, now, key, rule, candidate)
		}
	}

	s.endUncovered(ctx, covered)
	s.askToMeasure(servers, measured)

	return nil
}

// askToMeasure tells the watcher which containers of each server the
// usage rules cover now, and that no others need reading.
func (s *Service) askToMeasure(servers []subject, measured map[uuid.UUID][]string) {
	if s.containers == nil {
		return
	}

	for _, server := range servers {
		names := measured[server.id]
		slices.Sort(names)

		s.containers.Measure(server.id, slices.Compact(names))
	}
}

// ruleChannels returns the channels of every rule.
func (s *Service) ruleChannels(ctx context.Context) (map[uuid.UUID][]uuid.UUID, error) {
	links, err := s.queries.ListAlertRuleChannels(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing alert rule channels: %w", err)
	}

	channelsOf := map[uuid.UUID][]uuid.UUID{}
	for _, link := range links {
		channelsOf[link.RuleID] = append(channelsOf[link.RuleID], link.ChannelID)
	}

	return channelsOf, nil
}

// keepUnknown keeps the watches of a container rule on the servers whose
// containers Kaze has not listed yet: until it has, it knows nothing of
// them, and the alerts it had stay as they are.
func (s *Service) keepUnknown(ruleID uuid.UUID, unknown map[uuid.UUID]bool, covered map[watchKey]bool) {
	for key := range s.watches {
		if key.ruleID == ruleID && key.container != "" && unknown[key.subjectID] {
			covered[key] = true
		}
	}
}

// endUncovered forgets the watches no rule covers now. A rule that was
// turned off or deleted, or a server, check or container that left a
// rule's scope, ends its events without a notification.
func (s *Service) endUncovered(ctx context.Context, covered map[watchKey]bool) {
	for key, current := range s.watches {
		if covered[key] {
			continue
		}

		if current.eventID != uuid.Nil {
			s.resolveQuietly(ctx, current.eventID)
		}

		delete(s.watches, key)
	}
}

// subjects lists what the rules may watch: the servers whose agent has
// connected once (one that never did is not set up yet), and the uptime
// checks that run. Checks are read only when a rule needs them.
func (s *Service) subjects(ctx context.Context, rules []store.AlertRule) (servers, checks []subject, err error) {
	all, err := s.servers.ListServers(ctx, access.Scope{All: true})
	if err != nil {
		return nil, nil, fmt.Errorf("listing servers: %w", err)
	}

	for _, server := range all {
		if server.LastSeenAt != nil {
			servers = append(servers, serverSubject(server))
		}
	}

	if !slices.ContainsFunc(rules, func(rule store.AlertRule) bool { return rule.IsEnabled && isCheckKind(rule.Kind) }) {
		return servers, nil, nil
	}

	rows, err := s.queries.ListUptimeChecksForAlerts(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing uptime checks: %w", err)
	}

	for _, row := range rows {
		checks = append(checks, checkSubject(row))
	}

	return servers, checks, nil
}

// containerSubjects lists the containers that container rules may watch,
// leaving out those switched off on their page, and the servers whose
// containers Kaze does not know yet.
func (s *Service) containerSubjects(
	ctx context.Context,
	rules []store.AlertRule,
	servers []subject,
) (containers []subject, unknown map[uuid.UUID]bool, err error) {
	unknown = map[uuid.UUID]bool{}

	hasRule := slices.ContainsFunc(rules, func(rule store.AlertRule) bool { return rule.IsEnabled && isContainerKind(rule.Kind) })
	if !hasRule || s.containers == nil {
		return nil, unknown, nil
	}

	off, err := s.switchedOff(ctx)
	if err != nil {
		return nil, nil, err
	}

	for _, server := range servers {
		items, isLive, isKnown := s.containers.Containers(server.id)
		if !isKnown {
			unknown[server.id] = true

			continue
		}

		for _, item := range items {
			if off.covers(server.id, item) {
				continue
			}

			candidate := server
			candidate.container = &item
			candidate.isLive = isLive
			containers = append(containers, candidate)
		}
	}

	return containers, unknown, nil
}

// covers reports whether a rule watches a subject of its kind.
func covers(rule Rule, candidate subject) bool {
	if candidate.container != nil {
		switch {
		case rule.ContainerName != nil && *rule.ContainerName != candidate.container.Name:
			return false
		case rule.Project != nil && *rule.Project != candidate.container.Project:
			return false
		}
	}

	switch {
	case rule.ServerID != nil:
		return *rule.ServerID == candidate.id
	case rule.CheckID != nil:
		return *rule.CheckID == candidate.id
	case rule.GroupID != nil:
		return *rule.GroupID == candidate.groupID
	default:
		return true
	}
}

// step moves one rule and subject on by one check.
func (s *Service) step(ctx context.Context, now time.Time, key watchKey, rule Rule, candidate subject) {
	current := s.watches[key]

	if current != nil && !current.ruleUpdatedAt.IsZero() && !current.ruleUpdatedAt.Equal(rule.UpdatedAt) {
		// The rule changed. Changing it ended its events; one this check
		// opened just before is ended here.
		if current.eventID != uuid.Nil {
			s.resolveQuietly(ctx, current.eventID)
		}

		current = nil
	}

	if current == nil {
		current = &watch{}
		s.watches[key] = current
	}

	current.ruleUpdatedAt = rule.UpdatedAt

	isFiring := current.eventID != uuid.Nil

	found := s.read(rule, candidate, now, isFiring)
	if !found.isKnown {
		return
	}

	if !found.isBreaching {
		current.since = time.Time{}

		if isFiring {
			s.recover(ctx, now, current, rule, candidate)
		}

		return
	}

	// A condition counts from the first check that sees it: Kaze cannot
	// know how long a server was offline before it started, or before the
	// rule was made.
	if current.since.IsZero() {
		current.since = now
		if !found.since.IsZero() {
			current.since = found.since
		}
	}

	if isFiring || now.Sub(current.since) < waitOf(rule) {
		return
	}

	s.fire(ctx, now, current, rule, candidate, found.message)
}

// waitOf is how long a condition must last before a rule fires. A restart
// rule fires at once: its time is the window it counts restarts in.
func waitOf(rule Rule) time.Duration {
	if rule.Kind == RuleContainerRestarting {
		return 0
	}

	return rule.Duration
}

// read checks the condition of a rule on a subject now.
func (s *Service) read(rule Rule, candidate subject, now time.Time, isFiring bool) reading {
	switch {
	case candidate.check != nil:
		return readCheck(rule, *candidate.check, now)
	case candidate.container != nil:
		if !candidate.isLive {
			return reading{}
		}

		return readContainer(rule, *candidate.container, now, isFiring)
	}

	status := s.status.Status(candidate.id)

	if rule.Kind == RuleOffline {
		// A reboot from the dashboard is not news while it lasts.
		if status != hub.StatusOnline && s.reboots != nil && s.reboots.RebootedWithin(candidate.id, rebootHold) {
			return reading{}
		}

		return readOffline(status)
	}

	// Metrics count only while they arrive: an offline server's last
	// sample says nothing about now.
	if status != hub.StatusOnline || rule.ThresholdPct == nil {
		return reading{}
	}

	// An old sample says nothing about now either: a server whose samples
	// stopped while its agent stays connected is not judged by them.
	sample, hasSample := s.samples.LatestWithin(candidate.id, sampleMaxAge)
	if !hasSample {
		return reading{}
	}

	what, value, isMeasured := measure(rule.Kind, sample)
	if !isMeasured {
		return reading{}
	}

	threshold := *rule.ThresholdPct

	if value > threshold {
		return reading{
			isKnown:     true,
			isBreaching: true,
			message:     fmt.Sprintf("%s at %s, above %s", what, formatPct(value), formatPct(threshold)),
		}
	}

	return reading{
		isKnown: true,
		message: fmt.Sprintf("%s at %s, back below %s", what, formatPct(value), formatPct(threshold)),
	}
}

func readOffline(status hub.Status) reading {
	switch status {
	case hub.StatusOnline:
		return reading{isKnown: true, message: "back online"}
	case hub.StatusOutdated:
		return reading{isKnown: true, isBreaching: true, message: "its agent is too old to connect, offline"}
	case hub.StatusOffline, hub.StatusUnknown:
		return reading{isKnown: true, isBreaching: true, message: "offline"}
	default:
		return reading{isKnown: true, isBreaching: true, message: "offline"}
	}
}

// measure picks what a rule of the kind looks at out of a sample, as a
// percentage, and says what it is.
func measure(kind string, sample tunnel.MetricsSample) (what string, value float64, isMeasured bool) {
	switch kind {
	case RuleCPU:
		return "CPU", sample.CPUPercent, true
	case RuleMemory:
		if sample.MemTotal == 0 {
			return "", 0, false
		}

		return "memory", percent(sample.MemUsed, sample.MemTotal), true
	case RuleDisk:
		mount, used, hasDisk := fullestDisk(sample.Disks)
		if !hasDisk {
			return "", 0, false
		}

		return "disk " + mount, used, true
	default:
		return "", 0, false
	}
}

func (s *Service) fire(ctx context.Context, now time.Time, current *watch, rule Rule, candidate subject, message string) {
	// A container's event reading says how long itself.
	if rule.Duration > 0 && (!isContainerKind(rule.Kind) || isUsageKind(rule.Kind)) {
		message += " for " + spanWords(now.Sub(current.since))
	}

	row, err := s.openEvent(ctx, now, rule, candidate, message)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// An event is open already that these checks did not know of.
			// It stands for this one.
			s.logger.WarnContext(ctx, "alert event already open", slog.String("rule_id", rule.ID.String()), slog.String("subject_id", candidate.id.String()))

			return
		}

		s.logger.ErrorContext(ctx, "recording an alert failed", slog.Any("error", err))

		return
	}

	current.eventID = row.ID
	current.startedAt = row.StartedAt

	s.logger.InfoContext(ctx, "alert fired",
		slog.String("rule_id", rule.ID.String()),
		slog.String("subject_id", candidate.id.String()),
		slog.String("kind", rule.Kind),
	)

	s.queue(ctx, delivery{
		eventID:    row.ID,
		channelIDs: rule.ChannelIDs,
		notes: []Notification{candidate.note(Notification{
			State:     StateFiring,
			RuleID:    rule.ID,
			RuleName:  rule.Name,
			Kind:      rule.Kind,
			Message:   message,
			StartedAt: row.StartedAt,
			URL:       s.link(candidate.path()),
		})},
	})
}

// openEvent records that a rule fired for a subject.
func (s *Service) openEvent(ctx context.Context, now time.Time, rule Rule, candidate subject, message string) (store.AlertEvent, error) {
	if candidate.container != nil {
		return s.queries.OpenContainerAlertEvent(ctx, store.OpenContainerAlertEventParams{
			ID:            uuid.Must(uuid.NewV7()),
			RuleID:        &rule.ID,
			RuleName:      rule.Name,
			Kind:          rule.Kind,
			ServerID:      &candidate.id,
			ServerName:    &candidate.name,
			ContainerName: &candidate.container.Name,
			GroupID:       &candidate.groupID,
			Message:       message,
			StartedAt:     now,
		})
	}

	if candidate.check != nil {
		return s.queries.OpenCheckAlertEvent(ctx, store.OpenCheckAlertEventParams{
			ID:        uuid.Must(uuid.NewV7()),
			RuleID:    &rule.ID,
			RuleName:  rule.Name,
			Kind:      rule.Kind,
			CheckID:   &candidate.id,
			CheckName: &candidate.name,
			GroupID:   &candidate.groupID,
			Message:   message,
			StartedAt: now,
		})
	}

	return s.queries.OpenAlertEvent(ctx, store.OpenAlertEventParams{
		ID:         uuid.Must(uuid.NewV7()),
		RuleID:     &rule.ID,
		RuleName:   rule.Name,
		Kind:       rule.Kind,
		ServerID:   &candidate.id,
		ServerName: &candidate.name,
		GroupID:    &candidate.groupID,
		Message:    message,
		StartedAt:  now,
	})
}

func (s *Service) recover(ctx context.Context, now time.Time, current *watch, rule Rule, candidate subject) {
	eventID := current.eventID

	row, err := s.queries.ResolveAlertEvent(ctx, store.ResolveAlertEventParams{
		ID:         eventID,
		ResolvedAt: &now,
		Resolution: new(ResolutionRecovered),
	})

	current.eventID = uuid.Nil

	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			s.logger.ErrorContext(ctx, "recording a recovery failed", slog.Any("error", err))
		}

		return
	}

	message := s.read(rule, candidate, now, false).message + " after " + spanWords(now.Sub(row.StartedAt))

	s.logger.InfoContext(ctx, "alert recovered",
		slog.String("rule_id", rule.ID.String()),
		slog.String("subject_id", candidate.id.String()),
	)

	s.queue(ctx, delivery{
		eventID:    eventID,
		channelIDs: rule.ChannelIDs,
		notes: []Notification{candidate.note(Notification{
			State:      StateResolved,
			RuleID:     rule.ID,
			RuleName:   rule.Name,
			Kind:       rule.Kind,
			Message:    message,
			StartedAt:  row.StartedAt,
			ResolvedAt: row.ResolvedAt,
			URL:        s.link(candidate.path()),
		})},
	})
}

// resolveQuietly ends an event without a notification, because its rule
// or server changed.
func (s *Service) resolveQuietly(ctx context.Context, eventID uuid.UUID) {
	now := s.now()

	_, err := s.queries.ResolveAlertEvent(ctx, store.ResolveAlertEventParams{
		ID:         eventID,
		ResolvedAt: &now,
		Resolution: new(ResolutionRuleChanged),
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.logger.ErrorContext(ctx, "ending an alert failed", slog.Any("error", err))
	}
}

func (s *Service) queue(ctx context.Context, item delivery) {
	if len(item.channelIDs) == 0 {
		s.markNotified(ctx, item)

		return
	}

	select {
	case s.outbox <- item:
	default:
		s.logger.WarnContext(ctx, "too many alert notifications waiting: one was dropped")
		s.noteFailure(ctx, item.eventID, "Not sent: too many notifications were waiting.")
		s.markNotified(ctx, item)
	}
}

// markNotified records that Kaze is done with what item says, so a restart
// does not send it again.
func (s *Service) markNotified(ctx context.Context, item delivery) {
	for _, note := range item.notes {
		var err error

		switch note.State {
		case StateFiring:
			err = s.queries.SetAlertFiringNotified(ctx, item.eventID)
		case StateResolved:
			err = s.queries.SetAlertRecoveryNotified(ctx, item.eventID)
		}

		if err != nil {
			s.logger.ErrorContext(ctx, "recording a sent alert notification failed", slog.Any("error", err))
		}
	}
}

// send delivers queued notifications until ctx is cancelled.
func (s *Service) send(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case item := <-s.outbox:
			s.deliverAll(ctx, item)
		}
	}
}

func (s *Service) deliverAll(ctx context.Context, item delivery) {
	rows, err := s.channelsOf(ctx, item)
	if err != nil {
		// Kaze is stopping: this is sent at the next start.
		if ctx.Err() != nil {
			return
		}

		// Given up, like a channel that did not answer. It is recorded as
		// done so that a restart, perhaps weeks later, does not send old
		// news. If the database is still away the record fails as well,
		// and the next start does send it: late is better than never.
		s.logger.ErrorContext(ctx, "listing alert channels failed", slog.Any("error", err))
		s.noteFailure(ctx, item.eventID, "Not sent: Kaze could not read the channels of the rule.")
		s.markNotified(ctx, item)

		return
	}

	for _, row := range rows {
		config, err := s.openConfig(row.ConfigEnc)

		for _, note := range item.notes {
			if err == nil {
				err = s.deliverWithRetries(ctx, row.Kind, config, note)
			}

			if err != nil {
				break
			}
		}

		if err != nil {
			// Kaze is stopping: what is left is sent at the next start.
			if ctx.Err() != nil {
				return
			}

			s.logger.WarnContext(ctx, "alert notification not delivered",
				slog.String("channel_id", row.ID.String()),
				slog.String("kind", row.Kind),
				slog.Any("error", err),
			)
			s.noteFailure(ctx, item.eventID, fmt.Sprintf("Not sent to %s: %v", row.Name, err))
		}
	}

	s.markNotified(ctx, item)
}

// channelsOf reads the channels item goes to. It tries again as a delivery
// does: a database that was away for a moment must not cost the
// notification.
func (s *Service) channelsOf(ctx context.Context, item delivery) ([]store.AlertChannel, error) {
	var rows []store.AlertChannel

	err := tryAgain(ctx, s.retryDelays, func(error) bool { return false }, func() error {
		var err error

		rows, err = s.queries.ListAlertChannelsByIDs(ctx, item.channelIDs)

		return err
	})

	return rows, err
}

func (s *Service) deliverWithRetries(ctx context.Context, kind string, config channelConfig, note Notification) error {
	// Email that is switched off stays off: trying again changes nothing.
	isEmailOff := func(err error) bool { return errors.Is(err, ErrEmailOff) }

	return tryAgain(ctx, s.retryDelays, isEmailOff, func() error {
		return s.deliver(ctx, kind, config, note)
	})
}

// tryAgain calls attempt until it returns nil, or an error isFinal says is
// not worth another try, or it has failed once more than there are delays.
// It waits delays[0] before the second try, delays[1] before the third,
// and so on. It returns the last error, or the context's when ctx ends
// during a wait.
func tryAgain(ctx context.Context, delays []time.Duration, isFinal func(error) bool, attempt func() error) error {
	err := attempt()

	for _, delay := range delays {
		if err == nil || isFinal(err) {
			return err
		}

		timer := time.NewTimer(delay)

		select {
		case <-ctx.Done():
			timer.Stop()

			return ctx.Err()
		case <-timer.C:
		}

		err = attempt()
	}

	return err
}

func (s *Service) noteFailure(ctx context.Context, eventID uuid.UUID, message string) {
	if err := s.queries.SetAlertEventDeliveryError(ctx, store.SetAlertEventDeliveryErrorParams{
		ID:            eventID,
		DeliveryError: &message,
	}); err != nil {
		s.logger.ErrorContext(ctx, "recording a delivery failure failed", slog.Any("error", err))
	}
}

func (s *Service) prune(ctx context.Context, now time.Time) {
	deleted, err := s.queries.DeleteOldAlertEvents(ctx, new(now.Add(-eventRetention)))
	if err != nil {
		s.logger.ErrorContext(ctx, "deleting old alert events failed", slog.Any("error", err))

		return
	}

	if deleted > 0 {
		s.logger.InfoContext(ctx, "deleted old alert events", slog.Int64("events", deleted))
	}
}

func percent(used, total uint64) float64 {
	return float64(used) / float64(total) * 100
}

// fullestDisk returns the mount that is fullest, by share used.
func fullestDisk(disks []tunnelDisk) (mount string, usedPct float64, found bool) {
	for _, disk := range disks {
		if disk.Total == 0 {
			continue
		}

		share := percent(disk.Used, disk.Total)
		if !found || share > usedPct {
			mount, usedPct, found = disk.Mount, share, true
		}
	}

	return mount, usedPct, found
}

// formatPct writes a percentage without needless decimals: 90%, 97.5%.
func formatPct(value float64) string {
	rounded := math.Round(value*10) / 10
	if rounded == math.Trunc(rounded) {
		return fmt.Sprintf("%.0f%%", rounded)
	}

	return fmt.Sprintf("%.1f%%", rounded)
}

// spanWords writes a duration the way people say it: "5 minutes".
func spanWords(span time.Duration) string {
	switch {
	case span < time.Minute:
		return plural(int(span/time.Second), "second")
	case span < time.Hour:
		return plural(int(span/time.Minute), "minute")
	case span < 48*time.Hour:
		return plural(int(span/time.Hour), "hour")
	default:
		return plural(int(span/(24*time.Hour)), "day")
	}
}

func plural(count int, unit string) string {
	if count == 1 {
		return "1 " + unit
	}

	return fmt.Sprintf("%d %ss", count, unit)
}
