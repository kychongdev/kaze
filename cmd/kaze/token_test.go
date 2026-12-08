package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/app"
)

// Creating the token is covered by the integration tests of internal/app.
// These tests cover what the command line itself checks and prints.

func TestNewTokenCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		args        []string
		expectedOut []string
		wantErr     string
	}{
		{
			name:        "no subcommand prints help",
			args:        []string{"token"},
			expectedOut: []string{"create"},
		},
		{
			name:    "create without flags",
			args:    []string{"token", "create"},
			wantErr: `required flag(s) "group", "server-name" not set`,
		},
		{
			name:    "create without a server name",
			args:    []string{"token", "create", "--group", "production"},
			wantErr: `required flag(s) "server-name" not set`,
		},
		{
			name:    "create with a stray argument",
			args:    []string{"token", "create", "web-1"},
			wantErr: `unknown command "web-1"`,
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

func TestPrintEnrollment(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	err := printEnrollment(&out, app.EnrollmentInvite{
		Group:      "production",
		ServerName: "web-1",
		Token:      "the-one-time-token",
		ExpiresAt:  time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC),
		ServerURL:  "https://kaze.example.com",
	})
	require.NoError(t, err)

	// The operator can copy the commands as they are.
	assert.Contains(t, out.String(), `server "web-1" in group "production"`)
	assert.Contains(t, out.String(), "works once")
	assert.Contains(t, out.String(), "  kaze agent enroll --server https://kaze.example.com --token the-one-time-token\n")
	assert.Contains(t, out.String(), "  kaze agent install\n")
}
