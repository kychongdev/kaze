package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/backup"
	"github.com/kychongdev/kaze/internal/fleet"
)

// The first part of audit targets such as "backup_plan:<id>".
const (
	auditKindBackupPlan        = "backup_plan"
	auditKindBackupDestination = "backup_destination"
)

// What a user who may not do something with backups is told.
const (
	detailNoBackupPlan        = "No such backup plan."
	detailNoBackupDestination = "No such backup destination."
	detailNoBackup            = "No such backup."
	detailNoRestore           = "No such restore."
	detailBackupsNotYours     = "You may not manage backups in that group."
	detailRestoreNotYours     = "You may not restore backups on that server."
	detailPlanWaits           = "The plan waits for its server already. It runs when the server is online."
)

// backupScopes is where the user may see, manage and restore backups.
type backupScopes struct {
	view, manage, restore access.Scope
}

func (b backupScopes) canSee(groupID uuid.UUID) bool {
	return b.view.Contains(groupID) || b.manage.Contains(groupID)
}

// seen is the scope of groups whose backups, runs and plans the user sees.
func (b backupScopes) seen() access.Scope {
	return union(b.view, b.manage)
}

func union(a, b access.Scope) access.Scope {
	if a.All || b.All {
		return access.Scope{All: true}
	}

	groups := append([]uuid.UUID{}, a.Groups...)

	for _, group := range b.Groups {
		if !a.Contains(group) {
			groups = append(groups, group)
		}
	}

	return access.Scope{Groups: groups}
}

func (s *Server) backupScopes(ctx context.Context) (backupScopes, error) {
	user, _ := currentUser(ctx)
	subject := subjectOf(user)

	var (
		scopes backupScopes
		err    error
	)

	if scopes.view, err = s.access.ScopeOf(ctx, subject, access.BackupView); err != nil {
		return scopes, err
	}

	if scopes.manage, err = s.access.ScopeOf(ctx, subject, access.BackupManage); err != nil {
		return scopes, err
	}

	if scopes.restore, err = s.access.ScopeOf(ctx, subject, access.BackupRestore); err != nil {
		return scopes, err
	}

	return scopes, nil
}

// auditPlace records the group, and the server when there is one, an
// entry is about.
func auditPlace(ctx context.Context, groupID uuid.UUID, serverID *uuid.UUID) {
	draft := draftFrom(ctx)
	draft.entry.GroupID = &groupID
	draft.entry.ServerID = serverID
}

// ListBackupDestinations returns the destinations the user may see.
func (s *Server) ListBackupDestinations(
	ctx context.Context,
	_ openapi.ListBackupDestinationsRequestObject,
) (openapi.ListBackupDestinationsResponseObject, error) {
	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	seen := scopes.seen()

	destinations, err := s.backups.ListDestinations(ctx, seen.All, seen.Groups)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListBackupDestinations200JSONResponse, 0, len(destinations))
	for _, destination := range destinations {
		response = append(response, toAPIBackupDestination(destination, scopes.manage.Contains(destination.GroupID)))
	}

	return response, nil
}

// CreateBackupDestination adds a destination and returns its key once.
func (s *Server) CreateBackupDestination(
	ctx context.Context,
	request openapi.CreateBackupDestinationRequestObject,
) (openapi.CreateBackupDestinationResponseObject, error) {
	params := destinationParamsFrom(*request.Body)
	auditBackupDestination(ctx, params)

	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	if !scopes.manage.Contains(params.GroupID) {
		return nil, newProblem(http.StatusForbidden, detailBackupsNotYours)
	}

	destination, key, err := s.backups.CreateDestination(ctx, params, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, auditKindBackupDestination, destination.ID)

	return openapi.CreateBackupDestination201JSONResponse{
		Destination: toAPIBackupDestination(destination, true),
		Key:         key,
	}, nil
}

// UpdateBackupDestination changes where a destination points.
func (s *Server) UpdateBackupDestination(
	ctx context.Context,
	request openapi.UpdateBackupDestinationRequestObject,
) (openapi.UpdateBackupDestinationResponseObject, error) {
	auditTarget(ctx, auditKindBackupDestination, request.DestinationId)

	if _, err := s.requireDestination(ctx, request.DestinationId); err != nil {
		return nil, err
	}

	params := destinationParamsFrom(*request.Body)
	auditBackupDestination(ctx, params)

	destination, err := s.backups.UpdateDestination(ctx, request.DestinationId, params)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateBackupDestination200JSONResponse(toAPIBackupDestination(destination, true)), nil
}

// DeleteBackupDestination removes a destination.
func (s *Server) DeleteBackupDestination(
	ctx context.Context,
	request openapi.DeleteBackupDestinationRequestObject,
) (openapi.DeleteBackupDestinationResponseObject, error) {
	auditTarget(ctx, auditKindBackupDestination, request.DestinationId)

	if _, err := s.requireDestination(ctx, request.DestinationId); err != nil {
		return nil, err
	}

	if err := s.backups.DeleteDestination(ctx, request.DestinationId); err != nil {
		return nil, err
	}

	return openapi.DeleteBackupDestination204Response{}, nil
}

// requireDestination checks that the user may manage a destination, and
// returns it. One the user cannot see does not exist for them.
func (s *Server) requireDestination(ctx context.Context, id uuid.UUID) (backup.Destination, error) {
	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return backup.Destination{}, err
	}

	destination, err := s.backups.GetDestination(ctx, id)
	if errors.Is(err, backup.ErrNotFound) {
		return backup.Destination{}, newProblem(http.StatusNotFound, detailNoBackupDestination)
	}

	if err != nil {
		return backup.Destination{}, err
	}

	auditPlace(ctx, destination.GroupID, nil)

	switch {
	case !scopes.canSee(destination.GroupID):
		return backup.Destination{}, newProblem(http.StatusNotFound, detailNoBackupDestination)
	case !scopes.manage.Contains(destination.GroupID):
		return backup.Destination{}, newProblem(http.StatusForbidden, detailBackupsNotYours)
	}

	return destination, nil
}

// ListBackupPlans returns the plans the user may see.
func (s *Server) ListBackupPlans(
	ctx context.Context,
	_ openapi.ListBackupPlansRequestObject,
) (openapi.ListBackupPlansResponseObject, error) {
	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	seen := scopes.seen()

	plans, err := s.backups.ListPlans(ctx, seen.All, seen.Groups)
	if err != nil {
		return nil, err
	}

	response := openapi.ListBackupPlans200JSONResponse{
		TimeZone: s.backups.TimeZone(),
		Plans:    make([]openapi.BackupPlan, 0, len(plans)),
	}

	for _, plan := range plans {
		response.Plans = append(response.Plans, toAPIBackupPlan(plan, scopes))
	}

	return response, nil
}

// CreateBackupPlan adds a plan.
func (s *Server) CreateBackupPlan(
	ctx context.Context,
	request openapi.CreateBackupPlanRequestObject,
) (openapi.CreateBackupPlanResponseObject, error) {
	params := backupParamsFrom(*request.Body)
	auditBackupPlan(ctx, params)

	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	if err := s.requireServerToManage(ctx, scopes, params.ServerID); err != nil {
		return nil, err
	}

	plan, err := s.backups.CreatePlan(ctx, params, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, auditKindBackupPlan, plan.ID)

	return openapi.CreateBackupPlan201JSONResponse(toAPIBackupPlan(plan, scopes)), nil
}

// UpdateBackupPlan replaces a plan's settings.
func (s *Server) UpdateBackupPlan(
	ctx context.Context,
	request openapi.UpdateBackupPlanRequestObject,
) (openapi.UpdateBackupPlanResponseObject, error) {
	auditTarget(ctx, auditKindBackupPlan, request.PlanId)

	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	if _, err := s.requireBackupPlan(ctx, scopes, request.PlanId); err != nil {
		return nil, err
	}

	params := backupParamsFrom(*request.Body)
	auditBackupPlan(ctx, params)

	// Moving a plan needs the right where it goes too.
	if err := s.requireServerToManage(ctx, scopes, params.ServerID); err != nil {
		return nil, err
	}

	plan, err := s.backups.UpdatePlan(ctx, request.PlanId, params)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateBackupPlan200JSONResponse(toAPIBackupPlan(plan, scopes)), nil
}

// DeleteBackupPlan removes a plan.
func (s *Server) DeleteBackupPlan(
	ctx context.Context,
	request openapi.DeleteBackupPlanRequestObject,
) (openapi.DeleteBackupPlanResponseObject, error) {
	auditTarget(ctx, auditKindBackupPlan, request.PlanId)

	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	if _, err := s.requireBackupPlan(ctx, scopes, request.PlanId); err != nil {
		return nil, err
	}

	if err := s.backups.DeletePlan(ctx, request.PlanId); err != nil {
		return nil, err
	}

	return openapi.DeleteBackupPlan204Response{}, nil
}

// RunBackupPlan queues a run of a plan now.
func (s *Server) RunBackupPlan(
	ctx context.Context,
	request openapi.RunBackupPlanRequestObject,
) (openapi.RunBackupPlanResponseObject, error) {
	auditTarget(ctx, auditKindBackupPlan, request.PlanId)

	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	if _, err := s.requireBackupPlan(ctx, scopes, request.PlanId); err != nil {
		return nil, err
	}

	run, isQueued, err := s.backups.RunNow(ctx, request.PlanId, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	if !isQueued {
		return nil, newProblem(http.StatusConflict, detailPlanWaits)
	}

	return openapi.RunBackupPlan202JSONResponse(toAPIBackupRun(run)), nil
}

// requireBackupPlan checks that the user may manage an existing plan, and
// returns it.
func (s *Server) requireBackupPlan(ctx context.Context, scopes backupScopes, id uuid.UUID) (backup.Plan, error) {
	plan, err := s.backups.GetPlan(ctx, id)
	if errors.Is(err, backup.ErrNotFound) {
		return backup.Plan{}, newProblem(http.StatusNotFound, detailNoBackupPlan)
	}

	if err != nil {
		return backup.Plan{}, err
	}

	auditPlace(ctx, plan.GroupID, &plan.ServerID)

	switch {
	case !scopes.canSee(plan.GroupID):
		return backup.Plan{}, newProblem(http.StatusNotFound, detailNoBackupPlan)
	case !scopes.manage.Contains(plan.GroupID):
		return backup.Plan{}, newProblem(http.StatusForbidden, detailBackupsNotYours)
	}

	return plan, nil
}

// requireServerToManage checks that the user may manage backups of a
// server.
func (s *Server) requireServerToManage(ctx context.Context, scopes backupScopes, serverID uuid.UUID) error {
	server, err := s.fleet.GetServer(ctx, serverID)
	if errors.Is(err, fleet.ErrServerNotFound) {
		return newProblem(http.StatusNotFound, detailNoServer)
	}

	if err != nil {
		return err
	}

	auditPlace(ctx, server.GroupID, &server.ID)

	if !scopes.manage.Contains(server.GroupID) {
		return newProblem(http.StatusForbidden, detailBackupsNotYours)
	}

	return nil
}

// ListBackupRuns returns the runs the user may see.
func (s *Server) ListBackupRuns(
	ctx context.Context,
	request openapi.ListBackupRunsRequestObject,
) (openapi.ListBackupRunsResponseObject, error) {
	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	seen := scopes.seen()

	runs, err := s.backups.ListRuns(ctx, backup.RunFilter{
		AllGroups: seen.All,
		GroupIDs:  seen.Groups,
		PlanID:    request.Params.PlanId,
		BeforeID:  request.Params.BeforeId,
		Limit:     valueOr(request.Params.Limit, 0),
	})
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListBackupRuns200JSONResponse, 0, len(runs))
	for _, run := range runs {
		response = append(response, toAPIBackupRun(run))
	}

	return response, nil
}

// ListBackups returns the backups the user may see.
func (s *Server) ListBackups(
	ctx context.Context,
	request openapi.ListBackupsRequestObject,
) (openapi.ListBackupsResponseObject, error) {
	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	seen := union(scopes.seen(), scopes.restore)

	backups, err := s.backups.ListBackups(ctx, backup.Filter{
		AllGroups: seen.All,
		GroupIDs:  seen.Groups,
		PlanID:    request.Params.PlanId,
		ServerID:  request.Params.ServerId,
		BeforeID:  request.Params.BeforeId,
		Limit:     valueOr(request.Params.Limit, 0),
	})
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListBackups200JSONResponse, 0, len(backups))
	for _, item := range backups {
		response = append(response, toAPIBackup(item))
	}

	return response, nil
}

// RestoreBackup starts copying a backup into a volume.
func (s *Server) RestoreBackup(
	ctx context.Context,
	request openapi.RestoreBackupRequestObject,
) (openapi.RestoreBackupResponseObject, error) {
	body := *request.Body
	params := backup.RestoreParams{
		BackupID:  request.BackupId,
		ServerID:  body.ServerId,
		Volume:    body.Volume,
		Overwrite: valueOr(body.Overwrite, false),
	}

	auditObject(ctx, "volume", params.Volume)
	auditDetail(ctx, "backup_id", params.BackupID.String())
	auditDetail(ctx, "overwrite", params.Overwrite)

	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	item, err := s.backups.GetBackup(ctx, params.BackupID)
	if errors.Is(err, backup.ErrNotFound) || err == nil && (item.GroupID == nil || !union(scopes.seen(), scopes.restore).Contains(*item.GroupID)) {
		return nil, newProblem(http.StatusNotFound, detailNoBackup)
	}

	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "from_volume", item.Volume)
	auditDetail(ctx, "from_server", item.ServerName)

	server, err := s.fleet.GetServer(ctx, params.ServerID)
	if errors.Is(err, fleet.ErrServerNotFound) {
		return nil, newProblem(http.StatusNotFound, detailNoServer)
	}

	if err != nil {
		return nil, err
	}

	auditPlace(ctx, server.GroupID, &server.ID)

	if !scopes.restore.Contains(server.GroupID) {
		return nil, newProblem(http.StatusForbidden, detailRestoreNotYours)
	}

	restore, err := s.backups.StartRestore(ctx, params, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	return openapi.RestoreBackup202JSONResponse(toAPIBackupRestore(restore)), nil
}

// ListBackupRestores returns the restores the user may see.
func (s *Server) ListBackupRestores(
	ctx context.Context,
	request openapi.ListBackupRestoresRequestObject,
) (openapi.ListBackupRestoresResponseObject, error) {
	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	seen := union(scopes.seen(), scopes.restore)

	restores, err := s.backups.ListRestores(ctx, seen.All, seen.Groups, valueOr(request.Params.Limit, 0))
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListBackupRestores200JSONResponse, 0, len(restores))
	for _, restore := range restores {
		response = append(response, toAPIBackupRestore(restore))
	}

	return response, nil
}

// GetBackupRestore returns one restore.
func (s *Server) GetBackupRestore(
	ctx context.Context,
	request openapi.GetBackupRestoreRequestObject,
) (openapi.GetBackupRestoreResponseObject, error) {
	scopes, err := s.backupScopes(ctx)
	if err != nil {
		return nil, err
	}

	restore, err := s.backups.GetRestore(ctx, request.RestoreId)
	if errors.Is(err, backup.ErrNotFound) || err == nil && (restore.GroupID == nil || !union(scopes.seen(), scopes.restore).Contains(*restore.GroupID)) {
		return nil, newProblem(http.StatusNotFound, detailNoRestore)
	}

	if err != nil {
		return nil, err
	}

	return openapi.GetBackupRestore200JSONResponse(toAPIBackupRestore(restore)), nil
}

func destinationParamsFrom(body openapi.BackupDestinationRequest) backup.DestinationParams {
	return backup.DestinationParams{
		GroupID:   body.GroupId,
		Name:      body.Name,
		Endpoint:  body.Endpoint,
		Secure:    valueOr(body.Secure, true),
		Region:    valueOr(body.Region, ""),
		Bucket:    body.Bucket,
		Prefix:    valueOr(body.Prefix, ""),
		AccessKey: body.AccessKey,
		SecretKey: valueOr(body.SecretKey, ""),
	}
}

// auditBackupDestination records a destination's settings. The keys are
// never recorded.
func auditBackupDestination(ctx context.Context, params backup.DestinationParams) {
	auditPlace(ctx, params.GroupID, nil)
	auditDetail(ctx, "name", params.Name)
	auditDetail(ctx, "endpoint", params.Endpoint)
	auditDetail(ctx, "bucket", params.Bucket)
	auditDetail(ctx, "prefix", params.Prefix)
	auditDetail(ctx, "secret_key_changed", params.SecretKey != "")
}

func backupParamsFrom(body openapi.BackupPlanRequest) backup.PlanParams {
	return backup.PlanParams{
		Name:          body.Name,
		ServerID:      body.ServerId,
		DestinationID: body.DestinationId,
		Project:       body.Project,
		Volumes:       valueOr(body.Volumes, nil),
		Mode:          string(body.Mode),
		Container:     body.CommandContainer,
		Command:       body.Command,
		Frequency:     string(body.Frequency),
		Weekday:       body.Weekday,
		Minute:        body.MinuteOfDay,
		KeepDaily:     body.KeepDaily,
		KeepWeekly:    body.KeepWeekly,
		KeepMonthly:   body.KeepMonthly,
		IsEnabled:     body.IsEnabled,
		ChannelIDs:    body.ChannelIds,
	}
}

func auditBackupPlan(ctx context.Context, params backup.PlanParams) {
	auditDetail(ctx, "name", params.Name)
	auditDetail(ctx, "server_id", params.ServerID.String())
	auditDetail(ctx, "destination_id", params.DestinationID.String())
	auditDetail(ctx, "mode", params.Mode)
	auditDetail(ctx, "frequency", params.Frequency)
	auditDetail(ctx, "minute_of_day", params.Minute)
	auditDetail(ctx, "keep", []int{params.KeepDaily, params.KeepWeekly, params.KeepMonthly})
	auditDetail(ctx, "is_enabled", params.IsEnabled)

	if params.Project != nil {
		auditDetail(ctx, "project", *params.Project)
	} else {
		auditDetail(ctx, "volumes", params.Volumes)
	}

	// The command itself may hold a password, such as PGPASSWORD=...
	if params.Container != nil {
		auditDetail(ctx, "command_container", *params.Container)
	}
}

func toAPIBackupDestination(destination backup.Destination, canManage bool) openapi.BackupDestination {
	return openapi.BackupDestination{
		Id:        destination.ID,
		GroupId:   destination.GroupID,
		Name:      destination.Name,
		Endpoint:  destination.Endpoint,
		Secure:    destination.Secure,
		Region:    destination.Region,
		Bucket:    destination.Bucket,
		Prefix:    destination.Prefix,
		AccessKey: destination.AccessKey,
		Recipient: destination.Recipient,
		CanManage: canManage,
		CreatedAt: destination.CreatedAt,
		UpdatedAt: destination.UpdatedAt,
	}
}

func toAPIBackupPlan(plan backup.Plan, scopes backupScopes) openapi.BackupPlan {
	return openapi.BackupPlan{
		Id:               plan.ID,
		Name:             plan.Name,
		ServerId:         plan.ServerID,
		ServerName:       plan.ServerName,
		GroupId:          plan.GroupID,
		DestinationId:    plan.DestinationID,
		Project:          plan.Project,
		Volumes:          plan.Volumes,
		Mode:             openapi.BackupMode(plan.Mode),
		CommandContainer: plan.Container,
		Command:          plan.Command,
		Frequency:        openapi.CleanupFrequency(plan.Frequency),
		Weekday:          plan.Weekday,
		MinuteOfDay:      plan.Minute,
		KeepDaily:        plan.KeepDaily,
		KeepWeekly:       plan.KeepWeekly,
		KeepMonthly:      plan.KeepMonthly,
		IsEnabled:        plan.IsEnabled,
		ChannelIds:       plan.ChannelIDs,
		NextRunAt:        plan.NextRunAt,
		CanManage:        scopes.manage.Contains(plan.GroupID),
		CanRestore:       scopes.restore.Contains(plan.GroupID),
		CreatedAt:        plan.CreatedAt,
		UpdatedAt:        plan.UpdatedAt,
	}
}

func toAPIBackupRun(run backup.Run) openapi.BackupRun {
	return openapi.BackupRun{
		Id:          run.ID,
		PlanId:      run.PlanID,
		PlanName:    run.PlanName,
		ServerId:    run.ServerID,
		ServerName:  run.ServerName,
		Trigger:     openapi.BackupRunTrigger(run.Trigger),
		RequestedAt: run.RequestedAt,
		StartedAt:   run.StartedAt,
		EndedAt:     run.EndedAt,
		Size:        run.Size,
		Failures:    run.Failures,
		Error:       run.Error,
	}
}

func toAPIBackup(item backup.Backup) openapi.Backup {
	return openapi.Backup{
		Id:            item.ID,
		DestinationId: item.DestinationID,
		PlanId:        item.PlanID,
		ServerId:      item.ServerID,
		ServerName:    item.ServerName,
		Volume:        item.Volume,
		Key:           item.Key,
		Size:          item.Size,
		CreatedAt:     item.CreatedAt,
	}
}

func toAPIBackupRestore(restore backup.Restore) openapi.BackupRestore {
	return openapi.BackupRestore{
		Id:         restore.ID,
		BackupId:   restore.BackupID,
		FromVolume: restore.FromVolume,
		FromServer: restore.FromServer,
		ServerId:   restore.ServerID,
		ServerName: restore.ServerName,
		Volume:     restore.Volume,
		Overwrite:  restore.Overwrite,
		StartedAt:  restore.StartedAt,
		EndedAt:    restore.EndedAt,
		Size:       restore.Size,
		Error:      restore.Error,
	}
}
