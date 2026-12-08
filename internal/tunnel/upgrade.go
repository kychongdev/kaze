package tunnel

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// MaxAgentBinaryBytes caps the size of an agent binary an upgrade fetches.
const MaxAgentBinaryBytes = 512 << 20

// maxUpgradeBinaries caps how many platforms one upgrade header lists.
const maxUpgradeBinaries = 16

// maxUpgradeResultBytes caps the one line an agent answers an upgrade with.
const maxUpgradeResultBytes = 4 << 10

var (
	platformPattern = regexp.MustCompile(`^[a-z0-9]{1,16}/[a-z0-9]{1,16}$`)
	sha256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
)

// ErrInvalidUpgrade is returned by UpgradeHeader.Validate.
var ErrInvalidUpgrade = errors.New("tunnel: invalid upgrade")

// UpgradeHeader is the header of an upgrade stream, which Kaze opens.
//
// The agent picks the binary of its own platform, downloads it from Kaze's
// API with its credential, and checks it against SHA256 before it replaces
// itself. The checksum comes over the tunnel, so a download that was
// changed on the way is caught.
type UpgradeHeader struct {
	// Version is the version of the binaries.
	Version string `json:"version"`
	// Binaries is keyed by platform, such as "linux/amd64".
	Binaries map[string]UpgradeBinary `json:"binaries"`
}

// UpgradeBinary describes the binary of one platform.
type UpgradeBinary struct {
	// SHA256 is the binary's checksum in lower-case hex.
	SHA256 string `json:"sha256"`
	// Size is its length in bytes.
	Size int64 `json:"size"`
}

// Validate checks what an agent must not take on trust.
func (h UpgradeHeader) Validate() error {
	if !versionPattern.MatchString(h.Version) {
		return fmt.Errorf("%w: version %q", ErrInvalidUpgrade, h.Version)
	}

	if len(h.Binaries) == 0 || len(h.Binaries) > maxUpgradeBinaries {
		return fmt.Errorf("%w: %d binaries", ErrInvalidUpgrade, len(h.Binaries))
	}

	for platform, binary := range h.Binaries {
		if !platformPattern.MatchString(platform) {
			return fmt.Errorf("%w: platform %q", ErrInvalidUpgrade, platform)
		}

		if !sha256Pattern.MatchString(binary.SHA256) {
			return fmt.Errorf("%w: checksum of %s", ErrInvalidUpgrade, platform)
		}

		if binary.Size <= 0 || binary.Size > MaxAgentBinaryBytes {
			return fmt.Errorf("%w: size of %s", ErrInvalidUpgrade, platform)
		}
	}

	return nil
}

// UpgradeResult is the one line of JSON an agent answers an accepted
// upgrade stream with. An empty Error means the new binary is in place and
// the agent restarts.
type UpgradeResult struct {
	Error string `json:"error,omitempty"`
}

// WriteUpgradeResult sends the result of an upgrade.
func WriteUpgradeResult(w io.Writer, result UpgradeResult) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encoding upgrade result: %w", err)
	}

	if len(encoded) >= maxUpgradeResultBytes {
		encoded, _ = json.Marshal(UpgradeResult{Error: "the upgrade failed; the agent's log says why"}) //nolint:errchkjson // a fixed string
	}

	if _, err := w.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("writing upgrade result: %w", err)
	}

	return nil
}

// ReadUpgradeResult reads what WriteUpgradeResult sent.
func ReadUpgradeResult(r io.Reader) (UpgradeResult, error) {
	line, err := bufio.NewReaderSize(io.LimitReader(r, maxUpgradeResultBytes), maxUpgradeResultBytes).ReadBytes('\n')
	if err != nil {
		return UpgradeResult{}, fmt.Errorf("reading upgrade result: %w", err)
	}

	var result UpgradeResult

	if err := json.Unmarshal(line, &result); err != nil {
		return UpgradeResult{}, fmt.Errorf("%w: upgrade result is not json", errProtocol)
	}

	return result, nil
}
