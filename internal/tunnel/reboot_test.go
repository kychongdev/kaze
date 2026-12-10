package tunnel

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRebootResult_RoundTrip(t *testing.T) {
	t.Parallel()

	var buffer bytes.Buffer

	require.NoError(t, WriteRebootResult(&buffer, RebootResult{}))
	require.NoError(t, WriteRebootResult(&buffer, RebootResult{Error: "systemctl is not installed"}))
	assert.Equal(t, "{}\n{\"error\":\"systemctl is not installed\"}\n", buffer.String())

	result, err := ReadRebootResult(strings.NewReader("{}\n"))
	require.NoError(t, err)
	assert.Empty(t, result.Error)

	result, err = ReadRebootResult(strings.NewReader(`{"error":"systemctl is not installed"}` + "\n"))
	require.NoError(t, err)
	assert.Equal(t, "systemctl is not installed", result.Error)

	// A reason too long for the line is replaced, not cut into bad JSON.
	buffer.Reset()
	require.NoError(t, WriteRebootResult(&buffer, RebootResult{Error: strings.Repeat("x", 10_000)}))

	result, err = ReadRebootResult(&buffer)
	require.NoError(t, err)
	assert.Contains(t, result.Error, "agent's log")

	_, err = ReadRebootResult(strings.NewReader("not json\n"))
	require.Error(t, err)
}
