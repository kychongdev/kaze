package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/agent"
)

// What the agent does once it runs is covered by the tests of
// internal/agent. These tests cover the command line around it.

func TestNewAgentCommand(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "agent.json")

	tests := []struct {
		name        string
		args        []string
		expectedOut []string
		wantErr     string
	}{
		{
			name:        "no subcommand prints help",
			args:        []string{"agent"},
			expectedOut: []string{"enroll", "install", "run", "needs no open port"},
		},
		{
			name:    "unknown subcommand",
			args:    []string{"agent", "fly"},
			wantErr: `unknown command "fly" for "kaze agent"`,
		},
		{
			name:    "enroll without the address",
			args:    []string{"agent", "enroll", "--token", "abc"},
			wantErr: `required flag(s) "server" not set`,
		},
		{
			name:    "enroll without a token",
			args:    []string{"agent", "enroll", "--server", "https://kaze.example.com", "--config", missing},
			wantErr: "the enrollment token is missing",
		},
		{
			name:    "enroll over plain http",
			args:    []string{"agent", "enroll", "--server", "http://kaze.example.com", "--token", "abc", "--config", missing},
			wantErr: "must use https",
		},
		{
			name:    "run before enrolling",
			args:    []string{"agent", "run", "--config", missing},
			wantErr: "this server is not enrolled",
		},
		{
			name:    "install before enrolling",
			args:    []string{"agent", "install", "--no-start", "--config", missing, "--unit", filepath.Join(t.TempDir(), "kaze-agent.service")},
			wantErr: "this server is not enrolled",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stdout, _, err := runCommand(t, tt.args...)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)

			for _, expected := range tt.expectedOut {
				assert.Contains(t, stdout, expected)
			}
		})
	}
}

// fakeEnrollment is a Kaze that enrolls whoever asks, and remembers the
// token it was given.
func fakeEnrollment(t *testing.T, serverID uuid.UUID) (address string, receivedToken func() string) {
	t.Helper()

	tokens := make(chan string, 4)

	// Only enrollment is answered; the tunnel endpoint does not exist here.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/agent/enroll", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"token"`
		}

		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))

		tokens <- body.Token

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"server_id":   serverID,
			"server_name": "web-1",
			"credential":  "credential-from-kaze",
		}))
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server.URL, func() string {
		t.Helper()

		select {
		case token := <-tokens:
			return token
		case <-time.After(10 * time.Second):
			require.FailNow(t, "kaze was not asked")

			return ""
		}
	}
}

func TestAgentEnrollAndInstall(t *testing.T) {
	t.Parallel()

	serverID := uuid.New()
	address, receivedToken := fakeEnrollment(t, serverID)
	directory := t.TempDir()
	configPath := filepath.Join(directory, "agent.json")
	unitPath := filepath.Join(directory, "kaze-agent.service")

	stdout, _, err := runCommand(t, "agent", "enroll", "--server", address, "--token", "token-on-the-command-line", "--config", configPath)
	require.NoError(t, err)
	assert.Equal(t, "token-on-the-command-line", receivedToken())
	assert.Contains(t, stdout, `Enrolled as server "web-1" (`+serverID.String()+`)`)
	assert.Contains(t, stdout, configPath)
	assert.Contains(t, stdout, "kaze agent install")
	assert.NotContains(t, stdout, "credential-from-kaze", "the credential is written to the file, not shown")

	cfg, err := agent.LoadConfig(configPath)
	require.NoError(t, err)
	assert.Equal(t, serverID, cfg.ServerID)
	assert.Equal(t, "credential-from-kaze", cfg.Credential)

	// A second enrollment needs --force.
	_, _, err = runCommand(t, "agent", "enroll", "--server", address, "--token", "another", "--config", configPath)
	require.ErrorIs(t, err, agent.ErrAlreadyEnrolled)

	_, _, err = runCommand(t, "agent", "enroll", "--force", "--server", address, "--token", "another", "--config", configPath)
	require.NoError(t, err)
	assert.Equal(t, "another", receivedToken())

	// The unit can be written without touching systemd.
	stdout, _, err = runCommand(t, "agent", "install", "--no-start", "--config", configPath, "--unit", unitPath)
	require.NoError(t, err)
	assert.Contains(t, stdout, "written, not started")

	unit, err := fs.ReadFile(os.DirFS(filepath.Dir(unitPath)), filepath.Base(unitPath))
	require.NoError(t, err)
	assert.Contains(t, string(unit), " agent run --config "+configPath)
}

// Not parallel: it changes an environment variable.
func TestAgentEnroll_TokenFromEnvironment(t *testing.T) {
	address, receivedToken := fakeEnrollment(t, uuid.New())

	t.Setenv(envEnrollToken, "token-from-the-environment")

	_, _, err := runCommand(t, "agent", "enroll", "--server", address, "--config", filepath.Join(t.TempDir(), "agent.json"))
	require.NoError(t, err)
	assert.Equal(t, "token-from-the-environment", receivedToken())
}

func TestAgentRun_StopsCleanly(t *testing.T) {
	t.Parallel()

	address, _ := fakeEnrollment(t, uuid.New())
	configPath := filepath.Join(t.TempDir(), "agent.json")

	_, _, err := runCommand(t, "agent", "enroll", "--server", address, "--token", "a-token", "--config", configPath)
	require.NoError(t, err)

	var out, logs bytes.Buffer

	root := newRootCommand(buildInfo{version: "1.2.3"})
	root.SetOut(&out)
	root.SetErr(&logs)
	root.SetArgs([]string{"agent", "run", "--debug", "--config", configPath})

	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- root.ExecuteContext(ctx) }()

	// The fake Kaze has no tunnel endpoint, so the agent keeps retrying
	// until it is told to stop, which is what Ctrl+C does.
	time.Sleep(200 * time.Millisecond)
	stop()

	select {
	case err := <-done:
		require.NoError(t, err, "a clean stop is not an error")
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the agent did not stop")
	}

	assert.Empty(t, out.String(), "logs go to stderr")
	assert.Contains(t, logs.String(), "agent started")
	assert.Contains(t, logs.String(), `"version":"1.2.3"`)
	assert.NotContains(t, logs.String(), "credential-from-kaze")
}
