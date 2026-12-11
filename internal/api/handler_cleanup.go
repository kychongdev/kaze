package api

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/cleanup"
	"github.com/kychongdev/kaze/internal/docker"
)

// auditKindCleanupPlan is the first part of audit targets such as
// "cleanup_plan:<id>".
const auditKindCleanupPlan = "cleanup_plan"

// What a user who may not do something with a cleanup plan is told.
const (
	detailNoCleanupPlan      = "No such cleanup plan."
	detailPlanForAllNeedsAll = "Only someone who may prune on every group can make or change a plan for every server."
	detailPlanNotYours       = "You may not prune on that server or group."
)

// pruneScope returns where the user may prune.
func (s *Server) pruneScope(ctx context.Context) (access.Scope, error) {
	user, _ := currentUser(ctx)

	return s.access.ScopeOf(ctx, subjectOf(user), access.SystemPrune)
}

// ListCleanupPlans returns the plans the user may see.
func (s *Server) ListCleanupPlans(
	ctx context.Context,
	_ openapi.ListCleanupPlansRequestObject,
) (openapi.ListCleanupPlansResponseObject, error) {
	scope, err := s.pruneScope(ctx)
	if err != nil {
		return nil, err
	}

	plans, err := s.cleanup.ListPlans(ctx)
	if err != nil {
		return nil, err
	}

	groupOf, err := s.groupsOfServers(ctx)
	if err != nil {
		return nil, err
	}

	response := openapi.ListCleanupPlans200JSONResponse{
		TimeZone: s.cleanup.TimeZone(),
		Plans:    make([]openapi.CleanupPlan, 0, len(plans)),
	}

	for _, plan := range plans {
		reach, err := s.reachOf(ctx, plan.ServerID, plan.GroupID, groupOf)
		if err != nil {
			return nil, err
		}

		if reach.visibleIn(scope) {
			response.Plans = append(response.Plans, toAPICleanupPlan(plan, reach.within(scope)))
		}
	}

	return response, nil
}

// CreateCleanupPlan adds a plan.
func (s *Server) CreateCleanupPlan(
	ctx context.Context,
	request openapi.CreateCleanupPlanRequestObject,
) (openapi.CreateCleanupPlanResponseObject, error) {
	params := cleanupParamsFrom(*request.Body)
	auditCleanupPlan(ctx, params)

	if err := s.requirePlanReach(ctx, params); err != nil {
		return nil, err
	}

	plan, err := s.cleanup.CreatePlan(ctx, params, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, auditKindCleanupPlan, plan.ID)

	return openapi.CreateCleanupPlan201JSONResponse(toAPICleanupPlan(plan, true)), nil
}

// UpdateCleanupPlan replaces a plan's settings.
func (s *Server) UpdateCleanupPlan(
	ctx context.Context,
	request openapi.UpdateCleanupPlanRequestObject,
) (openapi.UpdateCleanupPlanResponseObject, error) {
	auditTarget(ctx, auditKindCleanupPlan, request.PlanId)

	if _, err := s.requirePlan(ctx, request.PlanId); err != nil {
		return nil, err
	}

	body := *request.Body
	params := cleanupParamsFrom(openapi.CleanupPlanRequest{
		Name:           body.Name,
		ServerId:       body.ServerId,
		GroupId:        body.GroupId,
		Frequency:      body.Frequency,
		Weekday:        body.Weekday,
		MinuteOfDay:    body.MinuteOfDay,
		ContainerDays:  body.ContainerDays,
		ImageDays:      body.ImageDays,
		AllImages:      body.AllImages,
		BuildCacheDays: body.BuildCacheDays,
		Networks:       body.Networks,
		IsEnabled:      body.IsEnabled,
		ChannelIds:     body.ChannelIds,
	})
	auditCleanupPlan(ctx, params)

	// Moving a plan needs the right to prune where it goes too.
	if err := s.requirePlanReach(ctx, params); err != nil {
		return nil, err
	}

	plan, err := s.cleanup.UpdatePlan(ctx, request.PlanId, params, body.UpdatedAt)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateCleanupPlan200JSONResponse(toAPICleanupPlan(plan, true)), nil
}

// DeleteCleanupPlan removes a plan.
func (s *Server) DeleteCleanupPlan(
	ctx context.Context,
	request openapi.DeleteCleanupPlanRequestObject,
) (openapi.DeleteCleanupPlanResponseObject, error) {
	auditTarget(ctx, auditKindCleanupPlan, request.PlanId)

	if _, err := s.requirePlan(ctx, request.PlanId); err != nil {
		return nil, err
	}

	if err := s.cleanup.DeletePlan(ctx, request.PlanId); err != nil {
		return nil, err
	}

	return openapi.DeleteCleanupPlan204Response{}, nil
}

// PreviewCleanupPlan returns what a plan would remove now.
func (s *Server) PreviewCleanupPlan(
	ctx context.Context,
	request openapi.PreviewCleanupPlanRequestObject,
) (openapi.PreviewCleanupPlanResponseObject, error) {
	auditTarget(ctx, auditKindCleanupPlan, request.PlanId)

	plan, err := s.requirePlan(ctx, request.PlanId)
	if err != nil {
		return nil, err
	}

	previews, err := s.cleanup.Preview(ctx, plan.PlanParams)
	if err != nil {
		return nil, err
	}

	response := openapi.PreviewCleanupPlan200JSONResponse{
		PlanUpdatedAt: plan.UpdatedAt,
		LookedAt:      time.Now(),
		Servers:       make([]openapi.CleanupPreview, 0, len(previews)),
	}

	for _, preview := range previews {
		response.Servers = append(response.Servers, toAPICleanupPreview(preview))
	}

	return response, nil
}

// RunCleanupPlan runs a plan now on the servers of its preview.
func (s *Server) RunCleanupPlan(
	ctx context.Context,
	request openapi.RunCleanupPlanRequestObject,
) (openapi.RunCleanupPlanResponseObject, error) {
	auditTarget(ctx, auditKindCleanupPlan, request.PlanId)

	if _, err := s.requirePlan(ctx, request.PlanId); err != nil {
		return nil, err
	}

	started, err := s.cleanup.RunNow(ctx, cleanup.RunRequest{
		PlanID:        request.PlanId,
		PlanUpdatedAt: request.Body.PlanUpdatedAt,
		ServerIDs:     request.Body.ServerIds,
		UserID:        currentUserID(ctx),
	})
	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "servers", len(started.Runs))
	auditDetail(ctx, "left_out", len(started.LeftOut))

	response := openapi.RunCleanupPlan202JSONResponse{
		Runs:             make([]openapi.CleanupRun, 0, len(started.Runs)),
		WaitingServerIds: started.Waiting,
		LeftOut:          make([]openapi.CleanupLeftOut, 0, len(started.LeftOut)),
	}

	if response.WaitingServerIds == nil {
		response.WaitingServerIds = []uuid.UUID{}
	}

	for _, run := range started.Runs {
		response.Runs = append(response.Runs, toAPICleanupRun(run))
	}

	for _, left := range started.LeftOut {
		item := openapi.CleanupLeftOut{ServerId: left.ServerID, Reason: left.Reason}
		if left.ServerName != "" {
			item.ServerName = &left.ServerName
		}

		response.LeftOut = append(response.LeftOut, item)
	}

	return response, nil
}

// CancelCleanupRun drops a run that waits for its server.
func (s *Server) CancelCleanupRun(
	ctx context.Context,
	request openapi.CancelCleanupRunRequestObject,
) (openapi.CancelCleanupRunResponseObject, error) {
	auditTarget(ctx, "cleanup_run", request.RunId)

	scope, err := s.pruneScope(ctx)
	if err != nil {
		return nil, err
	}

	run, err := s.cleanup.GetRun(ctx, request.RunId)
	if err != nil {
		return nil, err
	}

	// A run of a server or group that went is listed to those who may see
	// every group.
	isVisible := scope.All || run.GroupID != nil && scope.Contains(*run.GroupID)
	if !isVisible {
		return nil, cleanup.ErrNotFound
	}

	if run.PlanID != nil {
		if _, err := s.requirePlan(ctx, *run.PlanID); err != nil {
			return nil, err
		}
	}

	auditDetail(ctx, "plan", run.PlanName)
	auditDetail(ctx, "server", run.ServerName)

	if err := s.cleanup.CancelRun(ctx, request.RunId); err != nil {
		return nil, err
	}

	return openapi.CancelCleanupRun204Response{}, nil
}

// ListCleanupRuns returns the runs on the servers the user may prune on.
func (s *Server) ListCleanupRuns(
	ctx context.Context,
	request openapi.ListCleanupRunsRequestObject,
) (openapi.ListCleanupRunsResponseObject, error) {
	scope, err := s.pruneScope(ctx)
	if err != nil {
		return nil, err
	}

	runs, err := s.cleanup.ListRuns(ctx, cleanup.RunFilter{
		AllGroups: scope.All,
		GroupIDs:  scope.Groups,
		PlanID:    request.Params.PlanId,
		BeforeID:  request.Params.BeforeId,
		Limit:     valueOr(request.Params.Limit, 0),
	})
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListCleanupRuns200JSONResponse, 0, len(runs))
	for _, run := range runs {
		response = append(response, toAPICleanupRun(run))
	}

	return response, nil
}

// groupsOfServers maps every server to its group.
func (s *Server) groupsOfServers(ctx context.Context) (map[uuid.UUID]uuid.UUID, error) {
	servers, err := s.fleet.ListServers(ctx, access.Scope{All: true})
	if err != nil {
		return nil, err
	}

	groupOf := make(map[uuid.UUID]uuid.UUID, len(servers))
	for _, server := range servers {
		groupOf[server.ID] = server.GroupID
	}

	return groupOf, nil
}

// requirePlan checks that the user may manage an existing plan, and
// returns it. A plan the user cannot even see does not exist for them.
func (s *Server) requirePlan(ctx context.Context, planID uuid.UUID) (cleanup.Plan, error) {
	scope, err := s.pruneScope(ctx)
	if err != nil {
		return cleanup.Plan{}, err
	}

	plan, err := s.cleanup.GetPlan(ctx, planID)
	if err != nil {
		return cleanup.Plan{}, err
	}

	reach, err := s.reachOf(ctx, plan.ServerID, plan.GroupID, nil)
	if err != nil {
		return cleanup.Plan{}, err
	}

	if !reach.visibleIn(scope) {
		return cleanup.Plan{}, newProblem(http.StatusNotFound, detailNoCleanupPlan)
	}

	if !reach.within(scope) {
		if reach.isAll {
			return cleanup.Plan{}, newProblem(http.StatusForbidden, detailPlanForAllNeedsAll)
		}

		return cleanup.Plan{}, newProblem(http.StatusForbidden, detailPlanNotYours)
	}

	return plan, nil
}

// requirePlanReach checks that the user may prune on the servers a plan
// covers.
func (s *Server) requirePlanReach(ctx context.Context, params cleanup.PlanParams) error {
	scope, err := s.pruneScope(ctx)
	if err != nil {
		return err
	}

	reach, err := s.reachOf(ctx, params.ServerID, params.GroupID, nil)
	if err != nil {
		return err
	}

	if reach.within(scope) {
		return nil
	}

	if reach.isAll {
		return newProblem(http.StatusForbidden, detailPlanForAllNeedsAll)
	}

	return newProblem(http.StatusForbidden, detailPlanNotYours)
}

func cleanupParamsFrom(body openapi.CleanupPlanRequest) cleanup.PlanParams {
	return cleanup.PlanParams{
		Name:           body.Name,
		ServerID:       body.ServerId,
		GroupID:        body.GroupId,
		Frequency:      string(body.Frequency),
		Weekday:        body.Weekday,
		Minute:         body.MinuteOfDay,
		ContainerDays:  body.ContainerDays,
		ImageDays:      body.ImageDays,
		AllImages:      body.AllImages,
		BuildCacheDays: body.BuildCacheDays,
		Networks:       body.Networks,
		IsEnabled:      body.IsEnabled,
		ChannelIDs:     body.ChannelIds,
	}
}

func auditCleanupPlan(ctx context.Context, params cleanup.PlanParams) {
	auditDetail(ctx, "name", params.Name)
	auditDetail(ctx, "frequency", params.Frequency)
	auditDetail(ctx, "minute_of_day", params.Minute)
	auditDetail(ctx, "is_enabled", params.IsEnabled)

	for key, value := range map[string]*int{
		"weekday":          params.Weekday,
		"container_days":   params.ContainerDays,
		"image_days":       params.ImageDays,
		"build_cache_days": params.BuildCacheDays,
	} {
		if value != nil {
			auditDetail(ctx, key, *value)
		}
	}

	auditDetail(ctx, "all_images", params.AllImages)
	auditDetail(ctx, "networks", params.Networks)

	if params.ServerID != nil {
		auditDetail(ctx, "server_id", params.ServerID.String())
	}

	if params.GroupID != nil {
		auditDetail(ctx, "group_id", params.GroupID.String())
	}
}

func toAPICleanupPlan(plan cleanup.Plan, canManage bool) openapi.CleanupPlan {
	return openapi.CleanupPlan{
		Id:             plan.ID,
		Name:           plan.Name,
		ServerId:       plan.ServerID,
		GroupId:        plan.GroupID,
		Frequency:      openapi.CleanupFrequency(plan.Frequency),
		Weekday:        plan.Weekday,
		MinuteOfDay:    plan.Minute,
		ContainerDays:  plan.ContainerDays,
		ImageDays:      plan.ImageDays,
		AllImages:      plan.AllImages,
		BuildCacheDays: plan.BuildCacheDays,
		Networks:       plan.Networks,
		IsEnabled:      plan.IsEnabled,
		ChannelIds:     plan.ChannelIDs,
		NextRunAt:      plan.NextRunAt,
		CanManage:      canManage,
		CreatedAt:      plan.CreatedAt,
		UpdatedAt:      plan.UpdatedAt,
	}
}

func toAPICleanupPreview(preview cleanup.ServerPreview) openapi.CleanupPreview {
	items := func(list []docker.UnusedItem) []openapi.CleanupItem {
		result := make([]openapi.CleanupItem, 0, len(list))

		for _, item := range list {
			converted := openapi.CleanupItem{Name: item.Name}
			if item.Size > 0 {
				converted.Size = &item.Size
			}

			result = append(result, converted)
		}

		return result
	}

	response := openapi.CleanupPreview{
		ServerId:          preview.ServerID,
		ServerName:        preview.ServerName,
		Containers:        items(preview.Unused.Containers),
		Images:            items(preview.Unused.Images),
		Networks:          items(preview.Unused.Networks),
		BuildCacheRecords: preview.Unused.BuildCacheRecords,
		BuildCacheSize:    preview.Unused.BuildCacheSize,
		MaxSize:           preview.Unused.MaxSize(),
	}

	if preview.Error != "" {
		response.Error = &preview.Error
	}

	return response
}

func toAPICleanupRun(run cleanup.Run) openapi.CleanupRun {
	orEmpty := func(list []string) []string {
		if list == nil {
			return []string{}
		}

		return list
	}

	return openapi.CleanupRun{
		Id:          run.ID,
		PlanId:      run.PlanID,
		PlanName:    run.PlanName,
		ServerId:    run.ServerID,
		ServerName:  run.ServerName,
		Trigger:     openapi.CleanupRunTrigger(run.Trigger),
		RequestedAt: run.RequestedAt,
		StartedAt:   run.StartedAt,
		EndedAt:     run.EndedAt,
		Removed: openapi.CleanupRemoved{
			Containers: orEmpty(run.Removed.Containers),
			Images:     orEmpty(run.Removed.Images),
			Networks:   orEmpty(run.Removed.Networks),
			BuildCache: run.Removed.BuildCache,
		},
		SpaceReclaimed: run.SpaceReclaimed,
		Failures:       orEmpty(run.Failures),
		Error:          run.Error,
	}
}
