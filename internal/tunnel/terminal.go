package tunnel

import (
	"encoding/binary"
	"fmt"
	"io"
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
	payload := binary.BigEndian.AppendUint32(make([]byte, 0, exitPayloadBytes), uint32(code)) // #nosec G115 -- the bits are kept; ReadFrame turns them back

	return writeFrame(w, FrameExit, payload)
}

// WriteIdleWarning says the shell is ended in seconds unless something
// happens in it.
func WriteIdleWarning(w io.Writer, seconds uint32) error {
	return writeFrame(w, FrameIdleWarning, binary.BigEndian.AppendUint32(make([]byte, 0, warningPayloadBytes), seconds))
}

// WriteClosed says why the stream ends. It is the last frame of a stream.
func WriteClosed(w io.Writer, reason ClosedReason) error {
	return writeFrame(w, FrameClosed, []byte{byte(reason)})
}

func writeFrame(w io.Writer, kind FrameKind, payload []byte) error {
	message := make([]byte, 0, typeBytes+lengthBytes+len(payload))
	message = append(message, byte(kind))
	message = binary.BigEndian.AppendUint32(message, uint32(len(payload))) // #nosec G115 -- callers send at most maxFramePayload
	message = append(message, payload...)

	// One write, so a frame is never split by another writer.
	if _, err := w.Write(message); err != nil {
		return fmt.Errorf("writing frame: %w", err)
	}

	return nil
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

	switch kind {
	case FrameData:
		return Frame{Kind: FrameData, Data: payload}, nil
	case FrameResize:
		if len(payload) != resizePayloadBytes {
			return Frame{}, fmt.Errorf("%w: resize frame has the wrong size", errProtocol)
		}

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
		if len(payload) != exitPayloadBytes {
			return Frame{}, fmt.Errorf("%w: exit frame has the wrong size", errProtocol)
		}

		return Frame{Kind: FrameExit, Code: int32(binary.BigEndian.Uint32(payload))}, nil // #nosec G115 -- the bits WriteExit sent
	case FrameIdleWarning:
		if len(payload) != warningPayloadBytes {
			return Frame{}, fmt.Errorf("%w: idle warning frame has the wrong size", errProtocol)
		}

		return Frame{Kind: FrameIdleWarning, Seconds: binary.BigEndian.Uint32(payload)}, nil
	case FrameClosed:
		if len(payload) != closedPayloadBytes {
			return Frame{}, fmt.Errorf("%w: closed frame has the wrong size", errProtocol)
		}

		return Frame{Kind: FrameClosed, Reason: ClosedReason(payload[0])}, nil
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

	if uint32(cap(buffer)) < length { // #nosec G115 -- a capacity is never negative
		buffer = make([]byte, length)
	}

	payload = buffer[:length]
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, fmt.Errorf("reading frame: %w", err)
	}

	return fixed[0], payload, nil
}
