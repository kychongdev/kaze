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

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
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
)

// execMessage is a JSON text message of the exec protocol. Terminal bytes
// travel as binary messages; text messages are for everything else.
type execMessage struct {
	Type string `json:"type"`
	// Cols and Rows are set in a resize message, from the client.
	Cols uint `json:"cols,omitempty"`
	Rows uint `json:"rows,omitempty"`
	// Code is the command's exit code in an exit message, from the server.
	Code *int `json:"code,omitempty"`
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

	return execResponse{serve: func(w http.ResponseWriter) error {
		session, err := s.docker.Exec(ctx, server.ID, request.Cid, params)
		if err != nil {
			finishAudit(err)

			return err
		}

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
			s.closeExec(ctx, session)
			finishAudit(errUpgradeFailed)

			return nil
		}

		finishAudit(nil)
		s.runTerminal(ctx, conn, session)

		return nil
	}}, nil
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
func (s *Server) runTerminal(ctx context.Context, conn *websocket.Conn, session *docker.ExecSession) {
	// The request context no longer ends when the client goes away once the
	// connection is a WebSocket; reading from the connection notices instead.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	conn.SetReadLimit(execReadLimit)

	var pumps sync.WaitGroup

	pumps.Go(func() {
		defer cancel()

		s.pumpOutput(ctx, conn, session)
	})
	pumps.Go(func() {
		defer cancel()

		keepAlive(ctx, conn)
	})

	pumpInput(ctx, conn, session)
	cancel()
	// Closing the session is what makes the output pump's read return.
	s.closeExec(ctx, session)
	pumps.Wait()

	// The connection is closed by now in every normal case; this frees it
	// in the others. Its error would only say that it was closed already.
	_ = conn.CloseNow()
}

// pumpOutput sends what the command prints to the client. When the command
// ends it sends the exit code and closes the WebSocket.
func (s *Server) pumpOutput(ctx context.Context, conn *websocket.Conn, session *docker.ExecSession) {
	buffer := make([]byte, execOutputChunk)

	for {
		count, err := session.Read(buffer)
		if count > 0 {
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

		return
	}
}

// sendExit tells the client how the command ended and closes the WebSocket.
func (s *Server) sendExit(ctx context.Context, conn *websocket.Conn, session *docker.ExecSession) {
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
// resize messages. It returns when the client closes the connection, the
// context ends, or the client sends something that is not in the protocol.
func pumpInput(ctx context.Context, conn *websocket.Conn, session *docker.ExecSession) {
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return
		}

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
func applyControl(ctx context.Context, session *docker.ExecSession, data []byte) bool {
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

func (s *Server) closeExec(ctx context.Context, session *docker.ExecSession) {
	if err := session.Close(); err != nil {
		s.logger.DebugContext(ctx, "closing exec session", "error", err)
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
