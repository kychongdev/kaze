package tunnel

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testShellID = "0190f3c4-1b2a-7c3d-8e4f-5a6b7c8d9e0f"

func TestShellFrames_RoundTrip(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	require.NoError(t, WriteReplayed(&wire))
	require.NoError(t, WriteIdleWarning(&wire, 60))
	require.NoError(t, WriteClosed(&wire, ClosedTakenOver))

	frame, err := ReadFrame(&wire, nil)
	require.NoError(t, err)
	assert.Equal(t, Frame{Kind: FrameReplayed}, frame)

	frame, err = ReadFrame(&wire, nil)
	require.NoError(t, err)
	assert.Equal(t, Frame{Kind: FrameIdleWarning, Seconds: 60}, frame)

	frame, err = ReadFrame(&wire, nil)
	require.NoError(t, err)
	assert.Equal(t, Frame{Kind: FrameClosed, Reason: ClosedTakenOver}, frame)

	// Payloads of the wrong size are not the protocol.
	wire.Reset()
	require.NoError(t, writeFrame(&wire, FrameClosed, []byte{1, 2}))
	_, err = ReadFrame(&wire, nil)
	require.ErrorIs(t, err, errProtocol)

	wire.Reset()
	require.NoError(t, writeFrame(&wire, FrameIdleWarning, []byte{1}))
	_, err = ReadFrame(&wire, nil)
	require.ErrorIs(t, err, errProtocol)

	wire.Reset()
	require.NoError(t, writeFrame(&wire, FrameReplayed, []byte{1}))
	_, err = ReadFrame(&wire, nil)
	require.ErrorIs(t, err, errProtocol)
}

func TestOutputInstalled_RoundTrip(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	require.NoError(t, WriteOutputInstalled(&wire))
	require.NoError(t, WriteOutputExit(&wire, 0))

	output, err := ReadOutput(&wire, nil)
	require.NoError(t, err)
	assert.Equal(t, OutputInstalled, output.Kind)

	output, err = ReadOutput(&wire, nil)
	require.NoError(t, err)
	assert.Equal(t, OutputExit, output.Kind)
}

func TestShellHeader_Validate(t *testing.T) {
	t.Parallel()

	openHost := func() ShellHeader {
		return ShellHeader{Action: ShellOpen, ID: testShellID, Cols: 80, Rows: 24, IdleSeconds: 1800, WarnSeconds: 60}
	}
	openContainer := func() ShellHeader {
		header := openHost()
		header.Container = "web-1"
		header.Command = []string{"/bin/sh"}

		return header
	}

	valid := []ShellHeader{
		{Action: ShellList},
		{Action: ShellEnd, ID: testShellID},
		{Action: ShellAttach, ID: testShellID, Cols: 1, Rows: 1},
		openHost(),
		openContainer(),
		func() ShellHeader { h := openContainer(); h.User = "1000:1000"; return h }(),
	}

	for _, header := range valid {
		require.NoError(t, header.Validate(), "%+v", header)
	}

	tests := []struct {
		name   string
		header ShellHeader
	}{
		{"unknown action", ShellHeader{Action: "explode", ID: testShellID}},
		{"no id", ShellHeader{Action: ShellEnd}},
		{"id that is not a uuid", ShellHeader{Action: ShellEnd, ID: "../../etc"}},
		{"attach without a size", ShellHeader{Action: ShellAttach, ID: testShellID}},
		{"open without an idle limit", func() ShellHeader { h := openHost(); h.IdleSeconds = 0; return h }()},
		{"warning not before the limit", func() ShellHeader { h := openHost(); h.WarnSeconds = h.IdleSeconds; return h }()},
		{"host shell with a command", func() ShellHeader { h := openHost(); h.Command = []string{"sh"}; return h }()},
		{"host shell with a user", func() ShellHeader { h := openHost(); h.User = "root"; return h }()},
		{"odd container", func() ShellHeader { h := openContainer(); h.Container = "-rm"; return h }()},
		{"container without a command", func() ShellHeader { h := openContainer(); h.Command = nil; return h }()},
		{"empty word", func() ShellHeader { h := openContainer(); h.Command = []string{"sh", ""}; return h }()},
		{"odd user", func() ShellHeader { h := openContainer(); h.User = "root; rm"; return h }()},
		{"long word", func() ShellHeader { h := openContainer(); h.Command = []string{strings.Repeat("x", 256)}; return h }()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, tt.header.Validate(), ErrInvalidShell)
		})
	}
}

func TestShellList_RoundTrip(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	shells := []ShellInfo{
		{ID: testShellID, StartedAt: started, LastActivityAt: started.Add(time.Minute), IsAttached: true},
		{ID: testShellID, Container: "web-1", StartedAt: started, LastActivityAt: started},
	}

	var wire bytes.Buffer

	require.NoError(t, WriteShellList(&wire, shells))

	got, err := ReadShellList(&wire)
	require.NoError(t, err)
	assert.Equal(t, shells, got)

	// No shells is an empty list, not a missing one.
	wire.Reset()
	require.NoError(t, WriteShellList(&wire, nil))
	assert.JSONEq(t, `{"shells":[]}`, wire.String())

	_, err = ReadShellList(strings.NewReader("not json\n"))
	require.ErrorIs(t, err, errProtocol)
}
