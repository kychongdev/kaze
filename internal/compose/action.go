package compose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// finishTimeout bounds writing down how a deploy ended. It runs after the
// request may have gone, so it cannot use the request's deadline.
const finishTimeout = 10 * time.Second

// Deploy saves files as the next version of a project and deploys it: the
// agent writes the files and runs `docker compose up`. A project Kaze does
// not manage yet is created; one that runs on the server but was started
// by hand must be imported first, so its history starts with what runs.
//
// The new version becomes the current one when the agent has written its
// files, even when Compose then fails: the server has them from then on.
// An agent older than tunnel.ProtocolKeepsShells does not say so; for it
// that is when the files were sent.
// A deploy that never got that far (the server is offline, the agent
// refuses) leaves the current version as it was. It returns a
// *CommandError when Compose failed.
func (s *Service) Deploy(
	ctx context.Context,
	target Target,
	name string,
	files Files,
	userID *uuid.UUID,
	output OutputFunc,
) (Version, error) {
	if !tunnel.IsProjectName(name) {
		return Version{}, ErrInvalidName
	}

	if err := CheckFiles(files); err != nil {
		return Version{}, err
	}

	unlock, err := s.lock(target.ServerID, name)
	if err != nil {
		return Version{}, err
	}
	defer unlock()

	_, err = s.queries.GetProjectByName(ctx, store.GetProjectByNameParams{ServerID: target.ServerID, Name: name})

	switch {
	case store.IsNotFound(err):
		if err := s.refuseHandStarted(ctx, target.ServerID, name); err != nil {
			return Version{}, err
		}
	case err != nil:
		return Version{}, fmt.Errorf("getting project: %w", err)
	}

	row, err := s.saveVersion(ctx, target.ServerID, name, files, newVersion{source: SourceDeploy, userID: userID})
	if err != nil {
		return Version{}, err
	}

	return s.recordedDeploy(ctx, target, name, row, files, ActionDeploy, userID, output)
}

// Rollback deploys an earlier version again, as a new version that copies
// it. It returns a *CommandError when Compose failed.
func (s *Service) Rollback(
	ctx context.Context,
	target Target,
	name string,
	number int,
	userID *uuid.UUID,
	output OutputFunc,
) (Version, error) {
	unlock, err := s.lock(target.ServerID, name)
	if err != nil {
		return Version{}, err
	}
	defer unlock()

	project, err := s.stored(ctx, target.ServerID, name)
	if err != nil {
		return Version{}, err
	}

	if number <= 0 {
		return Version{}, ErrNotFound
	}

	earlier, err := s.version(ctx, project, number)
	if err != nil {
		return Version{}, err
	}

	files, err := s.open(earlier)
	if err != nil {
		return Version{}, err
	}

	restoredFrom := earlier.Version

	row, err := s.saveVersion(ctx, target.ServerID, name, files, newVersion{
		source: SourceRollback, restoredFrom: &restoredFrom, userID: userID,
	})
	if err != nil {
		return Version{}, err
	}

	return s.recordedDeploy(ctx, target, name, row, files, ActionRollback, userID, output)
}

// recordedDeploy deploys a saved version as a run of the project.
func (s *Service) recordedDeploy(
	ctx context.Context,
	target Target,
	name string,
	row store.ProjectVersion,
	files Files,
	action string,
	userID *uuid.UUID,
	output OutputFunc,
) (Version, error) {
	version := toVersion(row)

	params := runParams{projectID: row.ProjectID, action: action, userID: userID, versionID: &row.ID}

	err := s.recorded(ctx, params, output, func(output OutputFunc) error {
		var err error

		version, err = s.deployVersion(ctx, target, name, row, files, output)

		return err
	})

	return version, err
}

// Import gives Kaze the files of a project that was started by hand, which
// makes it managed. Nothing is deployed: the project keeps running as it
// is. Its next deploy runs in Kaze's project directory, so relative paths
// in the file point there from then on.
//
// It returns ErrAlreadyManaged when Kaze has the project's file, and
// ErrNotFound when no project of that name runs on the server.
func (s *Service) Import(ctx context.Context, serverID uuid.UUID, name string, files Files, userID *uuid.UUID) (Version, error) {
	if !tunnel.IsProjectName(name) {
		return Version{}, ErrNotFound
	}

	if err := CheckFiles(files); err != nil {
		return Version{}, err
	}

	unlock, err := s.lock(serverID, name)
	if err != nil {
		return Version{}, err
	}
	defer unlock()

	project, err := s.Get(ctx, serverID, name)
	if err != nil {
		return Version{}, err
	}

	if project.IsManaged {
		return Version{}, ErrAlreadyManaged
	}

	row, err := s.saveVersion(ctx, serverID, name, files, newVersion{source: SourceImport, userID: userID, isCurrent: true})
	if err != nil {
		return Version{}, err
	}

	return toVersion(row), nil
}

// Pull downloads the images of a project's current version. It returns a
// *CommandError when Compose failed.
func (s *Service) Pull(ctx context.Context, target Target, name string, userID *uuid.UUID, output OutputFunc) error {
	return s.runOnCurrent(ctx, target, name, tunnel.CommandComposePull, userID, output)
}

// Restart restarts the containers of a project. It returns a
// *CommandError when Compose failed.
func (s *Service) Restart(ctx context.Context, target Target, name string, userID *uuid.UUID, output OutputFunc) error {
	return s.runOnCurrent(ctx, target, name, tunnel.CommandComposeRestart, userID, output)
}

// Down stops and removes the containers and networks of a project, and its
// volumes too when removeVolumes is set. Kaze keeps the project: deploying
// it brings it back. It returns a *CommandError when Compose failed.
func (s *Service) Down(
	ctx context.Context,
	target Target,
	name string,
	removeVolumes bool,
	userID *uuid.UUID,
	output OutputFunc,
) error {
	unlock, err := s.lock(target.ServerID, name)
	if err != nil {
		return err
	}
	defer unlock()

	project, err := s.stored(ctx, target.ServerID, name)
	if err != nil {
		return err
	}

	params := runParams{projectID: project.ID, action: ActionDown, userID: userID}

	return s.recorded(ctx, params, output, func(output OutputFunc) error {
		return s.run(ctx, target, tunnel.CommandHeader{
			Name: tunnel.CommandComposeDown, Project: name, RemoveVolumes: removeVolumes,
		}, Files{}, output, nil)
	})
}

// DeleteParams says how to delete a project.
type DeleteParams struct {
	// RemoveVolumes removes the project's volumes with its containers.
	RemoveVolumes bool
	// ForgetOnly deletes what Kaze stored and leaves the server alone: for
	// a server that is gone for good or cannot run Compose any more.
	ForgetOnly bool
}

// Delete takes a project down, removes the files Kaze wrote on the server
// and deletes its versions. When taking it down fails, nothing is deleted
// and a *CommandError says why.
func (s *Service) Delete(ctx context.Context, target Target, name string, params DeleteParams, output OutputFunc) error {
	unlock, err := s.lock(target.ServerID, name)
	if err != nil {
		return err
	}
	defer unlock()

	project, err := s.stored(ctx, target.ServerID, name)
	if err != nil {
		return err
	}

	if !params.ForgetOnly {
		err := s.run(ctx, target, tunnel.CommandHeader{
			Name: tunnel.CommandComposeDown, Project: name, RemoveVolumes: params.RemoveVolumes, RemoveFiles: true,
		}, Files{}, output, nil)
		if err != nil {
			return err
		}
	}

	// The project is down: forget it even if the request was cancelled.
	deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()

	if _, err := s.queries.DeleteProject(deleteCtx, project.ID); err != nil {
		return fmt.Errorf("deleting project: %w", err)
	}

	return nil
}

// refuseHandStarted returns ErrNotManaged when a project of that name runs
// on the server. A server that cannot be asked is not a reason to refuse:
// the deploy will say so itself.
func (s *Service) refuseHandStarted(ctx context.Context, serverID uuid.UUID, name string) error {
	project, err := s.Get(ctx, serverID, name)

	switch {
	case errors.Is(err, ErrNotFound):
		return nil
	case err != nil:
		return err
	case project.ContainersKnown && len(project.Containers) > 0:
		return ErrNotManaged
	default:
		return nil
	}
}

// runOnCurrent runs a command that needs the files of the current version,
// as a run of the project.
func (s *Service) runOnCurrent(
	ctx context.Context,
	target Target,
	name string,
	command tunnel.CommandName,
	userID *uuid.UUID,
	output OutputFunc,
) error {
	unlock, err := s.lock(target.ServerID, name)
	if err != nil {
		return err
	}
	defer unlock()

	project, err := s.stored(ctx, target.ServerID, name)
	if err != nil {
		return err
	}

	row, err := s.version(ctx, project, 0)
	if err != nil {
		return err
	}

	files, err := s.open(row)
	if err != nil {
		return err
	}

	action := ActionPull
	if command == tunnel.CommandComposeRestart {
		action = ActionRestart
	}

	params := runParams{projectID: project.ID, action: action, userID: userID, versionID: &row.ID}

	return s.recorded(ctx, params, output, func(output OutputFunc) error {
		return s.run(ctx, target, tunnel.CommandHeader{Name: command, Project: name}, files, output, nil)
	})
}

// newVersion is what a new version is made of, besides its files.
type newVersion struct {
	source       string
	restoredFrom *int32
	userID       *uuid.UUID
	// isCurrent makes the version the current one at once. A version that
	// is deployed becomes current only when its files reached the server.
	isCurrent bool
}

// saveVersion stores files as the next version of a project, creating the
// project when it is new, makes it the current one and drops the versions
// beyond the newest keptVersions.
func (s *Service) saveVersion(
	ctx context.Context,
	serverID uuid.UUID,
	name string,
	files Files,
	params newVersion,
) (store.ProjectVersion, error) {
	composeEnc, envEnc, err := s.seal(files)
	if err != nil {
		return store.ProjectVersion{}, err
	}

	var saved store.ProjectVersion

	err = store.InTx(ctx, s.pool, func(q *store.Queries) error {
		project, err := q.GetProjectByName(ctx, store.GetProjectByNameParams{ServerID: serverID, Name: name})
		if store.IsNotFound(err) {
			project, err = q.CreateProject(ctx, store.CreateProjectParams{
				ID: uuid.New(), ServerID: serverID, Name: name, CreatedBy: params.userID,
			})
		}

		if err != nil {
			return fmt.Errorf("getting project: %w", err)
		}

		if _, err := q.LockProject(ctx, project.ID); err != nil {
			return fmt.Errorf("locking project: %w", err)
		}

		saved, err = q.CreateProjectVersion(ctx, store.CreateProjectVersionParams{
			ID:           uuid.New(),
			ProjectID:    project.ID,
			ComposeEnc:   composeEnc,
			EnvEnc:       envEnc,
			Source:       params.source,
			RestoredFrom: params.restoredFrom,
			CreatedBy:    params.userID,
		})
		if err != nil {
			return fmt.Errorf("saving project version: %w", err)
		}

		if params.isCurrent {
			err = q.SetProjectCurrentVersion(ctx, store.SetProjectCurrentVersionParams{ID: project.ID, VersionID: &saved.ID})
			if err != nil {
				return fmt.Errorf("setting current version: %w", err)
			}
		}

		_, err = q.PruneProjectVersions(ctx, store.PruneProjectVersionsParams{ProjectID: project.ID, Keep: keptVersions})
		if err != nil {
			return fmt.Errorf("pruning project versions: %w", err)
		}

		return nil
	})
	if err != nil {
		return store.ProjectVersion{}, err
	}

	return saved, nil
}

// deployVersion runs `docker compose up` for a saved version and writes
// down how it ended.
func (s *Service) deployVersion(
	ctx context.Context,
	target Target,
	name string,
	row store.ProjectVersion,
	files Files,
	output OutputFunc,
) (Version, error) {
	header := tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: name}

	// Set once the files are on the server. From then on the version is
	// what the server has, whatever Compose makes of it.
	hasStarted := false

	var startErr error

	runErr := s.run(ctx, target, header, files, output, func() {
		hasStarted = true

		startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
		defer cancel()

		startErr = s.queries.SetProjectCurrentVersion(startCtx, store.SetProjectCurrentVersionParams{
			ID: row.ProjectID, VersionID: &row.ID,
		})
	})

	if startErr != nil {
		return toVersion(row), errors.Join(runErr, fmt.Errorf("setting current version: %w", startErr))
	}

	if !hasStarted {
		s.forgetIfNeverDeployed(ctx, row.ProjectID)

		return toVersion(row), runErr
	}

	code, hasEnded := exitCodeOf(runErr)
	if !hasEnded {
		return toVersion(row), runErr
	}

	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()

	deployedAt := time.Now()

	err := s.queries.FinishProjectVersionDeploy(finishCtx, store.FinishProjectVersionDeployParams{
		ID: row.ID, DeployedAt: &deployedAt, ExitCode: &code,
	})
	if err != nil {
		return toVersion(row), errors.Join(runErr, fmt.Errorf("recording deploy: %w", err))
	}

	row.DeployedAt = &deployedAt
	row.ExitCode = &code

	return toVersion(row), runErr
}

// forgetIfNeverDeployed removes a project whose first deploy never reached
// the server: it would be a managed project with no version to show.
func (s *Service) forgetIfNeverDeployed(ctx context.Context, projectID uuid.UUID) {
	forgetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()

	if _, err := s.queries.DeleteProjectWithoutCurrentVersion(forgetCtx, projectID); err != nil {
		s.logger.WarnContext(ctx, "removing a project that was never deployed", slog.Any("error", err))
	}
}

// exitCodeOf returns the exit code of a command that ran to its end.
func exitCodeOf(err error) (code int32, hasEnded bool) {
	if err == nil {
		return 0, true
	}

	if failed, isFailed := errors.AsType[*CommandError](err); isFailed {
		return failed.ExitCode, true
	}

	return 0, false
}

// run sends one command to the server's agent, passes on its output and
// returns a *CommandError when it fails.
//
// The command keeps running when ctx is cancelled: it is detached from the
// request, so a closed browser tab does not stop a deploy halfway. The
// agent itself also finishes a command Kaze stopped listening to.
//
// onStarted, if not nil, is called once the server has the files: when the
// agent says it wrote them, or for an agent too old to say so, once they
// are sent.
func (s *Service) run(
	ctx context.Context,
	target Target,
	header tunnel.CommandHeader,
	files Files,
	output OutputFunc,
	onStarted func(),
) error {
	if header.Name != tunnel.CommandComposeDown {
		header.Files = []tunnel.CommandFile{{Name: tunnel.FileCompose, Size: int64(len(files.Compose))}}
		if files.Env != "" {
			header.Files = append(header.Files, tunnel.CommandFile{Name: tunnel.FileEnv, Size: int64(len(files.Env))})
		}

		logins, err := s.loginsOf(ctx, target.GroupID)
		if err != nil {
			return err
		}

		header.Logins = logins
	}

	protocol, _ := s.runner.Protocol(target.ServerID)
	saysInstalled := protocol >= tunnel.ProtocolKeepsShells && header.Name != tunnel.CommandComposeDown

	conn, err := s.runner.OpenCommand(ctx, target.ServerID, header)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	// From here on the command runs on the server; only the agent's own
	// limit ends it.
	for _, file := range []string{files.Compose, files.Env} {
		if file == "" {
			continue
		}

		if _, err := io.WriteString(conn, file); err != nil {
			return fmt.Errorf("%w: sending the files: %w", ErrConnectionLost, err)
		}
	}

	onInstalled := onStarted
	if !saysInstalled {
		if onStarted != nil {
			onStarted()
		}

		onInstalled = nil
	}

	return s.passOutputOn(ctx, conn, target, header, output, onInstalled)
}

// passOutputOn reads what a command prints until its exit frame and hands
// it to output. onInstalled, if not nil, is called when the agent says the
// files are written. It returns a *CommandError when the command failed.
func (s *Service) passOutputOn(
	ctx context.Context,
	conn net.Conn,
	target Target,
	header tunnel.CommandHeader,
	output OutputFunc,
	onInstalled func(),
) error {
	// Output arrives cut by size, not by character. What is left of a
	// character at the end of a piece waits for the rest of it.
	var partial [2][]byte

	for {
		frame, err := tunnel.ReadOutput(conn, nil)
		if err != nil {
			s.logger.WarnContext(ctx, "compose command output ended early",
				slog.String("server_id", target.ServerID.String()),
				slog.String("project", header.Project),
				slog.Any("error", err),
			)

			return fmt.Errorf("%w: %w", ErrConnectionLost, err)
		}

		switch frame.Kind {
		case tunnel.OutputInstalled:
			if onInstalled != nil {
				onInstalled()
				onInstalled = nil
			}
		case tunnel.OutputExit:
			if frame.Code != 0 {
				return &CommandError{Command: header.Name, ExitCode: frame.Code}
			}

			return nil
		case tunnel.OutputStdout, tunnel.OutputStderr:
			isStderr := frame.Kind == tunnel.OutputStderr

			index := 0
			if isStderr {
				index = 1
			}

			text, rest := wholeCharacters(append(partial[index], frame.Data...))
			partial[index] = rest

			if text != "" {
				// A watcher that left does not stop the command.
				_ = output(Output{IsStderr: isStderr, Text: text})
			}
		}
	}
}

// loginsOf returns the registry logins of a group, for the agent.
func (s *Service) loginsOf(ctx context.Context, groupID uuid.UUID) ([]tunnel.RegistryLogin, error) {
	credentials, err := s.logins.GroupCredentials(ctx, groupID)
	if err != nil {
		return nil, fmt.Errorf("getting registry logins: %w", err)
	}

	logins := make([]tunnel.RegistryLogin, 0, len(credentials))
	for _, login := range credentials {
		logins = append(logins, tunnel.RegistryLogin{Host: login.Host, Username: login.Username, Password: login.Password})
	}

	return logins, nil
}

// wholeCharacters splits data into the text up to its last whole
// character and the bytes of an unfinished one at its end, which is at
// most three bytes. Bytes that are no text at all are passed on as they
// are: holding them back would not make them text.
func wholeCharacters(data []byte) (text string, rest []byte) {
	for cut := 1; cut < utf8.UTFMax && cut <= len(data); cut++ {
		tail := data[len(data)-cut:]

		if utf8.RuneStart(tail[0]) {
			if !utf8.FullRune(tail) {
				return string(data[:len(data)-cut]), append([]byte(nil), tail...)
			}

			break
		}
	}

	return string(data), nil
}
