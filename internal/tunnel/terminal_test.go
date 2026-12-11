package tunnel

import (
	"bytes"
	"io"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTerminalFrames_RoundTrip(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	require.NoError(t, WriteData(&wire, []byte("ls -la\n")))
	require.NoError(t, WriteResize(&wire, 120, 40))
	require.NoError(t, WriteExit(&wire, -1))

	buffer := make([]byte, 16)

	frame, err := ReadFrame(&wire, buffer)
	require.NoError(t, err)
	assert.Equal(t, FrameData, frame.Kind)
	assert.Equal(t, "ls -la\n", string(frame.Data))

	frame, err = ReadFrame(&wire, buffer)
	require.NoError(t, err)
	assert.Equal(t, Frame{Kind: FrameResize, Cols: 120, Rows: 40}, frame)

	frame, err = ReadFrame(&wire, buffer)
	require.NoError(t, err)
	assert.Equal(t, Frame{Kind: FrameExit, Code: -1}, frame)

	_, err = ReadFrame(&wire, buffer)
	assert.ErrorIs(t, err, io.EOF)
}

func TestWriteData_SplitsLongData(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	data := bytes.Repeat([]byte("x"), 2*maxFramePayload+5)
	require.NoError(t, WriteData(&wire, data))

	var (
		got    []byte
		frames int
	)

	for {
		frame, err := ReadFrame(&wire, nil)
		if err != nil {
			require.ErrorIs(t, err, io.EOF)

			break
		}

		frames++

		got = append(got, frame.Data...)
	}

	assert.Equal(t, 3, frames)
	assert.Equal(t, data, got)
}

func TestWriteData_EmptyWritesNothing(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	require.NoError(t, WriteData(&wire, nil))
	assert.Zero(t, wire.Len())
}

func TestReadFrame_RefusesWhatIsNotTheProtocol(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		wire []byte
	}{
		{name: "unknown kind", wire: []byte{9, 0, 0, 0, 0}},
		{name: "payload too large", wire: []byte{1, 0, 1, 0, 0}},
		{name: "short resize", wire: []byte{2, 0, 0, 0, 2, 0, 80}},
		{name: "resize to zero columns", wire: []byte{2, 0, 0, 0, 4, 0, 0, 0, 24}},
		{name: "resize beyond the limit", wire: []byte{2, 0, 0, 0, 4, 0xff, 0xff, 0, 24}},
		{name: "long exit", wire: []byte{3, 0, 0, 0, 5, 0, 0, 0, 0, 0}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := ReadFrame(bytes.NewReader(tt.wire), nil)
			assert.ErrorIs(t, err, errProtocol)
		})
	}
}

func TestReadFrame_CutOffFrameIsAnError(t *testing.T) {
	t.Parallel()

	_, err := ReadFrame(bytes.NewReader([]byte{1, 0, 0, 0, 5, 'a'}), nil)
	require.Error(t, err)
	assert.NotErrorIs(t, err, io.EOF, "a frame cut in the middle is not a clean end")
}

func TestTerminalHeader_IsValid(t *testing.T) {
	t.Parallel()

	assert.True(t, TerminalHeader{Cols: 80, Rows: 24}.IsValid())
	assert.True(t, TerminalHeader{Cols: MaxTerminalSide, Rows: 1}.IsValid())
	assert.False(t, TerminalHeader{Cols: 0, Rows: 24}.IsValid())
	assert.False(t, TerminalHeader{Cols: 80, Rows: MaxTerminalSide + 1}.IsValid())
}

func TestExitCode_Bytes(t *testing.T) {
	t.Parallel()

	// The bytes stay what older agents and Kaze send: big-endian, two's
	// complement.
	assert.Equal(t, []byte{0xff, 0xff, 0xff, 0xff}, appendCode(-1))
	assert.Equal(t, []byte{0, 0, 0, 17}, appendCode(17))

	for _, code := range []int32{0, 1, -1, 255, math.MaxInt32, math.MinInt32} {
		assert.Equal(t, code, readCode(appendCode(code)))
	}
}
