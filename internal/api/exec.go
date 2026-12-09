package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/terminal"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// defaultShell is run when the request names no command.
	defaultShell = "/bin/sh"

	defaultTerminalCols = 80
	defaultTerminalRows = 24
	// maxTerminalSide is the largest number of columns or rows accepted.
	maxTerminalSide = 1000

	// execReadLimit is the largest message a client may send. What a person
	// types or pastes is far smaller.
	execReadLimit = 64 * 1024
	// execOutputChunk is how much terminal output goes into one message.
	execOutputChunk = 32 * 1024
	// execWriteTimeout is how long one message to the client may take. A
	// client that stopped reading must not hold the session open forever.
	execWriteTimeout = 30 * time.Second
	// execPingInterval is how often the connection is checked, so a client
	// that vanished without closing is noticed.
	execPingInterval = 30 * time.Second
)

// Types of the JSON text messages of the exec protocol.
const (
	execMessageResize = "resize"
	execMessageExit   = "exit"
	// execMessageIdle is sent before the server closes a terminal that saw
	// no activity for too long.
	execMessageIdle = "idle"
	// execMessageIdleWarning is sent a while before that, with the seconds
	// left. Any key, or any output, keeps the terminal open.
	execMessageIdleWarning = "idle_warning"
	// execMessageOpened is the first message: the shell's ID, and whether
	// the agent keeps it when the WebSocket ends.
	execMessageOpened = "opened"
	// execMessageEnded is sent when a kept shell was ended from elsewhere.
	execMessageEnded = "ended"
	// execMessageTakenOver is sent when a kept shell was opened in another
	// window. It goes on there.
	execMessageTakenOver = "taken_over"
	// execMessageReplayed is sent once on a kept shell: the output before
	// it was kept by the agent, what follows is printed now. What the
	// client's terminal answers to the output before it is not for the
	// shell.
	execMessageReplayed = "replayed"
	// execMessageExpired is sent before the server closes a terminal that
	// was open for terminal.MaxAge, busy or not.
	execMessageExpired = "expired"
)

// auditKindTerminal is the audit target kind of a kept shell.
const auditKindTerminal = "terminal"

// recordTimeout bounds writing down that a terminal session ended, which
// happens after its request is over.
const recordTimeout = 10 * time.Second

// shell is a running shell with a terminal: one inside a container, or one
// on a server itself. Read gives what it prints, Write sends what the user
// types.
type shell interface {
	io.ReadWriteCloser
	// Resize tells the shell its terminal has a new size.
	Resize(ctx context.Context, cols, rows uint) error
	// ExitCode returns the exit code once Read has returned io.EOF.
	ExitCode(ctx context.Context) (int, error)
}

// execMessage is a JSON text message of the exec protocol. Terminal bytes
// travel as binary messages; text messages are for everything else.
type execMessage struct {
	Type string `json:"type"`
	// Cols and Rows are set in a resize message, from the client.
	Cols uint `json:"cols,omitempty"`
	Rows uint `json:"rows,omitempty"`
	// Code is the command's exit code in an exit message, from the server.
	Code *int `json:"code,omitempty"`
	// Seconds is how long until an idle terminal closes, in an idle_warning
	// message, from the server.
	Seconds int `json:"seconds,omitempty"`
	// ID and Kept are set in the opened message, from the server.
	ID   string `json:"id,omitempty"`
	Kept *bool  `json:"kept,omitempty"`
	// ExpiresAt is set in the opened message of a kept shell: when it is
	// ended however busy it is.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// keptShell is a shell its agent may keep: the agent then does the idle
// timing, says when the shell was ended from elsewhere, and says where the
// output it kept ends.
type keptShell interface {
	shell
	// IsKept reports whether the agent keeps this one.
	IsKept() bool
	OnIdleWarning(warn func(seconds int))
	OnReplayed(replayed func())
	// HasExpired reports whether it was open as long as it may be.
	HasExpired() bool
}

// execResponse is the response of the exec operation: it turns the request
// into a WebSocket and runs the terminal over it.
type execResponse struct {
	serve func(w http.ResponseWriter) error
}

// VisitExecContainerResponse implements the generated response type.
func (r execResponse) VisitExecContainerResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// ExecContainer opens a terminal inside a container over a WebSocket.
//
// The audit entry is written once it is known whether the terminal opened,
// not when it closes: a session can stay open for hours, and the log must
// show it while it is running.
func (s *Server) ExecContainer(
	ctx context.Context,
	request openapi.ExecContainerRequestObject,
) (openapi.ExecContainerResponseObject, error) {
	server := serverFrom(ctx)
	httpRequest := stateFrom(ctx).request

	params := docker.ExecParams{
		Command: strings.Fields(valueOr(request.Params.Command, defaultShell)),
		User:    valueOr(request.Params.User, ""),
		Cols:    toTerminalSide(valueOr(request.Params.Cols, defaultTerminalCols)),
		Rows:    toTerminalSide(valueOr(request.Params.Rows, defaultTerminalRows)),
	}

	auditObject(ctx, auditKindContainer, request.Cid)
	auditDetail(ctx, "command", strings.Join(params.Command, " "))

	if params.User != "" {
		auditDetail(ctx, "user", params.User)
	}

	if err := checkUpgrade(httpRequest); err != nil {
		return nil, err
	}

	finishAudit := s.deferAudit(ctx)
	record := terminal.Record{
		ServerID:    server.ID,
		ServerName:  server.Name,
		Kind:        terminal.KindExec,
		ContainerID: request.Cid,
	}

	return execResponse{serve: func(w http.ResponseWriter) error {
		if s.terminal.KeepsShells(server.ID) {
			// The agent's refusal would be a sentence; a container that
			// is not there is answered with 404, as without the agent.
			if _, err := s.docker.InspectContainer(ctx, server.ID, request.Cid, false); err != nil {
				finishAudit(err)

				return err
			}

			return s.openKeptShell(ctx, w, terminal.OpenParams{
				Record:       record,
				Cols:         params.Cols,
				Rows:         params.Rows,
				DetachedIdle: idleMinutes(request.Params.IdleMinutes),
				Command:      params.Command,
				User:         params.User,
			}, finishAudit)
		}

		session, err := s.docker.Exec(ctx, server.ID, request.Cid, params)
		if err != nil {
			finishAudit(err)

			return err
		}

		return s.serveShell(ctx, w, session, record, finishAudit)
	}}, nil
}

// serveShell turns the request into a WebSocket and runs the shell over it
// until one of them ends. It owns session from here on.
//
// The audit entry is finished as soon as it is known whether the terminal
// opened. That it was open, and until when, is in the terminal sessions.
func (s *Server) serveShell(
	ctx context.Context,
	w http.ResponseWriter,
	session shell,
	record terminal.Record,
	finishAudit func(error),
) error {
	httpRequest := stateFrom(ctx).request

	user, _ := currentUser(ctx)
	record.UserID = user.ID
	record.UserEmail = user.Email
	record.ClientIP = clientIP(ctx)

	// security: a shell nobody can be shown to have had is not opened.
	recordID, err := s.terminal.Begin(ctx, record)
	if err != nil {
		s.closeShell(ctx, session)
		finishAudit(err)

		return err
	}

	defer s.endRecord(ctx, recordID)

	// The server's read and write timeouts are meant for short requests.
	// They stay on the connection after it becomes a WebSocket and would
	// cut the terminal off, so they are cleared first.
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Time{})
	_ = controller.SetWriteDeadline(time.Time{})

	conn, err := websocket.Accept(w, httpRequest, nil)
	if err != nil {
		// Accept has already answered the client.
		s.logger.DebugContext(ctx, "websocket upgrade failed", "error", err)
		s.closeShell(ctx, session)
		finishAudit(errUpgradeFailed)

		return nil
	}

	finishAudit(nil)

	if !sendControl(ctx, conn, execMessage{Type: execMessageOpened, ID: recordID.String(), Kept: new(false)}) {
		s.closeShell(ctx, session)

		_ = conn.CloseNow()

		return nil
	}

	s.runTerminal(ctx, conn, session)

	return nil
}

// serveKeptShell turns the request into a WebSocket and runs a kept shell
// over it until one of them ends. Its record was begun when it opened.
// When the WebSocket ends the agent keeps the shell; when the shell is
// over, its record is ended.
func (s *Server) serveKeptShell(
	ctx context.Context,
	w http.ResponseWriter,
	session *terminal.Session,
	finishAudit func(error),
) error {
	httpRequest := stateFrom(ctx).request

	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Time{})
	_ = controller.SetWriteDeadline(time.Time{})

	conn, err := websocket.Accept(w, httpRequest, nil)
	if err != nil {
		// Accept has already answered the client. The shell is kept.
		s.logger.DebugContext(ctx, "websocket upgrade failed", "error", err)
		s.closeShell(ctx, session)
		finishAudit(errUpgradeFailed)

		return nil
	}

	finishAudit(nil)

	opened := execMessage{
		Type: execMessageOpened, ID: session.ID().String(), Kept: new(true), ExpiresAt: new(session.ExpiresAt().UTC()),
	}

	if sendControl(ctx, conn, opened) {
		s.runTerminal(ctx, conn, session)
	} else {
		s.closeShell(ctx, session)

		_ = conn.CloseNow()
	}

	if session.HasEnded() {
		s.endRecord(ctx, session.ID())
	}

	return nil
}

// endRecord writes down that a terminal session is over. The request is
// finished by then, so it does not use the request's cancellation.
func (s *Server) endRecord(ctx context.Context, recordID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	if err := s.terminal.End(ctx, recordID); err != nil {
		s.logger.ErrorContext(ctx, "ending terminal session record", "error", err)
	}
}

// errUpgradeFailed is what the audit log records when the terminal never
// opened because the WebSocket handshake failed.
var errUpgradeFailed = newProblem(http.StatusBadRequest, "The WebSocket connection could not be opened.")

// checkUpgrade refuses requests that cannot become the dashboard's own
// WebSocket, before anything is started in the container.
//
// The session cookie is SameSite=Strict, so another site cannot make the
// browser send it. The Origin check is a second lock on the same door.
func checkUpgrade(r *http.Request) error {
	if r == nil || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return newProblem(http.StatusUpgradeRequired, "This endpoint needs a WebSocket connection.")
	}

	// Browsers always send Origin with a WebSocket request. Other clients,
	// which cannot be tricked by a web page, may leave it out.
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil
	}

	parsed, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(parsed.Host, r.Host) {
		return newProblem(http.StatusForbidden, "WebSocket connections from other sites are not allowed.")
	}

	return nil
}

// runTerminal copies bytes between the WebSocket and the command until one
// of them ends, then closes both.
func (s *Server) runTerminal(ctx context.Context, conn *websocket.Conn, session shell) {
	// The request context no longer ends when the client goes away once the
	// connection is a WebSocket; reading from the connection notices instead.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	conn.SetReadLimit(execReadLimit)

	// Typing and output both count as activity, so a long build that
	// prints as it goes is not cut off. Each only marks it; the watch does
	// the timing.
	activity := make(chan struct{}, 1)
	touch := func() {
		select {
		case activity <- struct{}{}:
		default:
		}
	}

	var pumps sync.WaitGroup

	// A host terminal of an agent that keeps no shells is the same type,
	// and is timed here like a container's.
	kept, isKept := session.(keptShell)
	if isKept && kept.IsKept() {
		// Both are set before the output pump reads, which is what calls
		// them. The agent times a kept shell, attached or not, and warns.
		kept.OnIdleWarning(func(seconds int) {
			sendControl(ctx, conn, execMessage{Type: execMessageIdleWarning, Seconds: seconds})
		})
		kept.OnReplayed(func() {
			sendControl(ctx, conn, execMessage{Type: execMessageReplayed})
		})
	} else {
		pumps.Go(func() {
			s.watchIdle(ctx, conn, activity)
		})
	}

	pumps.Go(func() {
		defer cancel()

		s.pumpOutput(ctx, conn, session, touch)
	})
	pumps.Go(func() {
		defer cancel()

		keepAlive(ctx, conn)
	})

	pumpInput(ctx, conn, session, touch)
	cancel()
	// Closing the session is what makes the output pump's read return.
	s.closeShell(ctx, session)
	pumps.Wait()

	// The connection is closed by now in every normal case; this frees it
	// in the others. Its error would only say that it was closed already.
	_ = conn.CloseNow()
}

// watchIdle closes the terminal once nothing happened in it for
// terminalIdle. A while before, it warns the user; any activity starts the
// wait over.
//
// It also closes it once it was open for terminal.MaxAge, busy or not; the
// agent keeps no shell then, so its shell ends with the connection.
func (s *Server) watchIdle(ctx context.Context, conn *websocket.Conn, activity <-chan struct{}) {
	warning := terminal.IdleWarning(s.terminalIdle)

	timer := time.NewTimer(s.terminalIdle - warning)
	defer timer.Stop()

	expiry := time.NewTimer(s.terminal.MaxAge())
	defer expiry.Stop()

	hasWarned := false

	for {
		select {
		case <-ctx.Done():
			return
		case <-expiry.C:
			if sendControl(ctx, conn, execMessage{Type: execMessageExpired}) {
				// A close error means the client was already gone.
				_ = conn.Close(websocket.StatusNormalClosure, execMessageExpired)
			}

			return
		case <-activity:
			hasWarned = false

			timer.Reset(s.terminalIdle - warning)
		case <-timer.C:
			if hasWarned {
				closeIdle(ctx, conn)

				return
			}

			hasWarned = true

			sendControl(ctx, conn, execMessage{Type: execMessageIdleWarning, Seconds: int(warning.Round(time.Second).Seconds())})
			timer.Reset(warning)
		}
	}
}

// pumpOutput sends what the command prints to the client, and calls
// onOutput for each piece. When the command ends it sends the exit code and
// closes the WebSocket.
func (s *Server) pumpOutput(ctx context.Context, conn *websocket.Conn, session shell, onOutput func()) {
	buffer := make([]byte, execOutputChunk)

	for {
		count, err := session.Read(buffer)
		if count > 0 {
			onOutput()

			if writeErr := writeMessage(ctx, conn, websocket.MessageBinary, buffer[:count]); writeErr != nil {
				return
			}
		}

		if err == nil {
			continue
		}

		// Any other error means the session was closed from our side,
		// because the client left.
		if errors.Is(err, io.EOF) {
			s.sendExit(ctx, conn, session)
		}

		if closed, isClosed := errors.AsType[*terminal.ClosedError](err); isClosed {
			kept, isKept := session.(keptShell)
			sendClosed(ctx, conn, closed.Reason, isKept && kept.HasExpired())
		}

		return
	}
}

// sendExit tells the client how the command ended and closes the WebSocket.
func (s *Server) sendExit(ctx context.Context, conn *websocket.Conn, session shell) {
	message := execMessage{Type: execMessageExit}

	code, err := session.ExitCode(ctx)
	if err != nil {
		s.logger.DebugContext(ctx, "reading exec exit code", "error", err)
	} else {
		message.Code = &code
	}

	body, err := json.Marshal(message)
	if err != nil {
		s.logger.ErrorContext(ctx, "encoding exec exit message", "error", err)

		return
	}

	if err := writeMessage(ctx, conn, websocket.MessageText, body); err != nil {
		return
	}

	// A close error means the client was already gone.
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

// pumpInput sends what the client types to the command, and applies its
// resize messages. onInput is called for every message. It returns when the client closes the connection, the
// context ends, or the client sends something that is not in the protocol.
func pumpInput(ctx context.Context, conn *websocket.Conn, session shell, onInput func()) {
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return
		}

		onInput()

		if kind == websocket.MessageBinary {
			if _, err := session.Write(data); err != nil {
				return
			}

			continue
		}

		if !applyControl(ctx, session, data) {
			// A close error means the client was already gone.
			_ = conn.Close(websocket.StatusUnsupportedData, "unknown message")

			return
		}
	}
}

// applyControl handles a text message from the client. It reports false for
// a message that is not a valid part of the protocol.
func applyControl(ctx context.Context, session shell, data []byte) bool {
	var message execMessage
	if err := json.Unmarshal(data, &message); err != nil {
		return false
	}

	if message.Type != execMessageResize {
		return false
	}

	isValidSize := message.Cols >= 1 && message.Cols <= maxTerminalSide &&
		message.Rows >= 1 && message.Rows <= maxTerminalSide
	if !isValidSize {
		return false
	}

	// A resize can fail when the command has just ended. The terminal keeps
	// its old size then, which harms nothing.
	_ = session.Resize(ctx, message.Cols, message.Rows)

	return true
}

// sendClosed tells the client why the agent closed a kept shell's stream,
// and closes the WebSocket.
//
// A shell ended from elsewhere that hasExpired was ended for its age.
func sendClosed(ctx context.Context, conn *websocket.Conn, reason tunnel.ClosedReason, hasExpired bool) {
	message := execMessageEnded

	switch reason {
	case tunnel.ClosedIdle:
		closeIdle(ctx, conn)

		return
	case tunnel.ClosedTakenOver:
		message = execMessageTakenOver
	case tunnel.ClosedEnded:
		if hasExpired {
			message = execMessageExpired
		}
	case tunnel.ClosedAgentStopping:
	}

	if !sendControl(ctx, conn, execMessage{Type: message}) {
		return
	}

	// A close error means the client was already gone.
	_ = conn.Close(websocket.StatusNormalClosure, message)
}

// closeIdle tells the client that the terminal is closed because nothing
// happened in it for too long, and closes the WebSocket.
func closeIdle(ctx context.Context, conn *websocket.Conn) {
	if !sendControl(ctx, conn, execMessage{Type: execMessageIdle}) {
		return
	}

	// A close error means the client was already gone.
	_ = conn.Close(websocket.StatusNormalClosure, "idle")
}

// sendControl sends a text message of the protocol. It reports whether the
// client got it; a client that did not is gone.
func sendControl(ctx context.Context, conn *websocket.Conn, message execMessage) bool {
	body, err := json.Marshal(message)
	if err != nil {
		return false
	}

	return writeMessage(ctx, conn, websocket.MessageText, body) == nil
}

// keepAlive pings the client until the context ends or a ping fails.
func keepAlive(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(execPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, execWriteTimeout)
			err := conn.Ping(pingCtx)

			cancel()

			if err != nil {
				return
			}
		}
	}
}

func writeMessage(ctx context.Context, conn *websocket.Conn, kind websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, execWriteTimeout)
	defer cancel()

	// Callers only need to know that it failed, so the error is not wrapped.
	return conn.Write(ctx, kind, data)
}

func (s *Server) closeShell(ctx context.Context, session shell) {
	if err := session.Close(); err != nil {
		s.logger.DebugContext(ctx, "closing terminal session", "error", err)
	}
}

// toTerminalSide converts a column or row count from a request. The OpenAPI
// spec already limits it to 1..1000.
func toTerminalSide(value int) uint {
	if value < 1 || value > maxTerminalSide {
		return defaultTerminalCols
	}

	return uint(value)
}
