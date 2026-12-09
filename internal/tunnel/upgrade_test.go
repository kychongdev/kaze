package tunnel

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpgradeHeader_Validate(t *testing.T) {
	t.Parallel()

	sum := strings.Repeat("ab", 32)
	valid := func() UpgradeHeader {
		return UpgradeHeader{Version: "1.2.3", Binaries: map[string]UpgradeBinary{"linux/amd64": {SHA256: sum, Size: 10}}}
	}

	require.NoError(t, valid().Validate())

	tests := []struct {
		name   string
		change func(*UpgradeHeader)
	}{
		{"no version", func(h *UpgradeHeader) { h.Version = "" }},
		{"version with a slash", func(h *UpgradeHeader) { h.Version = "../1" }},
		{"no binaries", func(h *UpgradeHeader) { h.Binaries = nil }},
		{"odd platform", func(h *UpgradeHeader) { h.Binaries["linux/../x"] = UpgradeBinary{SHA256: sum, Size: 1} }},
		{"short checksum", func(h *UpgradeHeader) { h.Binaries["linux/arm64"] = UpgradeBinary{SHA256: "ab", Size: 1} }},
		{"upper-case checksum", func(h *UpgradeHeader) {
			h.Binaries["linux/arm64"] = UpgradeBinary{SHA256: strings.ToUpper(sum), Size: 1}
		}},
		{"empty binary", func(h *UpgradeHeader) { h.Binaries["linux/arm64"] = UpgradeBinary{SHA256: sum} }},
		{"huge binary", func(h *UpgradeHeader) {
			h.Binaries["linux/arm64"] = UpgradeBinary{SHA256: sum, Size: MaxAgentBinaryBytes + 1}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			header := valid()
			tt.change(&header)
			assert.ErrorIs(t, header.Validate(), ErrInvalidUpgrade)
		})
	}
}

func TestUpgradeResult_RoundTrip(t *testing.T) {
	t.Parallel()

	var buffer bytes.Buffer

	require.NoError(t, WriteUpgradeResult(&buffer, UpgradeResult{Error: "the download failed"}))

	result, err := ReadUpgradeResult(&buffer)
	require.NoError(t, err)
	assert.Equal(t, "the download failed", result.Error)

	// A reason too long for the line is replaced, not cut into bad JSON.
	buffer.Reset()
	require.NoError(t, WriteUpgradeResult(&buffer, UpgradeResult{Error: strings.Repeat("x", 10_000)}))

	result, err = ReadUpgradeResult(&buffer)
	require.NoError(t, err)
	assert.Contains(t, result.Error, "agent's log")

	_, err = ReadUpgradeResult(strings.NewReader("not json\n"))
	require.Error(t, err)
}

// TestUpgradeStream_WireFormatStays pins what an upgrade sends and expects
// on the wire. Every agent that can connect must be upgradable, the oldest
// one Kaze still speaks included, so none of this may change in a way such
// an agent cannot read. A new field is fine; a renamed or retyped one is not.
func TestUpgradeStream_WireFormatStays(t *testing.T) {
	t.Parallel()

	sum := strings.Repeat("ab", 32)
	header := UpgradeHeader{Version: "1.2.3", Binaries: map[string]UpgradeBinary{"linux/amd64": {SHA256: sum, Size: 10}}}
	body := `{"version":"1.2.3","binaries":{"linux/amd64":{"sha256":"` + sum + `","size":10}}}`

	var preamble bytes.Buffer

	require.NoError(t, writePreamble(&preamble, StreamUpgrade, header))

	require.Len(t, body, 134)

	want := append([]byte{6, 0, 0, 0, 134}, body...)
	assert.Equal(t, want, preamble.Bytes(), "type 6, four bytes of length, the header as JSON")

	// The agent's answer: one line of JSON, with an empty object for success.
	var result bytes.Buffer

	require.NoError(t, WriteUpgradeResult(&result, UpgradeResult{}))
	require.NoError(t, WriteUpgradeResult(&result, UpgradeResult{Error: "no space left"}))
	assert.Equal(t, "{}\n{\"error\":\"no space left\"}\n", result.String())
}

func TestSupportsProtocol(t *testing.T) {
	t.Parallel()

	assert.True(t, SupportsProtocol(ProtocolVersion))
	assert.True(t, SupportsProtocol(MinProtocolVersion))
	assert.False(t, SupportsProtocol(MinProtocolVersion-1), "older than Kaze still speaks")
	assert.False(t, SupportsProtocol(ProtocolVersion+1), "newer than this Kaze")
	assert.False(t, SupportsProtocol(0), "an agent that sent no version")
}
