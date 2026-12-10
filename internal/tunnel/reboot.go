package tunnel

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
)

// maxRebootResultBytes caps the one line an agent answers a reboot with.
const maxRebootResultBytes = 4 << 10

// RebootResult is the one line of JSON an agent answers an accepted reboot
// stream with. The stream has no header. An empty Error means the server
// was told to reboot, and the agent goes away with it. The line may never
// come: a server that goes down fast takes the stream with it.
type RebootResult struct {
	Error string `json:"error,omitempty"`
}

// WriteRebootResult sends the result of a reboot.
func WriteRebootResult(w io.Writer, result RebootResult) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encoding reboot result: %w", err)
	}

	if len(encoded) >= maxRebootResultBytes {
		encoded, _ = json.Marshal(RebootResult{Error: "the reboot failed; the agent's log says why"}) //nolint:errchkjson // a fixed string
	}

	if _, err := w.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("writing reboot result: %w", err)
	}

	return nil
}

// ReadRebootResult reads what WriteRebootResult sent.
func ReadRebootResult(r io.Reader) (RebootResult, error) {
	line, err := bufio.NewReaderSize(io.LimitReader(r, maxRebootResultBytes), maxRebootResultBytes).ReadBytes('\n')
	if err != nil {
		return RebootResult{}, fmt.Errorf("reading reboot result: %w", err)
	}

	var result RebootResult

	if err := json.Unmarshal(line, &result); err != nil {
		return RebootResult{}, fmt.Errorf("%w: reboot result is not json", errProtocol)
	}

	return result, nil
}
