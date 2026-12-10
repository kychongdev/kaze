package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/compose"
)

// ListComposeHooks returns the deploy hooks of a project.
func (s *Server) ListComposeHooks(
	ctx context.Context,
	request openapi.ListComposeHooksRequestObject,
) (openapi.ListComposeHooksResponseObject, error) {
	hooks, err := s.compose.Hooks(ctx, serverFrom(ctx).ID, request.Name)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListComposeHooks200JSONResponse, 0, len(hooks))
	for _, hook := range hooks {
		response = append(response, toAPIComposeHook(hook))
	}

	return response, nil
}

// CreateComposeHook adds a deploy hook and answers its secret URL, once.
//
// security: whoever has the URL can deploy the project's current version,
// as compose.deploy allows. It can change neither the files nor the images.
func (s *Server) CreateComposeHook(
	ctx context.Context,
	request openapi.CreateComposeHookRequestObject,
) (openapi.CreateComposeHookResponseObject, error) {
	body := request.Body
	params := compose.HookParams{Name: body.Name, IsEnabled: body.Enabled == nil || *body.Enabled}

	if body.ChannelIds != nil {
		params.ChannelIDs = *body.ChannelIds
	}

	auditObject(ctx, auditKindProject, request.Name)
	auditDetail(ctx, "hook", body.Name)

	if len(params.ChannelIDs) > 0 {
		if err := s.requireAlertView(ctx); err != nil {
			return nil, err
		}
	}

	hook, token, err := s.compose.CreateHook(ctx, serverFrom(ctx).ID, request.Name, params, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "hook_id", hook.ID.String())

	return openapi.CreateComposeHook201JSONResponse{Hook: toAPIComposeHook(hook), Url: s.hookURL(token)}, nil
}

// UpdateComposeHook renames a hook, turns it on or off or changes its
// channels.
func (s *Server) UpdateComposeHook(
	ctx context.Context,
	request openapi.UpdateComposeHookRequestObject,
) (openapi.UpdateComposeHookResponseObject, error) {
	body := request.Body
	update := compose.HookUpdate{Name: body.Name, IsEnabled: body.Enabled, ChannelIDs: body.ChannelIds}

	auditObject(ctx, auditKindProject, request.Name)
	auditDetail(ctx, "hook_id", request.HookId.String())

	if body.Enabled != nil {
		auditDetail(ctx, "enabled", *body.Enabled)
	}

	// Taking channels off is a choice of channels too.
	if body.ChannelIds != nil {
		if err := s.requireAlertView(ctx); err != nil {
			return nil, err
		}
	}

	hook, err := s.compose.UpdateHook(ctx, serverFrom(ctx).ID, request.Name, request.HookId, update)
	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "hook", hook.Name)

	return openapi.UpdateComposeHook200JSONResponse(toAPIComposeHook(hook)), nil
}

// requireAlertView returns a 403 unless the user may see alert channels,
// which choosing the channels of a hook takes.
//
// security: deploying is given per group and alert channels belong to all
// of Kaze. Without this check, anyone who may deploy one project could
// have Kaze send to any channel whose ID they learned.
func (s *Server) requireAlertView(ctx context.Context) error {
	user, _ := currentUser(ctx)

	scope, err := s.access.ScopeOf(ctx, subjectOf(user), access.AlertView)
	if err != nil {
		return err
	}

	if !scope.Any() {
		return newProblem(http.StatusForbidden, "Choosing the alert channels of a hook takes the permission to see alert channels.")
	}

	return nil
}

// DeleteComposeHook removes a hook.
func (s *Server) DeleteComposeHook(
	ctx context.Context,
	request openapi.DeleteComposeHookRequestObject,
) (openapi.DeleteComposeHookResponseObject, error) {
	auditObject(ctx, auditKindProject, request.Name)
	auditDetail(ctx, "hook_id", request.HookId.String())

	if err := s.compose.DeleteHook(ctx, serverFrom(ctx).ID, request.Name, request.HookId); err != nil {
		return nil, err
	}

	return openapi.DeleteComposeHook204Response{}, nil
}

// RotateComposeHook gives a hook a new secret URL.
func (s *Server) RotateComposeHook(
	ctx context.Context,
	request openapi.RotateComposeHookRequestObject,
) (openapi.RotateComposeHookResponseObject, error) {
	auditObject(ctx, auditKindProject, request.Name)
	auditDetail(ctx, "hook_id", request.HookId.String())

	hook, token, err := s.compose.RotateHook(ctx, serverFrom(ctx).ID, request.Name, request.HookId)
	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "hook", hook.Name)

	return openapi.RotateComposeHook200JSONResponse{Hook: toAPIComposeHook(hook), Url: s.hookURL(token)}, nil
}

// ListComposeRuns returns the newest runs of a project.
func (s *Server) ListComposeRuns(
	ctx context.Context,
	request openapi.ListComposeRunsRequestObject,
) (openapi.ListComposeRunsResponseObject, error) {
	runs, err := s.compose.Runs(ctx, serverFrom(ctx).ID, request.Name)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListComposeRuns200JSONResponse, 0, len(runs))
	for _, run := range runs {
		response = append(response, toAPIComposeRun(run))
	}

	return response, nil
}

// GetComposeRun returns one run and what it printed.
func (s *Server) GetComposeRun(
	ctx context.Context,
	request openapi.GetComposeRunRequestObject,
) (openapi.GetComposeRunResponseObject, error) {
	run, output, err := s.compose.RunOutput(ctx, serverFrom(ctx).ID, request.Name, request.RunId)
	if err != nil {
		return nil, err
	}

	return openapi.GetComposeRun200JSONResponse{Run: toAPIComposeRun(run), Output: output}, nil
}

// CallDeployHook is called by CI to deploy a project.
func (s *Server) CallDeployHook(
	ctx context.Context,
	request openapi.CallDeployHookRequestObject,
) (openapi.CallDeployHookResponseObject, error) {
	runID, err := s.callHook(ctx, request.Secret)
	if err != nil {
		return nil, err
	}

	return openapi.CallDeployHook202JSONResponse{RunId: runID}, nil
}

// CallDeployHookBearer is CallDeployHook with the secret in a header.
func (s *Server) CallDeployHookBearer(
	ctx context.Context,
	request openapi.CallDeployHookBearerRequestObject,
) (openapi.CallDeployHookBearerResponseObject, error) {
	scheme, token, hasToken := strings.Cut(request.Params.Authorization, " ")
	if !hasToken || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		auditSkip(ctx)

		return nil, compose.ErrHookNotFound
	}

	runID, err := s.callHook(ctx, strings.TrimSpace(token))
	if err != nil {
		return nil, err
	}

	return openapi.CallDeployHookBearer202JSONResponse{RunId: runID}, nil
}

// callHook calls the hook with the secret and fills in its audit entry. A
// secret that leads to no hook writes no entry, as a wrong enrollment token
// does not: anyone can make up secrets.
//
// security: the secret itself is never written anywhere.
func (s *Server) callHook(ctx context.Context, token string) (uuid.UUID, error) {
	call, err := s.compose.CallHook(ctx, token)
	if errors.Is(err, compose.ErrHookNotFound) {
		auditSkip(ctx)

		return uuid.Nil, err
	}

	if call.HookID != uuid.Nil {
		draft := draftFrom(ctx)
		draft.entry.GroupID = &call.GroupID
		draft.entry.ServerID = &call.ServerID
		// The hook acts, not a user: its name stands where an email would.
		draft.entry.UserEmail = "Hook: " + call.HookName

		auditObject(ctx, auditKindProject, call.ProjectName)
		auditDetail(ctx, "hook_id", call.HookID.String())
		auditDetail(ctx, "hook", call.HookName)
	}

	if err != nil {
		return uuid.Nil, err
	}

	auditDetail(ctx, "run_id", call.RunID.String())

	return call.RunID, nil
}

// hookURL is the address a hook with the secret is called at.
func (s *Server) hookURL(token string) string {
	return s.publicURL.JoinPath(BasePath, "hooks", url.PathEscape(token)).String()
}

func toAPIComposeHook(hook compose.Hook) openapi.ComposeHook {
	channels := make([]openapi.ComposeHookChannel, 0, len(hook.Channels))
	for _, channel := range hook.Channels {
		channels = append(channels, openapi.ComposeHookChannel{Id: channel.ID, Name: channel.Name})
	}

	return openapi.ComposeHook{
		Id:        hook.ID,
		Name:      hook.Name,
		Enabled:   hook.IsEnabled,
		Channels:  channels,
		CreatedAt: hook.CreatedAt,
		UpdatedAt: hook.UpdatedAt,
	}
}

func toAPIComposeRun(run compose.Run) openapi.ComposeRun {
	return openapi.ComposeRun{
		Id:          run.ID,
		Action:      openapi.ComposeRunAction(run.Action),
		HookId:      run.HookID,
		HookName:    run.HookName,
		UserId:      run.UserID,
		UserEmail:   run.UserEmail,
		Version:     run.Version,
		RequestedAt: run.RequestedAt,
		StartedAt:   run.StartedAt,
		EndedAt:     run.EndedAt,
		ExitCode:    run.ExitCode,
		Error:       run.Error,
		Truncated:   run.IsTruncated,
	}
}
