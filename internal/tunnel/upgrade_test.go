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
