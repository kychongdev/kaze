//go:build integration

package compose

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// toldFailure is one call of the notifier.
type toldFailure struct {
	channelIDs []uuid.UUID
	failure    DeployFailure
}

// fakeNotifier records what the channels were told. With hold set, a call
// does not return until hold is closed, as a channel that does not answer.
type fakeNotifier struct {
	mu   sync.Mutex
	told []toldFailure
	hold chan struct{}
}

func (n *fakeNotifier) NotifyDeployFailed(ctx context.Context, channelIDs []uuid.UUID, failure DeployFailure) {
	n.mu.Lock()
	n.told = append(n.told, toldFailure{channelIDs: channelIDs, failure: failure})
	n.mu.Unlock()

	if n.hold == nil {
		return
	}

	select {
	case <-n.hold:
	case <-ctx.Done():
	}
}

func (n *fakeNotifier) calls() []toldFailure {
	n.mu.Lock()
	defer n.mu.Unlock()

	return append([]toldFailure(nil), n.told...)
}

// addChannel adds an alert channel and returns its ID. Its settings are
// never read: the notifier of these tests is a fake.
func (f *fixture) addChannel(t *testing.T, name string) uuid.UUID {
	t.Helper()

	id := uuid.New()

	_, err := f.pool.Exec(t.Context(),
		"INSERT INTO alert_channels (id, name, kind, config_enc, target) VALUES ($1, $2, 'webhook', $3, 'example.com')",
		id, name+"-"+id.String(), []byte{1},
	)
	require.NoError(t, err)

	return id
}

// addHook adds a hook to shop and returns its secret.
func (f *fixture) addHook(t *testing.T, name string, channelIDs ...uuid.UUID) string {
	t.Helper()

	_, token, err := f.service.CreateHook(t.Context(), f.target.ServerID, "shop",
		HookParams{Name: name, IsEnabled: true, ChannelIDs: channelIDs}, &f.user)
	require.NoError(t, err)

	return token
}

// startRunning runs the service's waiting runs until the test ends.
func (f *fixture) startRunning(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		f.service.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-stopped
	})
}

// failPulls makes every pull of the fake agent fail.
func (f *fixture) failPulls() {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()

	f.agent.codes[tunnel.CommandComposePull] = 1
}

// ended reports whether a run of shop has ended.
func (f *fixture) ended(t *testing.T, runID uuid.UUID) bool {
	t.Helper()

	run, _, err := f.service.RunOutput(t.Context(), f.target.ServerID, "shop", runID)
	require.NoError(t, err)

	return run.EndedAt != nil
}

// loseTheEndOfTheLastRun puts the newest run back to running, as when the
// database was away at the moment it ended.
func (f *fixture) loseTheEndOfTheLastRun(t *testing.T) {
	t.Helper()

	_, err := f.pool.Exec(t.Context(), `
		UPDATE compose_runs SET ended_at = NULL, exit_code = NULL
		WHERE id = (SELECT id FROM compose_runs ORDER BY requested_at DESC, id DESC LIMIT 1)`)
	require.NoError(t, err)
}

func TestRuns_ARunWhoseEndWasNeverWrittenDownDoesNotHoldUpTheNextAction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	f.loseTheEndOfTheLastRun(t)

	require.NoError(t, f.service.Restart(t.Context(), f.target, "shop", &f.user, ignore))

	runs, err := f.service.Runs(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	require.Len(t, runs, 2)

	restart, deploy := runs[0], runs[1]
	require.NotNil(t, restart.ExitCode)
	assert.Equal(t, 0, *restart.ExitCode)

	require.NotNil(t, deploy.EndedAt, "the leftover run is ended")
	assert.Nil(t, deploy.ExitCode)
	require.NotNil(t, deploy.Error)
	assert.Equal(t, reasonUnrecorded, *deploy.Error)

	// Every action goes through the same door.
	f.loseTheEndOfTheLastRun(t)

	_, err = f.service.Rollback(t.Context(), f.target, "shop", 1, &f.user, ignore)
	require.NoError(t, err)

	f.loseTheEndOfTheLastRun(t)
	require.NoError(t, f.service.Down(t.Context(), f.target, "shop", false, &f.user, ignore))
}

func TestRuns_ARunWhoseEndWasNeverWrittenDownDoesNotHoldUpAHook(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	ci := f.addHook(t, "CI")

	f.loseTheEndOfTheLastRun(t)
	f.startRunning(t)

	call, err := f.service.CallHook(t.Context(), ci)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return f.ended(t, call.RunID) }, 30*time.Second, 20*time.Millisecond)

	run, _, err := f.service.RunOutput(t.Context(), f.target.ServerID, "shop", call.RunID)
	require.NoError(t, err)
	require.NotNil(t, run.ExitCode, "error: %v", run.Error)
	assert.Equal(t, 0, *run.ExitCode)
}

func TestHooks_EveryHookThatAskedForAFailedRunHasItsChannelsTold(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	notifier := &fakeNotifier{}
	f.service.notifier = notifier

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	ops, team, shared := f.addChannel(t, "ops"), f.addChannel(t, "team"), f.addChannel(t, "shared")
	ci := f.addHook(t, "CI", ops, shared)
	nightly := f.addHook(t, "Nightly", team, shared)

	f.failPulls()

	// While another action has the project, a run waits and a second call
	// joins it.
	unlock, err := f.service.lock(f.target.ServerID, "shop")
	require.NoError(t, err)

	f.startRunning(t)

	first, err := f.service.CallHook(t.Context(), ci)
	require.NoError(t, err)

	second, err := f.service.CallHook(t.Context(), nightly)
	require.NoError(t, err)
	require.Equal(t, first.RunID, second.RunID, "the second call joins the run that waits")

	unlock()

	require.Eventually(t, func() bool { return len(notifier.calls()) == 1 }, 30*time.Second, 20*time.Millisecond)

	told := notifier.calls()[0]
	assert.ElementsMatch(t, []uuid.UUID{ops, team, shared}, told.channelIDs, "a channel of both hooks is told once")
	assert.Equal(t, "CI, Nightly", told.failure.Hook)
	assert.Equal(t, "shop", told.failure.Project)
}

func TestHooks_AChannelThatDoesNotAnswerDoesNotHoldUpTheNextRun(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	notifier := &fakeNotifier{hold: make(chan struct{})}
	f.service.notifier = notifier

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	ci := f.addHook(t, "CI", f.addChannel(t, "ops"))

	f.failPulls()
	f.startRunning(t)

	first, err := f.service.CallHook(t.Context(), ci)
	require.NoError(t, err)

	// The first run failed and its message is stuck at the channel.
	require.Eventually(t, func() bool { return len(notifier.calls()) == 1 }, 30*time.Second, 20*time.Millisecond)
	require.True(t, f.ended(t, first.RunID))

	second, err := f.service.CallHook(t.Context(), ci)
	require.NoError(t, err)
	require.NotEqual(t, first.RunID, second.RunID)

	require.Eventually(t, func() bool { return f.ended(t, second.RunID) }, 30*time.Second, 20*time.Millisecond,
		"the second run must not wait for the message about the first")

	close(notifier.hold)
}
