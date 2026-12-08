package tunnel

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutputFrames_RoundTrip(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	require.NoError(t, WriteOutput(&wire, OutputStdout, []byte("web-1  Started\n")))
	require.NoError(t, WriteOutput(&wire, OutputStderr, []byte("pulling\n")))
	require.NoError(t, WriteOutputExit(&wire, 17))

	output, err := ReadOutput(&wire, nil)
	require.NoError(t, err)
	assert.Equal(t, OutputStdout, output.Kind)
	assert.Equal(t, "web-1  Started\n", string(output.Data))

	output, err = ReadOutput(&wire, nil)
	require.NoError(t, err)
	assert.Equal(t, OutputStderr, output.Kind)
	assert.Equal(t, "pulling\n", string(output.Data))

	output, err = ReadOutput(&wire, nil)
	require.NoError(t, err)
	assert.Equal(t, Output{Kind: OutputExit, Code: 17}, output)

	_, err = ReadOutput(&wire, nil)
	assert.ErrorIs(t, err, io.EOF)
}

func TestWriteOutput_SplitsLongOutput(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	require.NoError(t, WriteOutput(&wire, OutputStderr, bytes.Repeat([]byte("x"), maxFramePayload+1)))

	first, err := ReadOutput(&wire, nil)
	require.NoError(t, err)
	assert.Len(t, first.Data, maxFramePayload)

	second, err := ReadOutput(&wire, nil)
	require.NoError(t, err)
	assert.Len(t, second.Data, 1)
}

func TestReadOutput_RefusesUnknownFrames(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	require.NoError(t, writeFrame(&wire, FrameKind(9), []byte("?")))

	_, err := ReadOutput(&wire, nil)
	require.ErrorIs(t, err, errProtocol)
}

func TestCommandHeader_Validate(t *testing.T) {
	t.Parallel()

	compose := CommandFile{Name: FileCompose, Size: 10}

	tests := []struct {
		name    string
		header  CommandHeader
		wantErr string
	}{
		{
			name:   "up with a compose file",
			header: CommandHeader{Name: CommandComposeUp, Project: "shop", Files: []CommandFile{compose}},
		},
		{
			name: "up with both files",
			header: CommandHeader{Name: CommandComposeUp, Project: "shop_2", Files: []CommandFile{
				compose, {Name: FileEnv, Size: 0},
			}},
		},
		{
			name:   "down needs no files",
			header: CommandHeader{Name: CommandComposeDown, Project: "shop", RemoveVolumes: true},
		},
		{
			name:    "up without a compose file",
			header:  CommandHeader{Name: CommandComposeUp, Project: "shop", Files: []CommandFile{{Name: FileEnv}}},
			wantErr: "needs the Compose file",
		},
		{
			name:    "down with files",
			header:  CommandHeader{Name: CommandComposeDown, Project: "shop", Files: []CommandFile{compose}},
			wantErr: "takes no files",
		},
		{
			name:    "a file outside the list",
			header:  CommandHeader{Name: CommandComposePull, Project: "shop", Files: []CommandFile{compose, {Name: "../passwd"}}},
			wantErr: "not a file",
		},
		{
			name:    "a file listed twice",
			header:  CommandHeader{Name: CommandComposePull, Project: "shop", Files: []CommandFile{compose, compose}},
			wantErr: "listed twice",
		},
		{
			name: "a file too large",
			header: CommandHeader{Name: CommandComposeRestart, Project: "shop", Files: []CommandFile{
				{Name: FileCompose, Size: MaxCommandFileBytes + 1},
			}},
			wantErr: "larger than",
		},
		{
			name:    "an unknown command",
			header:  CommandHeader{Name: "rm_rf", Project: "shop"},
			wantErr: "unknown command",
		},
		{
			name:    "a project name with a slash",
			header:  CommandHeader{Name: CommandComposeDown, Project: "../etc"},
			wantErr: "project name",
		},
		{
			name:    "an upper-case project name",
			header:  CommandHeader{Name: CommandComposeDown, Project: "Shop"},
			wantErr: "project name",
		},
		{
			name:    "a project name that starts with a dash",
			header:  CommandHeader{Name: CommandComposeDown, Project: "-p"},
			wantErr: "project name",
		},
		{
			name:    "a project name too long",
			header:  CommandHeader{Name: CommandComposeDown, Project: strings.Repeat("a", 64)},
			wantErr: "project name",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := test.header.Validate()
			if test.wantErr == "" {
				assert.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, ErrInvalidCommand)
			assert.Contains(t, err.Error(), test.wantErr)
		})
	}
}
