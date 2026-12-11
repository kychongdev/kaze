package tunnel

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/kychongdev/kaze/internal/clamp"
)

// MaxTerminalSide is the largest number of columns or rows a terminal may
// have.
const MaxTerminalSide = 1000

// maxFramePayload caps the payload of one terminal frame. Longer data is
// sent as several frames.
const maxFramePayload = 32 << 10

// Sizes of the fixed payloads.
const (
	resizePayloadBytes  = 4
	exitPayloadBytes    = 4
	warningPayloadBytes = 4
	closedPayloadBytes  = 1
	sideBytes           = 2
)

// TerminalHeader is the header of a terminal stream: the size of the
// terminal the user sees when the shell starts.
type TerminalHeader struct {
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// IsValid reports whether both sides are between 1 and MaxTerminalSide.
func (h TerminalHeader) IsValid() bool {
	return isTerminalSide(h.Cols) && isTerminalSide(h.Rows)
}

func isTerminalSide(side uint16) bool {
	return side >= 1 && side <= MaxTerminalSide
}

// FrameKind says what one frame of a terminal stream carries. The values
// are part of the protocol and must not change.
type FrameKind byte

// The frames of a terminal stream. Each is one byte of kind, four bytes of
// payload length and the payload.
const (
	// FrameData carries terminal bytes: what the user typed, towards the
	// server, and what the shell printed, towards Kaze.
	FrameData FrameKind = 1
	// FrameResize tells the server the terminal's new size: columns and
	// rows as two bytes each. Only Kaze sends it.
	FrameResize FrameKind = 2
	// FrameExit says the shell has ended and carries its exit code as four
	// bytes. Only the agent sends it, as the last frame.
	FrameExit FrameKind = 3
	// FrameIdleWarning says the shell is ended soon for lack of activity,
	// and carries the seconds left as four bytes. Only the agent sends it,
	// on shell streams.
	FrameIdleWarning FrameKind = 4
	// FrameClosed says the stream ends without the shell having exited by
	// itself, and carries a ClosedReason as one byte. Only the agent sends
	// it, as the last frame of a shell stream.
	FrameClosed FrameKind = 5
	// FrameReplayed says that everything before it was output the agent
	// had kept, and that what follows is printed now. It carries nothing.
	// Only the agent sends it, once on every shell stream that opens or
	// attaches to a shell. What a terminal answers to the kept output is
	// not for the shell: the programs that asked got their answers long
	// ago.
	FrameReplayed FrameKind = 6
)

// ClosedReason says why a shell stream ended without an exit code. The
// values are part of the protocol and must not change.
type ClosedReason byte

// The reasons a shell stream ends without an exit code.
const (
	// ClosedIdle means the shell was ended because nothing happened in it
	// for the time Kaze gave.
	ClosedIdle ClosedReason = 1
	// ClosedEnded means the shell was ended on request: closed from
	// another window, by an administrator, or when its owner lost the
	// right to have it.
	ClosedEnded ClosedReason = 2
	// ClosedTakenOver means another stream attached to the shell. The
	// shell goes on there.
	ClosedTakenOver ClosedReason = 3
	// ClosedAgentStopping means the agent is stopping, which ends every
	// shell it keeps.
	ClosedAgentStopping ClosedReason = 4
)

// Frame is one decoded frame of a terminal stream. Which fields are set
// depends on Kind.
type Frame struct {
	Kind FrameKind
	// Data is set for FrameData. It is only valid until the next ReadFrame
	// with the same buffer.
	Data []byte
	// Cols and Rows are set for FrameResize.
	Cols uint16
	Rows uint16
	// Code is set for FrameExit.
	Code int32
	// Seconds is set for FrameIdleWarning.
	Seconds uint32
	// Reason is set for FrameClosed.
	Reason ClosedReason
}

// WriteData sends terminal bytes, as more than one frame when there are
// many. Each frame is one Write, so frames of two writers never mix as long
// as each writer's calls are not concurrent with another's on the same w.
func WriteData(w io.Writer, data []byte) error {
	for len(data) > 0 {
		chunk := data[:min(len(data), maxFramePayload)]
		data = data[len(chunk):]

		if err := writeFrame(w, FrameData, chunk); err != nil {
			return err
		}
	}

	return nil
}

// WriteResize sends the terminal's new size.
func WriteResize(w io.Writer, cols, rows uint16) error {
	payload := make([]byte, 0, resizePayloadBytes)
	payload = binary.BigEndian.AppendUint16(payload, cols)
	payload = binary.BigEndian.AppendUint16(payload, rows)

	return writeFrame(w, FrameResize, payload)
}

// WriteExit sends the shell's exit code. It is the last frame of a stream.
func WriteExit(w io.Writer, code int32) error {
	return writeFrame(w, FrameExit, appendCode(code))
}

// appendCode encodes an exit code in 4 bytes, big-endian, negative codes
// in two's complement.
func appendCode(code int32) []byte {
	payload, err := binary.Append(make([]byte, 0, exitPayloadBytes), binary.BigEndian, code)
	if err != nil {
		// An int32 always encodes.
		panic(err)
	}

	return payload
}

// readCode decodes what appendCode encoded.
func readCode(payload []byte) int32 {
	return int32(payload[0])<<24 | int32(payload[1])<<16 | int32(payload[2])<<8 | int32(payload[3])
}

// WriteIdleWarning says the shell is ended in seconds unless something
// happens in it.
func WriteIdleWarning(w io.Writer, seconds uint32) error {
	return writeFrame(w, FrameIdleWarning, binary.BigEndian.AppendUint32(make([]byte, 0, warningPayloadBytes), seconds))
}

// WriteReplayed says that the kept output has been sent.
func WriteReplayed(w io.Writer) error {
	return writeFrame(w, FrameReplayed, nil)
}

// WriteClosed says why the stream ends. It is the last frame of a stream.
func WriteClosed(w io.Writer, reason ClosedReason) error {
	return writeFrame(w, FrameClosed, []byte{byte(reason)})
}

func writeFrame(w io.Writer, kind FrameKind, payload []byte) error {
	message := make([]byte, 0, typeBytes+lengthBytes+len(payload))
	message = append(message, byte(kind))
	message = binary.BigEndian.AppendUint32(message, clamp.Uint32(int64(len(payload))))
	message = append(message, payload...)

	// One write, so a frame is never split by another writer.
	if _, err := w.Write(message); err != nil {
		return fmt.Errorf("writing frame: %w", err)
	}

	return nil
}

// fixedFrames holds, for every frame whose payload has one size, that size
// and what the frame is called in an error.
var fixedFrames = map[FrameKind]struct {
	name  string
	bytes int
}{
	FrameResize:      {name: "resize", bytes: resizePayloadBytes},
	FrameExit:        {name: "exit", bytes: exitPayloadBytes},
	FrameIdleWarning: {name: "idle warning", bytes: warningPayloadBytes},
	FrameClosed:      {name: "closed", bytes: closedPayloadBytes},
	FrameReplayed:    {name: "replayed", bytes: 0},
}

// ReadFrame reads the next frame. buffer is used for the payload when it is
// large enough, so a caller that reads in a loop can reuse one buffer.
//
// It returns io.EOF when the stream ended between two frames, and an error
// wrapping errProtocol for a frame that is not part of the protocol.
func ReadFrame(r io.Reader, buffer []byte) (Frame, error) {
	raw, payload, err := readRawFrame(r, buffer)
	if err != nil {
		return Frame{}, err
	}

	kind := FrameKind(raw)

	if fixed, isFixed := fixedFrames[kind]; isFixed && len(payload) != fixed.bytes {
		return Frame{}, fmt.Errorf("%w: %s frame has the wrong size", errProtocol, fixed.name)
	}

	switch kind {
	case FrameData:
		return Frame{Kind: FrameData, Data: payload}, nil
	case FrameResize:
		frame := Frame{
			Kind: FrameResize,
			Cols: binary.BigEndian.Uint16(payload),
			Rows: binary.BigEndian.Uint16(payload[sideBytes:]),
		}
		if !isTerminalSide(frame.Cols) || !isTerminalSide(frame.Rows) {
			return Frame{}, fmt.Errorf("%w: terminal size out of range", errProtocol)
		}

		return frame, nil
	case FrameExit:
		return Frame{Kind: FrameExit, Code: readCode(payload)}, nil
	case FrameIdleWarning:
		return Frame{Kind: FrameIdleWarning, Seconds: binary.BigEndian.Uint32(payload)}, nil
	case FrameClosed:
		return Frame{Kind: FrameClosed, Reason: ClosedReason(payload[0])}, nil
	case FrameReplayed:
		return Frame{Kind: FrameReplayed}, nil
	default:
		return Frame{}, fmt.Errorf("%w: unknown terminal frame %d", errProtocol, raw)
	}
}

// readRawFrame reads one frame of kind, length and payload, the format of
// terminal and command streams. buffer is used for the payload when it is
// large enough.
func readRawFrame(r io.Reader, buffer []byte) (kind byte, payload []byte, err error) {
	var fixed [typeBytes + lengthBytes]byte

	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		// ReadFull returns io.EOF itself, unwrapped, only when nothing was
		// read: the stream ended between two frames.
		if err == io.EOF {
			return 0, nil, io.EOF
		}

		return 0, nil, fmt.Errorf("reading frame: %w", err)
	}

	length := binary.BigEndian.Uint32(fixed[typeBytes:])
	if length > maxFramePayload {
		return 0, nil, fmt.Errorf("%w: frame is too large", errProtocol)
	}

	if uint64(cap(buffer)) < uint64(length) {
		buffer = make([]byte, length)
	}

	payload = buffer[:length]
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, fmt.Errorf("reading frame: %w", err)
	}

	return fixed[0], payload, nil
}
