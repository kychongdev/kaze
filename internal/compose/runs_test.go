package compose

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutputBuffer_KeepsShortOutputWhole(t *testing.T) {
	t.Parallel()

	var buffer outputBuffer

	buffer.write("Pulling app\n")
	buffer.write("Started\n")

	data, isTruncated := buffer.result()
	assert.Equal(t, "Pulling app\nStarted\n", string(data))
	assert.False(t, isTruncated)
}

func TestOutputBuffer_KeepsTheEndAtAWholeCharacter(t *testing.T) {
	t.Parallel()

	var buffer outputBuffer

	// "é" is two bytes; a cut that falls in one must move past it.
	for range maxRunOutput {
		buffer.write("é")
	}

	buffer.write("the end\n")

	data, isTruncated := buffer.result()
	assert.True(t, isTruncated)
	assert.LessOrEqual(t, len(data), maxRunOutput)
	assert.True(t, utf8.Valid(data))
	assert.True(t, strings.HasSuffix(string(data), "é"+"the end\n"))
}

func TestPackOutput_RoundTrips(t *testing.T) {
	t.Parallel()

	packed, err := packOutput(nil)
	require.NoError(t, err)
	assert.Nil(t, packed)

	text, err := expandOutput(nil)
	require.NoError(t, err)
	assert.Empty(t, text)

	output := strings.Repeat("Container app  Started\n", 1000)

	packed, err = packOutput([]byte(output))
	require.NoError(t, err)
	assert.Less(t, len(packed), len(output))

	text, err = expandOutput(packed)
	require.NoError(t, err)
	assert.Equal(t, output, text)
}
