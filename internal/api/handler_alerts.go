package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/alerts"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/uptime"
)

// The first parts of audit targets such as "alert_rule:<id>".
const (
	auditKindAlertRule    = "alert_rule"
	auditKindAlertChannel = "alert_channel"
)

// What a user who may not do something with alerts is told.
const (
	detailNoAlertRule        = "No such alert rule."
	detailChannelsNeedAll    = "A channel can be told about any server, so only someone who may manage alerts for every group can add, change or delete channels."
	detailRuleForAllNeedsAll = "Only someone who may manage alerts for every group can make a rule for every server."
	detailRuleNotYours       = "You may not manage alerts for that server or group."
	detailNoContainerView    = "You may not see the containers of that server."
	detailNoComposeView      = "You may not see the Compose projects of that server."
)

// alertScopes returns where the user may see alerts and where they may
// manage them.
func (s *Server) alertScopes(ctx context.Context) (view, manage access.Scope, err error) {
	user, _ := currentUser(ctx)
	subject := subjectOf(user)

	if view, err = s.access.ScopeOf(ctx, subject, access.AlertView); err != nil {
		return access.Scope{}, access.Scope{}, err
	}

	if manage, err = s.access.ScopeOf(ctx, subject, access.AlertManage); err != nil {
		return access.Scope{}, access.Scope{}, err
	}

	return view, manage, nil
}

// ruleReach is the group a rule's servers are in, or every group.
type ruleReach struct {
	groupID uuid.UUID
	isAll   bool
}

func (r ruleReach) within(scope access.Scope) bool {
	if r.isAll {
		return scope.All
	}

	return scope.Contains(r.groupID)
}

// visibleIn reports whether people who hold a permission in scope see a
// rule that reaches this far. A rule for every server is no secret to
// anyone who works with alerts.
func (r ruleReach) visibleIn(scope access.Scope) bool {
	if r.isAll {
		return scope.Any()
	}

	return scope.Contains(r.groupID)
}

// reachOf works out how far a rule reaches. servers holds the group of
// every server; it may be nil, and the server is then looked up.
func (s *Server) reachOf(ctx context.Context, serverID, groupID *uuid.UUID, servers map[uuid.UUID]uuid.UUID) (ruleReach, error) {
	switch {
	case serverID != nil:
		if group, isKnown := servers[*serverID]; isKnown {
			return ruleReach{groupID: group}, nil
		}

		server, err := s.fleet.GetServer(ctx, *serverID)
		if err != nil {
			if errors.Is(err, fleet.ErrServerNotFound) {
				return ruleReach{}, newProblem(http.StatusBadRequest, "That server does not exist.")
			}

			return ruleReach{}, err
		}

		return ruleReach{groupID: server.GroupID}, nil
	case groupID != nil:
		return ruleReach{groupID: *groupID}, nil
	default:
		return ruleReach{isAll: true}, nil
	}
}

// alertReachOf works out how far a rule reaches: the group of its uptime
// check, or as reachOf says. checks holds the group of every check; it may
// be nil, and the check is then looked up.
func (s *Server) alertReachOf(ctx context.Context, serverID, checkID, groupID *uuid.UUID, servers, checks map[uuid.UUID]uuid.UUID) (ruleReach, error) {
	if checkID == nil {
		return s.reachOf(ctx, serverID, groupID, servers)
	}

	if group, isKnown := checks[*checkID]; isKnown {
		return ruleReach{groupID: group}, nil
	}

	check, err := s.uptime.GetCheck(ctx, *checkID)
	if err != nil {
		if errors.Is(err, uptime.ErrNotFound) {
			return ruleReach{}, newProblem(http.StatusBadRequest, "That uptime check does not exist.")
		}

		return ruleReach{}, err
	}

	return ruleReach{groupID: check.GroupID}, nil
}

// ListAlertChannels returns every channel, without its secret settings.
func (s *Server) ListAlertChannels(
	ctx context.Context,
	_ openapi.ListAlertChannelsRequestObject,
) (openapi.ListAlertChannelsResponseObject, error) {
	_, manage, err := s.alertScopes(ctx)
	if err != nil {
		return nil, err
	}

	channels, err := s.alerts.ListChannels(ctx)
	if err != nil {
		return nil, err
	}

	response := openapi.ListAlertChannels200JSONResponse{
		Channels:     make([]openapi.AlertChannel, 0, len(channels)),
		EmailEnabled: s.alerts.IsEmailEnabled(),
		CanManage:    manage.All,
	}

	for _, channel := range channels {
		response.Channels = append(response.Channels, toAPIAlertChannel(channel))
	}

	return response, nil
}

// CreateAlertChannel adds a channel.
func (s *Server) CreateAlertChannel(
	ctx context.Context,
	request openapi.CreateAlertChannelRequestObject,
) (openapi.CreateAlertChannelResponseObject, error) {
	if err := s.requireAllAlerts(ctx); err != nil {
		return nil, err
	}

	// The address, token and recipients are not written to the audit log:
	// a webhook address is as good as a password.
	auditDetail(ctx, "name", request.Body.Name)
	auditDetail(ctx, "kind", string(request.Body.Kind))

	body := request.Body

	channel, err := s.alerts.CreateChannel(ctx, alerts.ChannelParams{
		Name:      body.Name,
		Kind:      string(body.Kind),
		URL:       valueOr(body.Url, ""),
		BotToken:  valueOr(body.BotToken, ""),
		ChatID:    valueOr(body.ChatId, ""),
		Addresses: valueOr(body.Addresses, nil),
	}, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, auditKindAlertChannel, channel.ID)

	return openapi.CreateAlertChannel201JSONResponse(toAPIAlertChannel(channel)), nil
}

// UpdateAlertChannel changes a channel.
func (s *Server) UpdateAlertChannel(
	ctx context.Context,
	request openapi.UpdateAlertChannelRequestObject,
) (openapi.UpdateAlertChannelResponseObject, error) {
	auditTarget(ctx, auditKindAlertChannel, request.ChannelId)

	if err := s.requireAllAlerts(ctx); err != nil {
		return nil, err
	}

	body := request.Body
	if body.Name != nil {
		auditDetail(ctx, "name", *body.Name)
	}

	auditDetail(ctx, "address_changed", body.Url != nil || body.BotToken != nil || body.ChatId != nil || body.Addresses != nil)

	channel, err := s.alerts.UpdateChannel(ctx, request.ChannelId, alerts.ChannelUpdate{
		Name:      body.Name,
		URL:       body.Url,
		BotToken:  body.BotToken,
		ChatID:    body.ChatId,
		Addresses: valueOr(body.Addresses, nil),
	})
	if err != nil {
		return nil, err
	}

	return openapi.UpdateAlertChannel200JSONResponse(toAPIAlertChannel(channel)), nil
}

// DeleteAlertChannel removes a channel.
func (s *Server) DeleteAlertChannel(
	ctx context.Context,
	request openapi.DeleteAlertChannelRequestObject,
) (openapi.DeleteAlertChannelResponseObject, error) {
	auditTarget(ctx, auditKindAlertChannel, request.ChannelId)

	if err := s.requireAllAlerts(ctx); err != nil {
		return nil, err
	}

	if err := s.alerts.DeleteChannel(ctx, request.ChannelId); err != nil {
		return nil, err
	}

	return openapi.DeleteAlertChannel204Response{}, nil
}

// TestAlertChannel sends a test notification and says whether it arrived.
func (s *Server) TestAlertChannel(
	ctx context.Context,
	request openapi.TestAlertChannelRequestObject,
) (openapi.TestAlertChannelResponseObject, error) {
	auditTarget(ctx, auditKindAlertChannel, request.ChannelId)

	if err := s.requireAllAlerts(ctx); err != nil {
		return nil, err
	}

	if err := s.alerts.TestChannel(ctx, request.ChannelId); err != nil {
		if errors.Is(err, alerts.ErrNotFound) || errors.Is(err, alerts.ErrEmailOff) {
			return nil, err
		}

		// What went wrong is the receiver's answer or a network error.
		// Neither holds the channel's secret address.
		return nil, newProblem(http.StatusBadGateway, "The test did not arrive: "+err.Error()+".")
	}

	return openapi.TestAlertChannel204Response{}, nil
}

// requireAllAlerts refuses users who may not manage alerts for every
// group.
func (s *Server) requireAllAlerts(ctx context.Context) error {
	_, manage, err := s.alertScopes(ctx)
	if err != nil {
		return err
	}

	if !manage.All {
		return newProblem(http.StatusForbidden, detailChannelsNeedAll)
	}

	return nil
}

// ListAlertRules returns the rules the user may see.
func (s *Server) ListAlertRules(
	ctx context.Context,
	_ openapi.ListAlertRulesRequestObject,
) (openapi.ListAlertRulesResponseObject, error) {
	view, manage, err := s.alertScopes(ctx)
	if err != nil {
		return nil, err
	}

	rules, err := s.alerts.ListRules(ctx)
	if err != nil {
		return nil, err
	}

	servers, err := s.fleet.ListServers(ctx, access.Scope{All: true})
	if err != nil {
		return nil, err
	}

	groupOf := make(map[uuid.UUID]uuid.UUID, len(servers))
	for _, server := range servers {
		groupOf[server.ID] = server.GroupID
	}

	checks, err := s.uptime.ListChecks(ctx)
	if err != nil {
		return nil, err
	}

	groupOfCheck := make(map[uuid.UUID]uuid.UUID, len(checks))
	for _, check := range checks {
		groupOfCheck[check.ID] = check.GroupID
	}

	response := make(openapi.ListAlertRules200JSONResponse, 0, len(rules))

	for _, rule := range rules {
		reach, err := s.alertReachOf(ctx, rule.ServerID, rule.CheckID, rule.GroupID, groupOf, groupOfCheck)
		if err != nil {
			return nil, err
		}

		if reach.visibleIn(view) || reach.within(manage) {
			response = append(response, toAPIAlertRule(rule, reach.within(manage)))
		}
	}

	return response, nil
}

// CreateAlertRule adds a rule.
func (s *Server) CreateAlertRule(
	ctx context.Context,
	request openapi.CreateAlertRuleRequestObject,
) (openapi.CreateAlertRuleResponseObject, error) {
	params := ruleParamsFrom(*request.Body)
	auditRule(ctx, params)

	if err := s.requireRuleReach(ctx, params); err != nil {
		return nil, err
	}

	rule, err := s.alerts.CreateRule(ctx, params, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, auditKindAlertRule, rule.ID)

	return openapi.CreateAlertRule201JSONResponse(toAPIAlertRule(rule, true)), nil
}

// UpdateAlertRule replaces a rule's settings.
func (s *Server) UpdateAlertRule(
	ctx context.Context,
	request openapi.UpdateAlertRuleRequestObject,
) (openapi.UpdateAlertRuleResponseObject, error) {
	auditTarget(ctx, auditKindAlertRule, request.RuleId)

	if err := s.requireRule(ctx, request.RuleId); err != nil {
		return nil, err
	}

	params := ruleParamsFrom(*request.Body)
	auditRule(ctx, params)

	// Moving a rule needs the right to manage alerts where it goes too.
	if err := s.requireRuleReach(ctx, params); err != nil {
		return nil, err
	}

	rule, err := s.alerts.UpdateRule(ctx, request.RuleId, params)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateAlertRule200JSONResponse(toAPIAlertRule(rule, true)), nil
}

// DeleteAlertRule removes a rule.
func (s *Server) DeleteAlertRule(
	ctx context.Context,
	request openapi.DeleteAlertRuleRequestObject,
) (openapi.DeleteAlertRuleResponseObject, error) {
	auditTarget(ctx, auditKindAlertRule, request.RuleId)

	if err := s.requireRule(ctx, request.RuleId); err != nil {
		return nil, err
	}

	if err := s.alerts.DeleteRule(ctx, request.RuleId); err != nil {
		return nil, err
	}

	return openapi.DeleteAlertRule204Response{}, nil
}

// requireRule checks that the user may manage an existing rule. A rule
// the user cannot even see does not exist for them.
func (s *Server) requireRule(ctx context.Context, ruleID uuid.UUID) error {
	view, manage, err := s.alertScopes(ctx)
	if err != nil {
		return err
	}

	rule, err := s.alerts.GetRule(ctx, ruleID)
	if err != nil {
		return err
	}

	reach, err := s.alertReachOf(ctx, rule.ServerID, rule.CheckID, rule.GroupID, nil, nil)
	if err != nil {
		return err
	}

	if !reach.visibleIn(view) && !reach.within(manage) {
		return newProblem(http.StatusNotFound, detailNoAlertRule)
	}

	if !reach.within(manage) {
		if reach.isAll {
			return newProblem(http.StatusForbidden, detailRuleForAllNeedsAll)
		}

		return newProblem(http.StatusForbidden, detailRuleNotYours)
	}

	return nil
}

// requireRuleReach checks that the user may manage alerts for the servers
// a rule covers.
func (s *Server) requireRuleReach(ctx context.Context, params alerts.RuleParams) error {
	_, manage, err := s.alertScopes(ctx)
	if err != nil {
		return err
	}

	reach, err := s.alertReachOf(ctx, params.ServerID, params.CheckID, params.GroupID, nil, nil)
	if err != nil {
		return err
	}

	if !reach.within(manage) {
		if reach.isAll {
			return newProblem(http.StatusForbidden, detailRuleForAllNeedsAll)
		}

		return newProblem(http.StatusForbidden, detailRuleNotYours)
	}

	// A rule about one container or project names it, so it needs the
	// right to see it too.
	switch {
	case params.ContainerName != nil:
		return s.requireReachPermission(ctx, reach, access.ContainerView, detailNoContainerView)
	case params.Project != nil:
		return s.requireReachPermission(ctx, reach, access.ComposeView, detailNoComposeView)
	default:
		return nil
	}
}

// requireReachPermission checks that the user holds a permission
// everywhere a rule reaches.
func (s *Server) requireReachPermission(ctx context.Context, reach ruleReach, permission access.Permission, detail string) error {
	user, _ := currentUser(ctx)

	scope, err := s.access.ScopeOf(ctx, subjectOf(user), permission)
	if err != nil {
		return err
	}

	if !reach.within(scope) {
		return newProblem(http.StatusForbidden, detail)
	}

	return nil
}

// ListAlertEvents returns the alerts of the servers the user may see.
func (s *Server) ListAlertEvents(
	ctx context.Context,
	request openapi.ListAlertEventsRequestObject,
) (openapi.ListAlertEventsResponseObject, error) {
	view, _, err := s.alertScopes(ctx)
	if err != nil {
		return nil, err
	}

	events, err := s.alerts.ListEvents(ctx, alerts.EventFilter{
		AllGroups: view.All,
		GroupIDs:  view.Groups,
		OnlyOpen:  valueOr(request.Params.Open, false),
		BeforeID:  request.Params.BeforeId,
		Limit:     valueOr(request.Params.Limit, 0),
	})
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListAlertEvents200JSONResponse, 0, len(events))
	for _, event := range events {
		response = append(response, toAPIAlertEvent(event))
	}

	return response, nil
}

func ruleParamsFrom(body openapi.AlertRuleRequest) alerts.RuleParams {
	return alerts.RuleParams{
		Name:           body.Name,
		Kind:           string(body.Kind),
		ThresholdPct:   body.ThresholdPct,
		ThresholdDays:  body.ThresholdDays,
		ThresholdCount: body.ThresholdCount,
		ContainerName:  body.ContainerName,
		Project:        body.Project,
		Duration:       time.Duration(body.DurationSeconds) * time.Second,
		ServerID:       body.ServerId,
		CheckID:        body.CheckId,
		GroupID:        body.GroupId,
		IsEnabled:      body.IsEnabled,
		ChannelIDs:     body.ChannelIds,
	}
}

func auditRule(ctx context.Context, params alerts.RuleParams) {
	auditDetail(ctx, "name", params.Name)
	auditDetail(ctx, "kind", params.Kind)
	auditDetail(ctx, "duration_seconds", int(params.Duration/time.Second))
	auditDetail(ctx, "is_enabled", params.IsEnabled)

	if params.ThresholdPct != nil {
		auditDetail(ctx, "threshold_pct", *params.ThresholdPct)
	}

	if params.ThresholdDays != nil {
		auditDetail(ctx, "threshold_days", *params.ThresholdDays)
	}

	if params.ThresholdCount != nil {
		auditDetail(ctx, "threshold_count", *params.ThresholdCount)
	}

	if params.ServerID != nil {
		auditDetail(ctx, "server_id", params.ServerID.String())
	}

	if params.ContainerName != nil {
		auditDetail(ctx, "container_name", *params.ContainerName)
	}

	if params.Project != nil {
		auditDetail(ctx, "project", *params.Project)
	}

	if params.CheckID != nil {
		auditDetail(ctx, "check_id", params.CheckID.String())
	}

	if params.GroupID != nil {
		auditDetail(ctx, "group_id", params.GroupID.String())
	}
}

func toAPIAlertChannel(channel alerts.Channel) openapi.AlertChannel {
	return openapi.AlertChannel{
		Id:        channel.ID,
		Name:      channel.Name,
		Kind:      openapi.AlertChannelKind(channel.Kind),
		Target:    channel.Target,
		CreatedAt: channel.CreatedAt,
		UpdatedAt: channel.UpdatedAt,
	}
}

func toAPIAlertRule(rule alerts.Rule, canManage bool) openapi.AlertRule {
	return openapi.AlertRule{
		Id:              rule.ID,
		Name:            rule.Name,
		Kind:            openapi.AlertRuleKind(rule.Kind),
		ThresholdPct:    rule.ThresholdPct,
		ThresholdDays:   rule.ThresholdDays,
		ThresholdCount:  rule.ThresholdCount,
		ContainerName:   rule.ContainerName,
		Project:         rule.Project,
		DurationSeconds: int(rule.Duration / time.Second),
		ServerId:        rule.ServerID,
		CheckId:         rule.CheckID,
		GroupId:         rule.GroupID,
		IsEnabled:       rule.IsEnabled,
		ChannelIds:      rule.ChannelIDs,
		CanManage:       canManage,
		CreatedAt:       rule.CreatedAt,
		UpdatedAt:       rule.UpdatedAt,
	}
}

func toAPIAlertEvent(event alerts.Event) openapi.AlertEvent {
	converted := openapi.AlertEvent{
		Id:            event.ID,
		RuleId:        event.RuleID,
		RuleName:      event.RuleName,
		Kind:          openapi.AlertRuleKind(event.Kind),
		ServerId:      event.ServerID,
		ServerName:    event.ServerName,
		CheckId:       event.CheckID,
		CheckName:     event.CheckName,
		ContainerName: event.ContainerName,
		Message:       event.Message,
		StartedAt:     event.StartedAt,
		ResolvedAt:    event.ResolvedAt,
		DeliveryError: event.DeliveryError,
	}

	if event.Resolution != nil {
		resolution := openapi.AlertEventResolution(*event.Resolution)
		converted.Resolution = &resolution
	}

	return converted
}
