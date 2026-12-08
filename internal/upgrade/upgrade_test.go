package upgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlatformOf(t *testing.T) {
	t.Parallel()

	platform, isBinary := platformOf("kaze-linux-amd64")
	assert.True(t, isBinary)
	assert.Equal(t, "linux/amd64", platform)

	for _, name := range []string{"kaze", "kaze-linux", "kaze-linux-amd64-old", "other-linux-amd64", "kaze-Linux-amd64", "kaze--amd64"} {
		_, isBinary := platformOf(name)
		assert.False(t, isBinary, name)
	}
}

func TestBinaries(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	self := filepath.Join(t.TempDir(), "kaze")

	write := func(path, content string) {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	write(self, "self")
	write(filepath.Join(dir, "kaze-linux-arm64"), "arm")
	write(filepath.Join(dir, "README"), "not a binary")

	service := New("1.0.0", dir, nil, slog.New(slog.DiscardHandler), WithSelf(self))

	binaries, err := service.Binaries()
	require.NoError(t, err)

	platforms := map[string]string{}
	for _, binary := range binaries {
		platforms[binary.Platform()] = binary.SHA256
	}

	own := runtime.GOOS + "/" + runtime.GOARCH
	if own != "linux/arm64" {
		assert.Equal(t, sumOf("self"), platforms[own], "Kaze's own binary counts for its platform")
	}

	assert.Equal(t, sumOf("arm"), platforms["linux/arm64"])
	assert.Len(t, platforms, len(binaries))

	// A file that changes gets a new checksum.
	write(filepath.Join(dir, "kaze-linux-arm64"), "arm, rebuilt")

	binary, err := service.Binary("linux", "arm64")
	require.NoError(t, err)
	assert.Equal(t, sumOf("arm, rebuilt"), binary.SHA256)

	_, err = service.Binary("plan9", "mips")
	require.ErrorIs(t, err, ErrNoBinary)
}

func TestUpgrade_Current(t *testing.T) {
	t.Parallel()

	service := New("1.0.0", "", nil, slog.New(slog.DiscardHandler), WithSelf(""))

	require.ErrorIs(t, service.Upgrade(t.Context(), [16]byte{}, "1.0.0"), ErrCurrent)
	require.ErrorIs(t, service.Upgrade(t.Context(), [16]byte{}, "0.9.0"), ErrNoBinary)
}

func sumOf(content string) string {
	sum := sha256.Sum256([]byte(content))

	return hex.EncodeToString(sum[:])
}
