package tunnel

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
)

// ShellAction says what a shell stream is for. The values are part of the
// protocol and must not change.
type ShellAction string

// The actions of a shell stream.
const (
	// ShellOpen starts a shell and attaches the stream to it. The stream
	// then carries terminal frames, as a terminal stream does, until the
	// shell exits (FrameExit) or the stream is closed (FrameClosed). When
	// Kaze closes the stream the shell goes on with nobody attached.
	ShellOpen ShellAction = "open"
	// ShellAttach attaches the stream to a shell that is running. The
	// agent first sends the output it kept, then FrameReplayed, then what
	// follows. A stream that was attached before is closed with
	// ClosedTakenOver.
	ShellAttach ShellAction = "attach"
	// ShellEnd ends a shell. The agent closes the stream once the shell is
	// gone, or at once when there is no such shell.
	ShellEnd ShellAction = "end"
	// ShellList asks which shells are running. The agent answers with one
	// line, see ReadShellList.
	ShellList ShellAction = "list"
)

// MaxShellHistoryBytes is how much of a shell's latest output an agent
// keeps, to send to a stream that attaches.
const MaxShellHistoryBytes = 256 << 10

// MaxShellsPerAgent caps the shells one agent keeps at once.
const MaxShellsPerAgent = 100

const (
	// maxShellCommandParts caps the words of a container shell's command.
	maxShellCommandParts = 32
	// maxShellCommandBytes caps one word of it.
	maxShellCommandBytes = 255
	// maxShellListBytes caps the line an agent answers ShellList with.
	maxShellListBytes = 1 << 20
)

var (
	// shellIDPattern is a UUID in its usual text form.
	shellIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	// shellUserPattern is a user, user:group or uid:gid in a container.
	shellUserPattern = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,64}$`)
)

// ErrInvalidShell is returned by ShellHeader.Validate.
var ErrInvalidShell = errors.New("tunnel: invalid shell request")

// ShellHeader is the header of a shell stream.
type ShellHeader struct {
	Action ShellAction `json:"action"`
	// ID names the shell. Kaze chooses it when it opens one, as a UUID.
	// Every action but ShellList needs it.
	ID string `json:"id,omitempty"`
	// Cols and Rows are the size of the user's terminal, for ShellOpen and
	// ShellAttach.
	Cols uint16 `json:"cols,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
	// Container, for ShellOpen, starts the shell inside this container
	// instead of on the server itself.
	Container string `json:"container,omitempty"`
	// Command is the program and its arguments, for a shell inside a
	// container. A shell on the server runs the account's own shell.
	Command []string `json:"command,omitempty"`
	// User runs a container's shell as this user instead of the
	// container's own.
	User string `json:"user,omitempty"`
	// IdleSeconds, for ShellOpen, ends the shell once nothing was typed
	// and nothing printed for this long, attached or not.
	IdleSeconds uint32 `json:"idle_seconds,omitempty"`
	// WarnSeconds, for ShellOpen, is how long before that an attached
	// stream gets FrameIdleWarning. It is less than IdleSeconds.
	WarnSeconds uint32 `json:"warn_seconds,omitempty"`
	// DetachedIdleSeconds, for ShellOpen, ends the shell sooner while no
	// stream is attached: once nothing was typed or printed for this long.
	// Zero means IdleSeconds. Agents from before it ignore it and keep
	// IdleSeconds.
	DetachedIdleSeconds uint32 `json:"detached_idle_seconds,omitempty"`
}

// Validate checks what an agent must not take on trust. It returns an error
// wrapping ErrInvalidShell that says what is wrong.
func (h ShellHeader) Validate() error {
	if h.Action != ShellList && !shellIDPattern.MatchString(h.ID) {
		return fmt.Errorf("%w: id %q", ErrInvalidShell, h.ID)
	}

	switch h.Action {
	case ShellList, ShellEnd:
		return nil
	case ShellAttach:
		if !(TerminalHeader{Cols: h.Cols, Rows: h.Rows}).IsValid() {
			return fmt.Errorf("%w: terminal size", ErrInvalidShell)
		}

		return nil
	case ShellOpen:
		return h.validateOpen()
	default:
		return fmt.Errorf("%w: unknown action %q", ErrInvalidShell, h.Action)
	}
}

func (h ShellHeader) validateOpen() error {
	if !(TerminalHeader{Cols: h.Cols, Rows: h.Rows}).IsValid() {
		return fmt.Errorf("%w: terminal size", ErrInvalidShell)
	}

	if h.IdleSeconds == 0 || h.WarnSeconds == 0 || h.WarnSeconds >= h.IdleSeconds {
		return fmt.Errorf("%w: idle limit", ErrInvalidShell)
	}

	if h.Container == "" {
		if len(h.Command) != 0 || h.User != "" {
			return fmt.Errorf("%w: a shell on the server takes no command or user", ErrInvalidShell)
		}

		return nil
	}

	return h.validateContainer()
}

func (h ShellHeader) validateContainer() error {
	if !containerRefPattern.MatchString(h.Container) {
		return fmt.Errorf("%w: container %q", ErrInvalidShell, h.Container)
	}

	if h.User != "" && !shellUserPattern.MatchString(h.User) {
		return fmt.Errorf("%w: user %q", ErrInvalidShell, h.User)
	}

	if len(h.Command) == 0 || len(h.Command) > maxShellCommandParts {
		return fmt.Errorf("%w: command", ErrInvalidShell)
	}

	for _, part := range h.Command {
		if part == "" || len(part) > maxShellCommandBytes {
			return fmt.Errorf("%w: command", ErrInvalidShell)
		}
	}

	return nil
}

// ShellInfo describes one shell an agent keeps.
type ShellInfo struct {
	ID string `json:"id"`
	// Container is where the shell runs; empty for the server itself.
	Container string    `json:"container,omitempty"`
	StartedAt time.Time `json:"started_at"`
	// LastActivityAt is when something was last typed or printed.
	LastActivityAt time.Time `json:"last_activity_at"`
	// IsAttached is true while a stream is attached.
	IsAttached bool `json:"is_attached"`
}

// shellList is the line an agent answers ShellList with.
type shellList struct {
	Shells []ShellInfo `json:"shells"`
}

// WriteShellList sends the answer to ShellList.
func WriteShellList(w io.Writer, shells []ShellInfo) error {
	if shells == nil {
		shells = []ShellInfo{}
	}

	encoded, err := json.Marshal(shellList{Shells: shells})
	if err != nil {
		return fmt.Errorf("encoding shell list: %w", err)
	}

	if len(encoded) >= maxShellListBytes {
		return fmt.Errorf("%w: shell list is too large", errProtocol)
	}

	if _, err := w.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("writing shell list: %w", err)
	}

	return nil
}

// ReadShellList reads what WriteShellList sent.
func ReadShellList(r io.Reader) ([]ShellInfo, error) {
	line, err := bufio.NewReaderSize(io.LimitReader(r, maxShellListBytes), maxShellListBytes).ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("reading shell list: %w", err)
	}

	var list shellList

	if err := json.Unmarshal(line, &list); err != nil {
		return nil, fmt.Errorf("%w: shell list is not json", errProtocol)
	}

	return list.Shells, nil
}
