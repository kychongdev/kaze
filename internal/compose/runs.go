package compose

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// The actions a run records. They are the audit actions without their
// "compose." prefix.
const (
	ActionDeploy     = "deploy"
	ActionRollback   = "rollback"
	ActionPull       = "pull"
	ActionRestart    = "restart"
	ActionDown       = "down"
	ActionHookDeploy = "hook_deploy"
)

const (
	// maxRunOutput is how much of what a run printed is kept. When it
	// printed more, the start is dropped: the end says how it went.
	maxRunOutput = 1 << 20
	// runRetention is how long a run is kept after it ended.
	runRetention = 90 * 24 * time.Hour
	// listedRuns is how many runs of a project are listed.
	listedRuns = 50
	// maxOutputRead bounds the output read back, in case what is stored
	// is not what Kaze wrote.
	maxOutputRead = 2 * maxRunOutput
)

// Why a run could not finish, as the dashboard shows it.
const (
	reasonOffline     = "The server is offline."
	reasonLost        = "The connection to the server's agent was lost before the command ended. It may still be running on the server."
	reasonStopped     = "Kaze stopped during the run. The command may have gone on running on the server."
	reasonUnrecorded  = "Kaze could not write down how this run ended. Its log from that time says why."
	reasonNoVersion   = "The project has no version to deploy."
	reasonUnexplained = "The run failed. Kaze's log says why."
)

// errNoVersion is returned by a hook's run for a project with no version.
var errNoVersion = errors.New("compose: project has no version")

// Run is one Compose action on a project, from the dashboard or a hook.
type Run struct {
	ID     uuid.UUID
	Action string
	// HookID and HookName say which hook started it. The ID is nil once
	// the hook is removed; the name stays.
	HookID   *uuid.UUID
	HookName *string
	// UserID and UserEmail say who started it from the dashboard.
	UserID    *uuid.UUID
	UserEmail *string
	// Version is the version it deployed or ran with, while it is kept.
	Version     *int
	RequestedAt time.Time
	// StartedAt is nil while the run waits for another action to end.
	StartedAt *time.Time
	EndedAt   *time.Time
	// ExitCode is that of the last Compose command; nil when none ended.
	ExitCode *int
	// Error says in words why the run could not finish.
	Error *string
	// IsTruncated says that the start of the output was dropped.
	IsTruncated bool
}

// Runs returns the newest runs of a managed project, newest first.
func (s *Service) Runs(ctx context.Context, serverID uuid.UUID, name string) ([]Run, error) {
	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return nil, err
	}

	rows, err := s.queries.ListComposeRuns(ctx, store.ListComposeRunsParams{ProjectID: project.ID, MaxRuns: listedRuns})
	if err != nil {
		return nil, fmt.Errorf("listing runs: %w", err)
	}

	runs := make([]Run, 0, len(rows))
	for _, row := range rows {
		runs = append(runs, Run{
			ID:          row.ID,
			Action:      row.Action,
			HookID:      row.HookID,
			HookName:    row.HookName,
			UserID:      row.UserID,
			UserEmail:   row.UserEmail,
			Version:     intPointer(row.Version),
			RequestedAt: row.RequestedAt,
			StartedAt:   row.StartedAt,
			EndedAt:     row.EndedAt,
			ExitCode:    intPointer(row.ExitCode),
			Error:       row.Error,
			IsTruncated: row.IsTruncated,
		})
	}

	return runs, nil
}

// RunOutput returns one run of a managed project and what it printed.
func (s *Service) RunOutput(ctx context.Context, serverID uuid.UUID, name string, runID uuid.UUID) (Run, string, error) {
	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return Run{}, "", err
	}

	row, err := s.queries.GetComposeRun(ctx, store.GetComposeRunParams{ID: runID, ProjectID: project.ID})
	if store.IsNotFound(err) {
		return Run{}, "", ErrRunNotFound
	}

	if err != nil {
		return Run{}, "", fmt.Errorf("getting run: %w", err)
	}

	output, err := expandOutput(row.Output)
	if err != nil {
		return Run{}, "", err
	}

	run := Run{
		ID:          row.ID,
		Action:      row.Action,
		HookID:      row.HookID,
		HookName:    row.HookName,
		UserID:      row.UserID,
		UserEmail:   row.UserEmail,
		Version:     intPointer(row.Version),
		RequestedAt: row.RequestedAt,
		StartedAt:   row.StartedAt,
		EndedAt:     row.EndedAt,
		ExitCode:    intPointer(row.ExitCode),
		Error:       row.Error,
		IsTruncated: row.IsTruncated,
	}

	return run, output, nil
}

// EndInterrupted ends the runs that were running when Kaze stopped. Call it
// when Kaze starts, before any action runs.
func (s *Service) EndInterrupted(ctx context.Context) (int64, error) {
	reason := reasonStopped

	ended, err := s.queries.EndInterruptedComposeRuns(ctx, &reason)
	if err != nil {
		return 0, fmt.Errorf("ending interrupted runs: %w", err)
	}

	return ended, nil
}

// runParams says what a run from the dashboard is.
type runParams struct {
	projectID uuid.UUID
	action    string
	userID    *uuid.UUID
	versionID *uuid.UUID
}

// recorded runs action as a run of the project: it writes the run down,
// keeps what the action prints and writes down how it ended. It returns the
// action's error.
func (s *Service) recorded(ctx context.Context, params runParams, output OutputFunc, action func(OutputFunc) error) error {
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("generating run id: %w", err)
	}

	if err := s.endLeftover(ctx, params.projectID); err != nil {
		return err
	}

	_, err = s.queries.CreateComposeRun(ctx, store.CreateComposeRunParams{
		ID:        id,
		ProjectID: params.projectID,
		Action:    params.action,
		UserID:    params.userID,
		VersionID: params.versionID,
	})
	if err != nil {
		return fmt.Errorf("recording run: %w", err)
	}

	return s.execute(ctx, id, output, action)
}

// endLeftover ends the runs of a project that still count as running. The
// caller holds the project, so none of them is: how such a run ended could
// not be written down, as when the database was away at that moment.
//
// A project may have one running run. Left as it is, such a run would
// refuse every later one until Kaze starts again.
func (s *Service) endLeftover(ctx context.Context, projectID uuid.UUID) error {
	reason := reasonUnrecorded

	ended, err := s.queries.EndLeftoverComposeRuns(ctx, store.EndLeftoverComposeRunsParams{
		ProjectID: projectID,
		Error:     &reason,
	})
	if err != nil {
		return fmt.Errorf("ending leftover runs: %w", err)
	}

	if ended > 0 {
		s.logger.WarnContext(ctx, "ended compose runs whose end was never written down",
			slog.String("project_id", projectID.String()),
			slog.Int64("runs", ended),
		)
	}

	return nil
}

// execute runs action for a run that is written down already, and writes
// down how it ended. It returns the action's error.
func (s *Service) execute(ctx context.Context, runID uuid.UUID, output OutputFunc, action func(OutputFunc) error) error {
	var kept outputBuffer

	err := action(func(piece Output) error {
		kept.write(piece.Text)

		if output == nil {
			return nil
		}

		return output(piece)
	})

	s.finishRun(ctx, runID, &kept, err)

	return err
}

// finishRun writes down how a run ended. A failure to do so is logged: the
// action has happened, and its result goes back to whoever asked. The run
// then still counts as running; the project's next run ends it first.
func (s *Service) finishRun(ctx context.Context, runID uuid.UUID, kept *outputBuffer, runErr error) {
	exitCode, reason := s.outcome(ctx, runErr)

	output, isTruncated := kept.result()

	packed, err := packOutput(output)
	if err != nil {
		s.logger.ErrorContext(ctx, "compressing the output of a run", slog.Any("error", err))

		packed = nil
	}

	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()

	err = s.queries.FinishComposeRun(finishCtx, store.FinishComposeRunParams{
		ID:          runID,
		ExitCode:    exitCode,
		Error:       reason,
		Output:      packed,
		IsTruncated: isTruncated,
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "recording how a run ended", slog.Any("error", err))
	}
}

// outcome turns how an action ended into what a run records: the exit code
// of a command that ran to its end, or a reason in words.
func (s *Service) outcome(ctx context.Context, err error) (exitCode *int32, reason *string) {
	if code, hasEnded := exitCodeOf(err); hasEnded {
		return &code, nil
	}

	text := reasonUnexplained

	switch refused, isRefused := errors.AsType[*tunnel.RefusedError](err); {
	case errors.Is(err, docker.ErrOffline):
		text = reasonOffline
	case errors.Is(err, ErrConnectionLost):
		text = reasonLost
	case errors.Is(err, errNoVersion):
		text = reasonNoVersion
	case isRefused:
		text = "The agent refused: " + refused.Reason + "."
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		text = reasonStopped
	default:
		s.logger.WarnContext(ctx, "a compose run failed", slog.Any("error", err))
	}

	return nil, &text
}

// outputBuffer keeps the last maxRunOutput bytes of what a run printed.
type outputBuffer struct {
	data        []byte
	isTruncated bool
}

func (b *outputBuffer) write(text string) {
	b.data = append(b.data, text...)

	// Cut only now and then, so a long run does not copy on every piece.
	if len(b.data) > 2*maxRunOutput {
		b.cut()
	}
}

// cut drops all but the last maxRunOutput bytes, starting at a whole
// character.
func (b *outputBuffer) cut() {
	if len(b.data) <= maxRunOutput {
		return
	}

	start := len(b.data) - maxRunOutput
	for start < len(b.data) && !utf8.RuneStart(b.data[start]) {
		start++
	}

	b.data = append([]byte(nil), b.data[start:]...)
	b.isTruncated = true
}

func (b *outputBuffer) result() ([]byte, bool) {
	b.cut()

	return b.data, b.isTruncated
}

// packOutput compresses output for storing. No output is stored as NULL.
func packOutput(output []byte) ([]byte, error) {
	if len(output) == 0 {
		return nil, nil
	}

	var packed bytes.Buffer

	writer := gzip.NewWriter(&packed)

	if _, err := writer.Write(output); err != nil {
		return nil, fmt.Errorf("compressing output: %w", err)
	}

	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("compressing output: %w", err)
	}

	return packed.Bytes(), nil
}

// expandOutput reverses packOutput.
func expandOutput(packed []byte) (string, error) {
	if len(packed) == 0 {
		return "", nil
	}

	reader, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return "", fmt.Errorf("reading output: %w", err)
	}

	output, err := io.ReadAll(io.LimitReader(reader, maxOutputRead))
	if err != nil {
		return "", fmt.Errorf("reading output: %w", err)
	}

	return string(output), nil
}
