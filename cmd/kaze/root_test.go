package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runCommand runs a fresh command tree with args and returns what it wrote.
func runCommand(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()

	var out, errOut bytes.Buffer

	root := newRootCommand(buildInfo{version: "1.2.3", commit: "abc1234", date: "2026-12-08T00:00:00Z"})
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)

	err = root.ExecuteContext(context.WithoutCancel(t.Context()))

	return out.String(), errOut.String(), err
}

func TestNewRootCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		args        []string
		expectedOut []string
		wantErr     string
	}{
		{
			name:        "no arguments prints help",
			args:        nil,
			expectedOut: []string{"agent", "genkey", "migrate", "server", "token", "user", "version", "KAZE_"},
		},
		{
			name:        "version flag",
			args:        []string{"--version"},
			expectedOut: []string{"1.2.3"},
		},
		{
			name:    "unknown command",
			args:    []string{"fly"},
			wantErr: `unknown command "fly"`,
		},
		{
			name:    "unknown flag",
			args:    []string{"server", "--port", "1"},
			wantErr: "unknown flag: --port",
		},
		{
			name:    "server takes no arguments",
			args:    []string{"server", "now"},
			wantErr: `unknown command "now"`,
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
