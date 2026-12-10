package tunnel

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
	"unicode/utf8"
)

// StreamType says what a stream is for. The values are part of the protocol
// and must not change.
type StreamType byte

// The stream types.
const (
	// StreamDocker pipes bytes to and from the Docker socket of the server.
	StreamDocker StreamType = 1
	// StreamTerminal runs a shell on the server.
	StreamTerminal StreamType = 2
	// StreamTCP connects to a port of a container on the server.
	StreamTCP StreamType = 3
	// StreamCommand runs one Docker CLI command from a fixed list.
	StreamCommand StreamType = 4
	// StreamMetrics carries host samples from the agent to Kaze.
	StreamMetrics StreamType = 5
	// StreamUpgrade asks the agent to replace itself with another version.
	StreamUpgrade StreamType = 6
	// StreamShell works with a shell the agent keeps running when nobody
	// is attached: it opens, attaches to, ends or lists them. Since
	// ProtocolKeepsShells.
	StreamShell StreamType = 7
	// StreamReboot asks the agent to reboot its server. Since
	// ProtocolReboots.
	StreamReboot StreamType = 8
	// StreamBackup copies Docker volumes to storage. Since ProtocolBackups.
	StreamBackup StreamType = 9
	// StreamRestore copies a backup from storage into a Docker volume.
	// Since ProtocolBackups.
	StreamRestore StreamType = 10
)

const (
	// maxHeaderBytes caps the JSON header of a stream.
	maxHeaderBytes = 64 << 10
	// maxReasonBytes caps the explanation sent with a refusal.
	maxReasonBytes = 1024

	replyAccepted byte = 0
	replyRefused  byte = 1

	typeBytes   = 1
	lengthBytes = 4
)

// errProtocol is returned when the other side sends something that is not
// the tunnel protocol.
var errProtocol = errors.New("tunnel: protocol error")

// String returns the name of the type as used in logs and messages.
func (t StreamType) String() string {
	switch t {
	case StreamDocker:
		return "docker"
	case StreamTerminal:
		return "terminal"
	case StreamTCP:
		return "tcp"
	case StreamCommand:
		return "command"
	case StreamMetrics:
		return "metrics"
	case StreamUpgrade:
		return "upgrade"
	case StreamShell:
		return "shell"
	case StreamReboot:
		return "reboot"
	case StreamBackup:
		return "backup"
	case StreamRestore:
		return "restore"
	default:
		return fmt.Sprintf("unknown(%d)", byte(t))
	}
}

// Incoming is a stream the other side opened and that has not been answered
// yet.
type Incoming struct {
	// Type is what the stream is for.
	Type StreamType
	// Header is the JSON the opener sent; empty when it sent none.
	Header json.RawMessage

	conn net.Conn
}

// Accept tells the opener that the stream will be served and returns the
// connection to serve it on.
func (i *Incoming) Accept() (net.Conn, error) {
	if err := i.reply([]byte{replyAccepted}); err != nil {
		return nil, err
	}

	return i.conn, nil
}

// Refuse tells the opener why the stream will not be served. The opener
// shows reason to its caller, so it must not hold secrets.
func (i *Incoming) Refuse(reason string) error {
	if len(reason) > maxReasonBytes {
		reason = reason[:maxReasonBytes]
		// Cutting may split a character; drop the broken tail.
		for !utf8.ValidString(reason) {
			reason = reason[:len(reason)-1]
		}
	}

	message := make([]byte, 0, typeBytes+lengthBytes+len(reason))
	message = append(message, replyRefused)
	message = binary.BigEndian.AppendUint32(message, uint32(len(reason))) // #nosec G115 -- capped at maxReasonBytes above
	message = append(message, reason...)

	return i.reply(message)
}

func (i *Incoming) reply(message []byte) error {
	if err := i.conn.SetWriteDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return fmt.Errorf("setting reply deadline: %w", err)
	}

	if _, err := i.conn.Write(message); err != nil {
		return fmt.Errorf("answering stream: %w", err)
	}

	if err := i.conn.SetWriteDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clearing reply deadline: %w", err)
	}

	return nil
}

// writePreamble sends what every stream starts with: one byte for the type,
// the length of the header as four bytes, and the header as JSON.
func writePreamble(w io.Writer, kind StreamType, header any) error {
	var encoded []byte

	if header != nil {
		var err error

		encoded, err = json.Marshal(header)
		if err != nil {
			return fmt.Errorf("encoding stream header: %w", err)
		}
	}

	if len(encoded) > maxHeaderBytes {
		return fmt.Errorf("%w: stream header is too large", errProtocol)
	}

	message := make([]byte, 0, typeBytes+lengthBytes+len(encoded))
	message = append(message, byte(kind))
	message = binary.BigEndian.AppendUint32(message, uint32(len(encoded))) // #nosec G115 -- capped at maxHeaderBytes above
	message = append(message, encoded...)

	// One write, so the preamble is never split by another writer.
	if _, err := w.Write(message); err != nil {
		return fmt.Errorf("writing stream preamble: %w", err)
	}

	return nil
}

// readPreamble reads what writePreamble sent.
func readPreamble(r io.Reader) (StreamType, json.RawMessage, error) {
	var fixed [typeBytes + lengthBytes]byte

	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return 0, nil, fmt.Errorf("reading stream preamble: %w", err)
	}

	length := binary.BigEndian.Uint32(fixed[typeBytes:])
	if length > maxHeaderBytes {
		return 0, nil, fmt.Errorf("%w: stream header is too large", errProtocol)
	}

	if length == 0 {
		return StreamType(fixed[0]), nil, nil
	}

	header := make([]byte, length)
	if _, err := io.ReadFull(r, header); err != nil {
		return 0, nil, fmt.Errorf("reading stream header: %w", err)
	}

	if !json.Valid(header) {
		return 0, nil, fmt.Errorf("%w: stream header is not json", errProtocol)
	}

	return StreamType(fixed[0]), header, nil
}

// readIncoming reads the preamble of a stream the other side opened.
func readIncoming(conn net.Conn) (*Incoming, error) {
	if err := conn.SetReadDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return nil, fmt.Errorf("setting preamble deadline: %w", err)
	}

	kind, header, err := readPreamble(conn)
	if err != nil {
		return nil, err
	}

	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return nil, fmt.Errorf("clearing preamble deadline: %w", err)
	}

	return &Incoming{Type: kind, Header: header, conn: conn}, nil
}

// readReply reads the answer to a preamble: one byte, and for a refusal the
// reason as four bytes of length and text.
func readReply(r io.Reader) error {
	var status [1]byte

	if _, err := io.ReadFull(r, status[:]); err != nil {
		return fmt.Errorf("reading stream reply: %w", err)
	}

	switch status[0] {
	case replyAccepted:
		return nil
	case replyRefused:
	default:
		return fmt.Errorf("%w: unknown stream reply %d", errProtocol, status[0])
	}

	var size [lengthBytes]byte

	if _, err := io.ReadFull(r, size[:]); err != nil {
		return fmt.Errorf("reading refusal: %w", err)
	}

	length := binary.BigEndian.Uint32(size[:])
	if length > maxReasonBytes {
		return fmt.Errorf("%w: refusal is too long", errProtocol)
	}

	reason := make([]byte, length)
	if _, err := io.ReadFull(r, reason); err != nil {
		return fmt.Errorf("reading refusal: %w", err)
	}

	return &RefusedError{Reason: string(reason)}
}
