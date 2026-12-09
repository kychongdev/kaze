package tunnel

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// CommandName is one command of the allowlist a command stream may run.
// The values are part of the protocol and must not change.
type CommandName string

// The commands an agent runs. Each is a fixed docker compose invocation:
// the agent builds the argument list itself and never runs text from Kaze
// through a shell.
const (
	// CommandComposeUp writes the project's files and runs
	// `docker compose up -d --remove-orphans`.
	CommandComposeUp CommandName = "compose_up"
	// CommandComposePull writes the project's files and runs
	// `docker compose pull`.
	CommandComposePull CommandName = "compose_pull"
	// CommandComposeRestart writes the project's files and runs
	// `docker compose restart`.
	CommandComposeRestart CommandName = "compose_restart"
	// CommandComposeDown runs `docker compose down --remove-orphans` by
	// project name, so it needs no files.
	CommandComposeDown CommandName = "compose_down"
)

// The files a command may carry.
const (
	// FileCompose is the Compose file of a project.
	FileCompose = "compose.yaml"
	// FileEnv is the .env file next to it, which Compose reads for
	// variables in the Compose file.
	FileEnv = ".env"
)

// MaxCommandFileBytes caps one file a command carries.
const MaxCommandFileBytes = 1 << 20

// maxLogins caps the registry logins a command carries.
const maxLogins = 100

// projectNamePattern is what Docker Compose accepts as a project name.
var projectNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ErrInvalidCommand is returned by CommandHeader.Validate.
var ErrInvalidCommand = errors.New("tunnel: invalid command")

// IsProjectName reports whether name is a Compose project name: lower-case
// letters, digits, dashes and underscores, starting with a letter or a
// digit, at most 63 characters.
func IsProjectName(name string) bool {
	return projectNamePattern.MatchString(name)
}

// CommandHeader is the header of a command stream.
//
// After the agent accepts the stream, Kaze sends the bytes of the files
// listed in Files, one after the other, in the order listed. The agent then
// sends output frames (see ReadOutput), ending with OutputExit.
type CommandHeader struct {
	Name CommandName `json:"name"`
	// Project is the Compose project the command is for.
	Project string `json:"project"`
	// Files lists the files that follow the header. compose_up,
	// compose_pull and compose_restart need the Compose file; the .env
	// file is optional, and leaving it out removes the one on the server.
	// compose_down takes none.
	Files []CommandFile `json:"files,omitempty"`
	// RemoveVolumes makes compose_down remove the project's volumes too.
	RemoveVolumes bool `json:"remove_volumes,omitempty"`
	// RemoveFiles makes compose_down delete the files Kaze wrote for the
	// project, after the project is down.
	RemoveFiles bool `json:"remove_files,omitempty"`
	// Logins are registry logins Docker may use to pull the project's
	// images. They are used for this one command and not kept.
	Logins []RegistryLogin `json:"logins,omitempty"`
}

// CommandFile is one file that follows a command header.
type CommandFile struct {
	// Name is FileCompose or FileEnv.
	Name string `json:"name"`
	// Size is the number of bytes that follow for the file.
	Size int64 `json:"size"`
}

// RegistryLogin is a login for a private image registry.
type RegistryLogin struct {
	// Host is the registry as it appears in image names, such as
	// ghcr.io or docker.io.
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"` // #nosec G117 -- sent to the agent on purpose, over the encrypted tunnel
}

// Validate checks that the header names a known command, a project name
// Compose accepts and the files that command needs. It returns an error
// wrapping ErrInvalidCommand that says what is wrong, in words for the
// user.
func (h CommandHeader) Validate() error {
	if !IsProjectName(h.Project) {
		return fmt.Errorf("%w: %q is not a valid Compose project name", ErrInvalidCommand, h.Project)
	}

	if len(h.Logins) > maxLogins {
		return fmt.Errorf("%w: too many registry logins", ErrInvalidCommand)
	}

	switch h.Name {
	case CommandComposeUp, CommandComposePull, CommandComposeRestart:
		return h.validateFiles()
	case CommandComposeDown:
		if len(h.Files) != 0 {
			return fmt.Errorf("%w: %s takes no files", ErrInvalidCommand, h.Name)
		}

		return nil
	default:
		return fmt.Errorf("%w: unknown command %q", ErrInvalidCommand, h.Name)
	}
}

func (h CommandHeader) validateFiles() error {
	seen := map[string]bool{}

	for _, file := range h.Files {
		if file.Name != FileCompose && file.Name != FileEnv {
			return fmt.Errorf("%w: %q is not a file a command may carry", ErrInvalidCommand, file.Name)
		}

		if seen[file.Name] {
			return fmt.Errorf("%w: %s is listed twice", ErrInvalidCommand, file.Name)
		}

		if file.Size < 0 || file.Size > MaxCommandFileBytes {
			return fmt.Errorf("%w: %s is larger than %d bytes", ErrInvalidCommand, file.Name, MaxCommandFileBytes)
		}

		seen[file.Name] = true
	}

	if !seen[FileCompose] {
		return fmt.Errorf("%w: %s needs the Compose file", ErrInvalidCommand, h.Name)
	}

	return nil
}

// OutputKind says what one output frame of a command stream carries. The
// values are part of the protocol and must not change.
type OutputKind byte

// The frames the agent sends on a command stream. Each is one byte of
// kind, four bytes of payload length and the payload, as terminal frames.
const (
	// OutputStdout carries what the command printed on standard output.
	OutputStdout OutputKind = 1
	// OutputStderr carries what it printed on standard error. Compose
	// prints its progress there.
	OutputStderr OutputKind = 2
	// OutputExit carries the exit code as four bytes. It is the last
	// frame.
	OutputExit OutputKind = 3
	// OutputInstalled says the files the command carried are written on
	// the server, and has no payload. An agent of ProtocolKeepsShells or
	// later sends it before Compose runs; when writing fails it sends the
	// exit frame without it.
	OutputInstalled OutputKind = 4
)

// Output is one decoded output frame.
type Output struct {
	Kind OutputKind
	// Data is set for OutputStdout and OutputStderr. It is only valid
	// until the next ReadOutput with the same buffer.
	Data []byte
	// Code is set for OutputExit.
	Code int32
}

// WriteOutput sends printed bytes as OutputStdout or OutputStderr frames,
// as more than one frame when there are many.
func WriteOutput(w io.Writer, kind OutputKind, data []byte) error {
	for len(data) > 0 {
		chunk := data[:min(len(data), maxFramePayload)]
		data = data[len(chunk):]

		if err := writeFrame(w, FrameKind(kind), chunk); err != nil {
			return err
		}
	}

	return nil
}

// WriteOutputExit sends the command's exit code. It is the last frame.
func WriteOutputExit(w io.Writer, code int32) error {
	payload := binary.BigEndian.AppendUint32(make([]byte, 0, exitPayloadBytes), uint32(code)) // #nosec G115 -- the bits are kept; ReadOutput turns them back

	return writeFrame(w, FrameKind(OutputExit), payload)
}

// WriteOutputInstalled says the command's files are written on the server.
func WriteOutputInstalled(w io.Writer) error {
	return writeFrame(w, FrameKind(OutputInstalled), nil)
}

// ReadOutput reads the next output frame. buffer is used for the payload
// when it is large enough.
//
// It returns io.EOF when the stream ended between two frames, and an error
// wrapping errProtocol for a frame that is not part of the protocol.
func ReadOutput(r io.Reader, buffer []byte) (Output, error) {
	kind, payload, err := readRawFrame(r, buffer)
	if err != nil {
		return Output{}, err
	}

	switch OutputKind(kind) {
	case OutputStdout, OutputStderr:
		return Output{Kind: OutputKind(kind), Data: payload}, nil
	case OutputExit:
		if len(payload) != exitPayloadBytes {
			return Output{}, fmt.Errorf("%w: exit frame has the wrong size", errProtocol)
		}

		return Output{Kind: OutputExit, Code: int32(binary.BigEndian.Uint32(payload))}, nil // #nosec G115 -- the bits WriteOutputExit sent
	case OutputInstalled:
		if len(payload) != 0 {
			return Output{}, fmt.Errorf("%w: installed frame has a payload", errProtocol)
		}

		return Output{Kind: OutputInstalled}, nil
	default:
		return Output{}, fmt.Errorf("%w: unknown output frame %d", errProtocol, kind)
	}
}
