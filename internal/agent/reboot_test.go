package agent

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// reboot opens a reboot stream and reads the agent's answer.
func reboot(t *testing.T, session *tunnel.Session) (tunnel.RebootResult, error) {
	t.Helper()

	stream, err := session.Open(t.Context(), tunnel.StreamReboot, nil)
	if err != nil {
		return tunnel.RebootResult{}, err
	}

	defer func() { _ = stream.Close() }()

	result, err := tunnel.ReadRebootResult(stream)
	require.NoError(t, err)

	return result, nil
}

func TestAgent_Reboot(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "rebooted")
	kaze := newFakeKaze(t)
	startAgentWith(t, kaze, fakeDaemon(t, ""), []Option{WithRebootCommand("touch", marker)})

	session := kaze.nextSession()

	result, err := reboot(t, session)
	require.NoError(t, err)
	assert.Empty(t, result.Error)
	assert.FileExists(t, marker)

	// The server is going down: no second reboot, and no Compose command
	// that would be cut off.
	_, err = reboot(t, session)

	refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "a second reboot is refused, got %v", err)
	assert.Contains(t, refused.Reason, "rebooting")
}

func TestAgent_RebootFails(t *testing.T) {
	t.Parallel()

	kaze := newFakeKaze(t)
	startAgentWith(t, kaze, fakeDaemon(t, ""), []Option{
		WithRebootCommand("sh", "-c", "echo 'System has not been booted with systemd' >&2; exit 1"),
	})

	session := kaze.nextSession()

	result, err := reboot(t, session)
	require.NoError(t, err)
	assert.Equal(t, "sh -c echo 'System has not been booted with systemd' >&2; exit 1 failed: "+
		"System has not been booted with systemd", result.Error)

	// Nothing went down, so it may be tried again.
	result, err = reboot(t, session)
	require.NoError(t, err)
	assert.NotEmpty(t, result.Error)
}
