package main

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewGenkeyCommand(t *testing.T) {
	t.Parallel()

	first, stderr, err := runCommand(t, "genkey")
	require.NoError(t, err)
	assert.Empty(t, stderr)

	second, _, err := runCommand(t, "genkey")
	require.NoError(t, err)

	// Exactly one line, so `KAZE_SECRET_KEY=$(kaze genkey)` works.
	require.True(t, strings.HasSuffix(first, "\n"))
	assert.Equal(t, 1, strings.Count(first, "\n"))

	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(first))
	require.NoError(t, err)
	assert.Len(t, key, 32)

	assert.NotEqual(t, first, second, "every run must print a new key")
}
