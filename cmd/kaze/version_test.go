package main

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewVersionCommand(t *testing.T) {
	t.Parallel()

	stdout, stderr, err := runCommand(t, "version")

	require.NoError(t, err)
	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "kaze 1.2.3")
	assert.Contains(t, stdout, "abc1234")
	assert.Contains(t, stdout, "2026-12-08T00:00:00Z")
	assert.Contains(t, stdout, runtime.Version())
}
