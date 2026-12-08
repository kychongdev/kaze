//go:build integration

package app

import (
	"context"
	"log/slog"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/agent"
	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/config"
	"github.com/kychongdev/kaze/internal/fleet"
)

func TestApp_CreateEnrollmentToken(t *testing.T) {
	t.Parallel()

	application := newTestApp(t)
	ctx := t.Context()

	// A typo in the group name must not quietly make a new group.
	_, err := application.CreateEnrollmentToken(ctx, EnrollmentParams{Group: "production", ServerName: "web-1"})
	require.ErrorIs(t, err, ErrGroupMissing)
	assert.Contains(t, err.Error(), "production")

	groups, err := application.access.ListGroups(ctx, access.Scope{All: true})
	require.NoError(t, err)
	assert.Empty(t, groups)

	invite, err := application.CreateEnrollmentToken(ctx, EnrollmentParams{
		Group:             "production",
		ServerName:        "web-1",
		IsKazeHost:        true,
		ShouldCreateGroup: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "production", invite.Group)
	assert.Equal(t, "web-1", invite.ServerName)
	assert.NotEmpty(t, invite.Token)
	assert.Equal(t, "https://kaze.example.com", invite.ServerURL)
	assert.WithinDuration(t, time.Now().Add(time.Hour), invite.ExpiresAt, time.Minute)

	// The group exists now and is used again, not made twice.
	second, err := application.CreateEnrollmentToken(ctx, EnrollmentParams{Group: "production", ServerName: "web-2"})
	require.NoError(t, err)

	groups, err = application.access.ListGroups(ctx, access.Scope{All: true})
	require.NoError(t, err)
	require.Len(t, groups, 1)

	// The token works.
	enrollment, err := application.fleet.Enroll(ctx, fleet.EnrollParams{Token: invite.Token})
	require.NoError(t, err)
	assert.Equal(t, "web-1", enrollment.Server.Name)
	assert.Equal(t, groups[0].ID, enrollment.Server.GroupID)
	assert.True(t, enrollment.Server.IsKazeHost)

	_, err = application.CreateEnrollmentToken(ctx, EnrollmentParams{Group: "production", ServerName: "web-1"})
	require.ErrorIs(t, err, fleet.ErrNameTaken)

	_, err = application.CreateEnrollmentToken(ctx, EnrollmentParams{Group: "production", ServerName: "  "})
	require.ErrorIs(t, err, fleet.ErrInvalidName)

	// What was done on the command line is in the audit log, without the
	// tokens.
	entries, err := application.audit.List(ctx, audit.Filter{IncludeGlobal: true, AllGroups: true})
	require.NoError(t, err)
	require.Len(t, entries, 2)

	for _, entry := range entries {
		assert.Equal(t, actionEnrollmentToken, entry.Action)
		assert.Equal(t, "group:"+groups[0].ID.String(), entry.Target)
		assert.Equal(t, "cli", entry.Detail["source"])
		assert.Nil(t, entry.UserID)
		assert.NotContains(t, entry.Detail, "token")

		for _, value := range entry.Detail {
			assert.NotEqual(t, invite.Token, value)
			assert.NotEqual(t, second.Token, value)
		}
	}
}

// TestApp_Serve_WithAgent runs the real server, adds a server the way an
// operator does (a token from the command line, then the agent's own
// enrollment over HTTP) and checks that Kaze still stops cleanly while the
// agent is connected.
func TestApp_Serve_WithAgent(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, database.NewEmptyDatabase(t))

	logs := &logBuffer{}
	logger := NewLogger(logs, config.Log{Format: config.LogFormatJSON, Level: slog.LevelInfo})

	application, err := New(t.Context(), cfg, logger)
	require.NoError(t, err)
	t.Cleanup(application.Close)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	served := make(chan error, 1)

	go func() { served <- application.Serve(ctx, "test") }()

	require.Eventually(t, func() bool { return startedAddr(logs.String()) != "" }, 30*time.Second, 20*time.Millisecond)

	// The agent is pointed at the address Kaze really listens on. In the
	// test that is plain http on this machine, which the agent allows.
	listening, err := url.Parse("http://" + startedAddr(logs.String()))
	require.NoError(t, err)

	invite, err := application.CreateEnrollmentToken(t.Context(), EnrollmentParams{
		Group:             "production",
		ServerName:        "web-1",
		ShouldCreateGroup: true,
	})
	require.NoError(t, err)

	configPath := filepath.Join(t.TempDir(), "agent.json")

	enrolled, err := agent.Enroll(t.Context(), agent.EnrollParams{
		ServerURL:  listening.String(),
		Token:      invite.Token,
		ConfigPath: configPath,
		// Nothing listens here: this test is about the connection to
		// Kaze, not about Docker.
		DockerHost: "tcp://127.0.0.1:1",
		Version:    "9.9.9",
	})
	require.NoError(t, err)
	assert.Equal(t, "web-1", enrolled.ServerName)

	agentConfig, err := agent.LoadConfig(configPath)
	require.NoError(t, err)

	runner, err := agent.New(agentConfig, "9.9.9", slog.New(slog.DiscardHandler), agent.WithBackoff(20*time.Millisecond, 100*time.Millisecond))
	require.NoError(t, err)

	agentCtx, stopAgent := context.WithCancel(context.WithoutCancel(t.Context()))
	agentDone := make(chan error, 1)

	go func() { agentDone <- runner.Run(agentCtx) }()

	t.Cleanup(func() {
		stopAgent()

		assert.NoError(t, <-agentDone)
	})

	// Kaze saw the agent connect.
	require.Eventually(t, func() bool {
		server, err := application.fleet.GetServer(t.Context(), enrolled.ServerID)

		return err == nil && server.LastSeenAt != nil
	}, 30*time.Second, 20*time.Millisecond)

	server, err := application.fleet.GetServer(t.Context(), enrolled.ServerID)
	require.NoError(t, err)
	assert.Equal(t, "9.9.9", server.AgentVersion)
	assert.Contains(t, logs.String(), "agent connected")

	// Stopping Kaze must not wait for the agent to go away by itself: a
	// tunnel is a connection that never ends on its own.
	stop()

	select {
	case err := <-served:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("Serve did not return while an agent was connected")
	}

	assert.Contains(t, logs.String(), "agent disconnected")
	assert.NotContains(t, logs.String(), invite.Token, "the enrollment token must not be logged")
	assert.NotContains(t, logs.String(), agentConfig.Credential, "the agent credential must not be logged")
}
