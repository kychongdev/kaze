package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/app"
)

// The commands that reach the database are covered by the integration tests
// of internal/app. These tests cover what the command line itself checks.

func TestNewUserCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		args        []string
		expectedOut []string
		wantErr     string
	}{
		{
			name:        "no subcommand prints help",
			args:        []string{"user"},
			expectedOut: []string{"create", "reset"},
		},
		{
			name:    "unknown subcommand",
			args:    []string{"user", "fly"},
			wantErr: `unknown command "fly" for "kaze user"`,
		},
		{
			name:    "create without flags",
			args:    []string{"user", "create"},
			wantErr: `required flag(s) "email", "name" not set`,
		},
		{
			name:    "create without name",
			args:    []string{"user", "create", "--email", "ada@example.com"},
			wantErr: `required flag(s) "name" not set`,
		},
		{
			name:    "create with a stray argument",
			args:    []string{"user", "create", "ada@example.com"},
			wantErr: `unknown command "ada@example.com"`,
		},
		{
			name:    "reset without email",
			args:    []string{"user", "reset"},
			wantErr: `required flag(s) "email" not set`,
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

func TestPrintInvite(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	err := printInvite(&out, "Created", app.SetupInvite{
		Email:     "ada@example.com",
		URL:       "https://kaze.example.com/setup/tok",
		ExpiresAt: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
	})

	require.NoError(t, err)
	assert.Contains(t, out.String(), "Created ada@example.com")
	assert.Contains(t, out.String(), "https://kaze.example.com/setup/tok\n")
	assert.Contains(t, out.String(), "2026")
}
