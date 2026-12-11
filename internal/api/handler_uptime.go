package api

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/uptime"
)

// auditKindUptimeCheck is the first part of audit targets such as
// "uptime_check:<id>".
const auditKindUptimeCheck = "uptime_check"

// What a user who may not do something with a check is told.
const (
	detailNoCheck      = "No such uptime check."
	detailCheckNotYour = "You may not manage uptime checks in that group."
)

// checkScopes returns where the user may see checks and where they may
// manage them.
func (s *Server) checkScopes(ctx context.Context) (view, manage access.Scope, err error) {
	user, _ := currentUser(ctx)
	subject := subjectOf(user)

	if view, err = s.access.ScopeOf(ctx, subject, access.CheckView); err != nil {
		return access.Scope{}, access.Scope{}, err
	}

	if manage, err = s.access.ScopeOf(ctx, subject, access.CheckManage); err != nil {
		return access.Scope{}, access.Scope{}, err
	}

	return view, manage, nil
}

// ListUptimeChecks returns the checks the user may see.
func (s *Server) ListUptimeChecks(
	ctx context.Context,
	_ openapi.ListUptimeChecksRequestObject,
) (openapi.ListUptimeChecksResponseObject, error) {
	view, manage, err := s.checkScopes(ctx)
	if err != nil {
		return nil, err
	}

	checks, err := s.uptime.ListChecks(ctx)
	if err != nil {
		return nil, err
	}

	summaries, err := s.uptime.Summaries(ctx, nil)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListUptimeChecks200JSONResponse, 0, len(checks))
	now := time.Now()

	for _, check := range checks {
		if view.Contains(check.GroupID) || manage.Contains(check.GroupID) {
			response = append(response, toAPIUptimeCheck(check, summaries[check.ID], manage.Contains(check.GroupID), now))
		}
	}

	return response, nil
}

// CreateUptimeCheck adds a check.
func (s *Server) CreateUptimeCheck(
	ctx context.Context,
	request openapi.CreateUptimeCheckRequestObject,
) (openapi.CreateUptimeCheckResponseObject, error) {
	params := checkParamsFrom(*request.Body)
	auditUptimeCheck(ctx, params)

	_, manage, err := s.checkScopes(ctx)
	if err != nil {
		return nil, err
	}

	if !manage.Contains(params.GroupID) {
		return nil, newProblem(http.StatusForbidden, detailCheckNotYour)
	}

	check, err := s.uptime.CreateCheck(ctx, params, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, auditKindUptimeCheck, check.ID)

	return openapi.CreateUptimeCheck201JSONResponse(toAPIUptimeCheck(check, uptime.Summary{}, true, time.Now())), nil
}

// GetUptimeCheck returns a check with its latest outages and failures.
func (s *Server) GetUptimeCheck(
	ctx context.Context,
	request openapi.GetUptimeCheckRequestObject,
) (openapi.GetUptimeCheckResponseObject, error) {
	check, canManage, err := s.requireCheck(ctx, request.CheckId)
	if err != nil {
		return nil, err
	}

	summaries, err := s.uptime.Summaries(ctx, &check.ID)
	if err != nil {
		return nil, err
	}

	outages, err := s.uptime.Outages(ctx, check.ID)
	if err != nil {
		return nil, err
	}

	failures, err := s.uptime.Failures(ctx, check.ID)
	if err != nil {
		return nil, err
	}

	response := openapi.GetUptimeCheck200JSONResponse{
		Check:    toAPIUptimeCheck(check, summaries[check.ID], canManage, time.Now()),
		Outages:  make([]openapi.UptimeOutage, 0, len(outages)),
		Failures: make([]openapi.UptimeResult, 0, len(failures)),
	}

	for _, outage := range outages {
		response.Outages = append(response.Outages, openapi.UptimeOutage{
			StartedAt: outage.StartedAt,
			EndedAt:   outage.EndedAt,
			Error:     outage.Error,
		})
	}

	for _, failure := range failures {
		response.Failures = append(response.Failures, toAPIUptimeResult(failure))
	}

	return response, nil
}

// GetUptimeHistory returns a check's calls of a day, or hours of a month.
func (s *Server) GetUptimeHistory(
	ctx context.Context,
	request openapi.GetUptimeHistoryRequestObject,
) (openapi.GetUptimeHistoryResponseObject, error) {
	if _, _, err := s.requireCheck(ctx, request.CheckId); err != nil {
		return nil, err
	}

	period := uptime.PeriodDay
	if request.Params.Period != nil {
		period = string(*request.Params.Period)
	}

	points, err := s.uptime.History(ctx, request.CheckId, period)
	if err != nil {
		return nil, err
	}

	response := make(openapi.GetUptimeHistory200JSONResponse, 0, len(points))
	for _, point := range points {
		response = append(response, openapi.UptimePoint{
			At:            point.At,
			UptimePct:     point.UptimePct,
			ResponseMs:    toMillis(point.ResponseTime),
			ResponseMsMax: toMillis(point.SlowestResponse),
		})
	}

	return response, nil
}

// UpdateUptimeCheck replaces a check's settings.
func (s *Server) UpdateUptimeCheck(
	ctx context.Context,
	request openapi.UpdateUptimeCheckRequestObject,
) (openapi.UpdateUptimeCheckResponseObject, error) {
	auditTarget(ctx, auditKindUptimeCheck, request.CheckId)

	if err := s.requireCheckManage(ctx, request.CheckId); err != nil {
		return nil, err
	}

	body := *request.Body

	params := checkParamsFrom(openapi.UptimeCheckRequest{
		GroupId:         body.GroupId,
		Name:            body.Name,
		Kind:            body.Kind,
		Url:             body.Url,
		MustContain:     body.MustContain,
		Host:            body.Host,
		Port:            body.Port,
		StatusMin:       body.StatusMin,
		StatusMax:       body.StatusMax,
		TimeoutSeconds:  body.TimeoutSeconds,
		IntervalSeconds: body.IntervalSeconds,
		FailuresToDown:  body.FailuresToDown,
		IsEnabled:       body.IsEnabled,
	})
	if body.Method != nil {
		params.Method = string(*body.Method)
	}

	auditUptimeCheck(ctx, params)

	// Moving a check needs the right to manage checks where it goes too.
	_, manage, err := s.checkScopes(ctx)
	if err != nil {
		return nil, err
	}

	if !manage.Contains(params.GroupID) {
		return nil, newProblem(http.StatusForbidden, detailCheckNotYour)
	}

	check, err := s.uptime.UpdateCheck(ctx, request.CheckId, params, body.UpdatedAt)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateUptimeCheck200JSONResponse(toAPIUptimeCheck(check, uptime.Summary{}, true, time.Now())), nil
}

// DeleteUptimeCheck removes a check.
func (s *Server) DeleteUptimeCheck(
	ctx context.Context,
	request openapi.DeleteUptimeCheckRequestObject,
) (openapi.DeleteUptimeCheckResponseObject, error) {
	auditTarget(ctx, auditKindUptimeCheck, request.CheckId)

	if err := s.requireCheckManage(ctx, request.CheckId); err != nil {
		return nil, err
	}

	if err := s.uptime.DeleteCheck(ctx, request.CheckId); err != nil {
		return nil, err
	}

	return openapi.DeleteUptimeCheck204Response{}, nil
}

// requireCheck returns a check the user may see, and whether they may
// manage it. A check the user cannot see does not exist for them.
func (s *Server) requireCheck(ctx context.Context, checkID uuid.UUID) (uptime.Check, bool, error) {
	view, manage, err := s.checkScopes(ctx)
	if err != nil {
		return uptime.Check{}, false, err
	}

	check, err := s.uptime.GetCheck(ctx, checkID)
	if err != nil {
		return uptime.Check{}, false, err
	}

	if !view.Contains(check.GroupID) && !manage.Contains(check.GroupID) {
		return uptime.Check{}, false, newProblem(http.StatusNotFound, detailNoCheck)
	}

	return check, manage.Contains(check.GroupID), nil
}

// requireCheckManage checks that the user may manage an existing check.
func (s *Server) requireCheckManage(ctx context.Context, checkID uuid.UUID) error {
	_, canManage, err := s.requireCheck(ctx, checkID)
	if err != nil {
		return err
	}

	if !canManage {
		return newProblem(http.StatusForbidden, detailCheckNotYour)
	}

	return nil
}

func checkParamsFrom(body openapi.UptimeCheckRequest) uptime.Params {
	params := uptime.Params{
		GroupID:        body.GroupId,
		Name:           body.Name,
		Kind:           string(body.Kind),
		URL:            valueOr(body.Url, ""),
		MustContain:    valueOr(body.MustContain, ""),
		Host:           valueOr(body.Host, ""),
		Port:           valueOr(body.Port, 0),
		StatusMin:      valueOr(body.StatusMin, 0),
		StatusMax:      valueOr(body.StatusMax, 0),
		Timeout:        time.Duration(valueOr(body.TimeoutSeconds, 0)) * time.Second,
		Interval:       time.Duration(valueOr(body.IntervalSeconds, 0)) * time.Second,
		FailuresToDown: valueOr(body.FailuresToDown, 0),
		IsEnabled:      body.IsEnabled,
	}

	if body.Method != nil {
		params.Method = string(*body.Method)
	}

	return params
}

// auditUptimeCheck records what a check is set to. Of an address only the
// host is kept: its path or query may hold a token.
func auditUptimeCheck(ctx context.Context, params uptime.Params) {
	auditDetail(ctx, "name", params.Name)
	auditDetail(ctx, "kind", params.Kind)
	auditDetail(ctx, "group_id", params.GroupID.String())
	auditDetail(ctx, "is_enabled", params.IsEnabled)

	if params.Host != "" {
		auditDetail(ctx, "host", params.Host)
	}

	if parsed, err := url.Parse(params.URL); params.URL != "" && err == nil {
		auditDetail(ctx, "host", parsed.Hostname())
	}
}

func toAPIUptimeCheck(check uptime.Check, summary uptime.Summary, canManage bool, now time.Time) openapi.UptimeCheck {
	converted := openapi.UptimeCheck{
		Id:              check.ID,
		GroupId:         check.GroupID,
		Name:            check.Name,
		Kind:            openapi.UptimeCheckKind(check.Kind),
		Target:          check.Target(),
		TimeoutSeconds:  int(check.Timeout / time.Second),
		IntervalSeconds: int(check.Interval / time.Second),
		FailuresToDown:  check.FailuresToDown,
		IsEnabled:       check.IsEnabled,
		StateSince:      check.StateSince,
		LastError:       check.LastError,
		CertExpiresAt:   check.CertExpiresAt,
		Uptime24h:       summary.Uptime24h,
		Uptime30d:       summary.Uptime30d,
		ResponseMs24h:   toMillis(summary.ResponseTime24h),
		Calls24h:        summary.Calls24h,
		Calls30d:        summary.Calls30d,
		FailuresInRow:   summary.FailuresInRow,
		IsStale:         check.IsStale(summary.Last, now),
		CanManage:       canManage,
		CreatedAt:       check.CreatedAt,
		UpdatedAt:       check.UpdatedAt,
	}

	if check.Kind == uptime.KindHTTP {
		converted.Url = &check.URL
		converted.Method = new(openapi.UptimeCheckMethod(check.Method))
		converted.StatusMin = &check.StatusMin
		converted.StatusMax = &check.StatusMax

		if check.MustContain != "" {
			converted.MustContain = &check.MustContain
		}
	} else {
		converted.Host = &check.Host
		converted.Port = &check.Port
	}

	if check.State != "" {
		converted.State = new(openapi.UptimeCheckState(check.State))
	}

	if summary.Last != nil {
		converted.LastResult = new(toAPIUptimeResult(*summary.Last))
	}

	if problem := uptime.CertProblem(summary.Last); problem != "" {
		converted.CertProblem = &problem
	}

	return converted
}

func toAPIUptimeResult(result uptime.Result) openapi.UptimeResult {
	return openapi.UptimeResult{
		At:         result.At,
		IsUp:       result.IsUp,
		ResponseMs: toMillis(result.ResponseTime),
		StatusCode: result.StatusCode,
		Error:      result.Error,
	}
}

func toMillis(span *time.Duration) *int {
	if span == nil {
		return nil
	}

	return new(int(*span / time.Millisecond))
}
