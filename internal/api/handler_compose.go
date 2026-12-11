package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/compose"
)

const (
	auditKindProject = "compose_project"

	// eventOutput carries what docker compose printed.
	eventOutput = "output"
)

// ListComposeProjects returns the Compose projects of a server.
func (s *Server) ListComposeProjects(
	ctx context.Context,
	_ openapi.ListComposeProjectsRequestObject,
) (openapi.ListComposeProjectsResponseObject, error) {
	projects, err := s.compose.List(ctx, serverFrom(ctx).ID)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListComposeProjects200JSONResponse, 0, len(projects))
	for _, project := range projects {
		response = append(response, toAPIComposeProject(project))
	}

	return response, nil
}

// GetComposeProject returns one project and its containers.
func (s *Server) GetComposeProject(
	ctx context.Context,
	request openapi.GetComposeProjectRequestObject,
) (openapi.GetComposeProjectResponseObject, error) {
	project, err := s.compose.Get(ctx, serverFrom(ctx).ID, request.Name)
	if err != nil {
		return nil, err
	}

	summary := toAPIComposeProject(project)

	containers := make([]openapi.Container, 0, len(project.Containers))
	for _, container := range project.Containers {
		containers = append(containers, toAPIContainer(container))
	}

	s.markRestartLoops(serverFrom(ctx).ID, containers)

	return openapi.GetComposeProject200JSONResponse{
		Name:            summary.Name,
		Managed:         summary.Managed,
		Current:         summary.Current,
		WorkingDir:      summary.WorkingDir,
		ContainersKnown: summary.ContainersKnown,
		Running:         summary.Running,
		Total:           summary.Total,
		Services:        summary.Services,
		Containers:      containers,
	}, nil
}

// DeployComposeProject saves the files as a new version and deploys it.
//
// security: a Compose file can start any container, with the host's root
// file system mounted if it likes. That is what compose.deploy allows.
func (s *Server) DeployComposeProject(
	ctx context.Context,
	request openapi.DeployComposeProjectRequestObject,
) (openapi.DeployComposeProjectResponseObject, error) {
	files := filesFrom(*request.Body)

	auditObject(ctx, auditKindProject, request.Name)

	// Checked before the stream opens, so a bad file is a plain 400.
	if err := compose.CheckFiles(files); err != nil {
		return nil, err
	}

	return s.streamToEnd(ctx, func(send sendFunc) error {
		version, err := s.compose.Deploy(ctx, s.composeTarget(ctx), request.Name, files, currentUserID(ctx), outputTo(send))
		if version.Number != 0 {
			auditDetail(ctx, "version", version.Number)
		}

		if err != nil {
			return err
		}

		return send(eventDone, toAPIComposeVersion(version))
	}), nil
}

// RollbackComposeProject deploys an earlier version again.
func (s *Server) RollbackComposeProject(
	ctx context.Context,
	request openapi.RollbackComposeProjectRequestObject,
) (openapi.RollbackComposeProjectResponseObject, error) {
	auditObject(ctx, auditKindProject, request.Name)
	auditDetail(ctx, "restored_from", request.Body.Version)

	return s.streamToEnd(ctx, func(send sendFunc) error {
		version, err := s.compose.Rollback(ctx, s.composeTarget(ctx), request.Name, request.Body.Version, currentUserID(ctx), outputTo(send))
		if version.Number != 0 {
			auditDetail(ctx, "version", version.Number)
		}

		if err != nil {
			return err
		}

		return send(eventDone, toAPIComposeVersion(version))
	}), nil
}

// PullComposeProject pulls the images of the current version.
func (s *Server) PullComposeProject(
	ctx context.Context,
	request openapi.PullComposeProjectRequestObject,
) (openapi.PullComposeProjectResponseObject, error) {
	auditObject(ctx, auditKindProject, request.Name)

	return s.streamToEnd(ctx, func(send sendFunc) error {
		if err := s.compose.Pull(ctx, s.composeTarget(ctx), request.Name, currentUserID(ctx), outputTo(send)); err != nil {
			return err
		}

		return send(eventDone, struct{}{})
	}), nil
}

// RestartComposeProject restarts the containers of a project.
func (s *Server) RestartComposeProject(
	ctx context.Context,
	request openapi.RestartComposeProjectRequestObject,
) (openapi.RestartComposeProjectResponseObject, error) {
	auditObject(ctx, auditKindProject, request.Name)

	return s.streamToEnd(ctx, func(send sendFunc) error {
		if err := s.compose.Restart(ctx, s.composeTarget(ctx), request.Name, currentUserID(ctx), outputTo(send)); err != nil {
			return err
		}

		return send(eventDone, struct{}{})
	}), nil
}

// DownComposeProject stops and removes a project's containers.
func (s *Server) DownComposeProject(
	ctx context.Context,
	request openapi.DownComposeProjectRequestObject,
) (openapi.DownComposeProjectResponseObject, error) {
	removeVolumes := request.Params.Volumes != nil && *request.Params.Volumes

	auditObject(ctx, auditKindProject, request.Name)
	auditDetail(ctx, "volumes", removeVolumes)

	// Volumes hold data: removing them is removing, not deploying.
	if removeVolumes {
		if err := s.require(ctx, access.ComposeRemove, "You are not allowed to remove a project's volumes."); err != nil {
			return nil, err
		}
	}

	return s.streamToEnd(ctx, func(send sendFunc) error {
		if err := s.compose.Down(ctx, s.composeTarget(ctx), request.Name, removeVolumes, currentUserID(ctx), outputTo(send)); err != nil {
			return err
		}

		return send(eventDone, struct{}{})
	}), nil
}

// DeleteComposeProject takes a project down and deletes it.
func (s *Server) DeleteComposeProject(
	ctx context.Context,
	request openapi.DeleteComposeProjectRequestObject,
) (openapi.DeleteComposeProjectResponseObject, error) {
	params := compose.DeleteParams{
		RemoveVolumes: request.Params.Volumes != nil && *request.Params.Volumes,
		ForgetOnly:    request.Params.Forget != nil && *request.Params.Forget,
	}

	auditObject(ctx, auditKindProject, request.Name)
	auditDetail(ctx, "volumes", params.RemoveVolumes)
	auditDetail(ctx, "forget", params.ForgetOnly)

	return s.streamToEnd(ctx, func(send sendFunc) error {
		if err := s.compose.Delete(ctx, s.composeTarget(ctx), request.Name, params, outputTo(send)); err != nil {
			return err
		}

		return send(eventDone, struct{}{})
	}), nil
}

// ListComposeVersions returns the stored versions of a project.
func (s *Server) ListComposeVersions(
	ctx context.Context,
	request openapi.ListComposeVersionsRequestObject,
) (openapi.ListComposeVersionsResponseObject, error) {
	versions, err := s.compose.Versions(ctx, serverFrom(ctx).ID, request.Name)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListComposeVersions200JSONResponse, 0, len(versions))
	for _, version := range versions {
		response = append(response, toAPIComposeVersion(version))
	}

	return response, nil
}

// GetComposeVersion returns the files of one version.
func (s *Server) GetComposeVersion(
	ctx context.Context,
	request openapi.GetComposeVersionRequestObject,
) (openapi.GetComposeVersionResponseObject, error) {
	files, version, err := s.compose.Files(ctx, serverFrom(ctx).ID, request.Name, request.Version)
	if err != nil {
		return nil, err
	}

	return openapi.GetComposeVersion200JSONResponse{
		Version: toAPIComposeVersion(version),
		Compose: files.Compose,
		Env:     files.Env,
	}, nil
}

// ImportComposeProject gives Kaze the files of a hand-started project.
func (s *Server) ImportComposeProject(
	ctx context.Context,
	request openapi.ImportComposeProjectRequestObject,
) (openapi.ImportComposeProjectResponseObject, error) {
	auditObject(ctx, auditKindProject, request.Name)

	version, err := s.compose.Import(ctx, serverFrom(ctx).ID, request.Name, filesFrom(*request.Body), currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	return openapi.ImportComposeProject201JSONResponse(toAPIComposeVersion(version)), nil
}

// currentUserID returns the ID of the logged-in user, for records that
// say who did something.
func currentUserID(ctx context.Context) *uuid.UUID {
	user, isLoggedIn := currentUser(ctx)
	if !isLoggedIn {
		return nil
	}

	return &user.ID
}

// composeTarget returns the server of the request as a Compose target.
func (s *Server) composeTarget(ctx context.Context) compose.Target {
	server := serverFrom(ctx)

	return compose.Target{ServerID: server.ID, GroupID: server.GroupID}
}

// require returns a 403 with detail unless the user holds permission for
// the server of the request.
func (s *Server) require(ctx context.Context, permission access.Permission, detail string) error {
	user, _ := currentUser(ctx)

	isAllowed, err := s.access.Can(ctx, subjectOf(user), permission, serverFrom(ctx).GroupID)
	if err != nil {
		return err
	}

	if !isAllowed {
		return newProblem(http.StatusForbidden, detail)
	}

	return nil
}

// outputTo passes a command's output on as stream messages.
func outputTo(send sendFunc) compose.OutputFunc {
	return func(output compose.Output) error {
		stream := openapi.ComposeOutputStreamStdout
		if output.IsStderr {
			stream = openapi.ComposeOutputStreamStderr
		}

		return send(eventOutput, openapi.ComposeOutput{Stream: stream, Text: output.Text})
	}
}

func filesFrom(body openapi.ComposeFiles) compose.Files {
	files := compose.Files{Compose: body.Compose}
	if body.Env != nil {
		files.Env = *body.Env
	}

	return files
}

func toAPIComposeProject(project compose.Project) openapi.ComposeProject {
	converted := openapi.ComposeProject{
		Name:            project.Name,
		Managed:         project.IsManaged,
		ContainersKnown: project.ContainersKnown,
		Running:         project.Running(),
		Total:           len(project.Containers),
		Services:        project.Services(),
	}

	if project.WorkingDir != "" {
		converted.WorkingDir = &project.WorkingDir
	}

	if project.Current != nil {
		current := toAPIComposeVersion(*project.Current)
		converted.Current = &current
	}

	return converted
}

func toAPIComposeVersion(version compose.Version) openapi.ComposeVersion {
	return openapi.ComposeVersion{
		Version:        version.Number,
		Source:         openapi.ComposeVersionSource(version.Source),
		RestoredFrom:   version.RestoredFrom,
		CreatedBy:      version.CreatedBy,
		CreatedByEmail: version.CreatedByEmail,
		CreatedAt:      version.CreatedAt,
		DeployedAt:     version.DeployedAt,
		ExitCode:       version.ExitCode,
	}
}
