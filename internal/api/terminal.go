package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/terminal"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// terminalResponse is the response of the host terminal operation: it
// turns the request into a WebSocket and runs the shell over it.
type terminalResponse struct {
	serve func(w http.ResponseWriter) error
}

// VisitOpenTerminalResponse implements the generated response type.
func (r terminalResponse) VisitOpenTerminalResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// OpenTerminal opens a shell on the server itself over a WebSocket.
//
// security: this is a shell as root on the server unless its agent says
// otherwise. It is behind its own permission, terminal.open, which only
// the Admin starter role holds.
func (s *Server) OpenTerminal(
	ctx context.Context,
	request openapi.OpenTerminalRequestObject,
) (openapi.OpenTerminalResponseObject, error) {
	server := serverFrom(ctx)

	cols := toTerminalSide(valueOr(request.Params.Cols, defaultTerminalCols))
	rows := toTerminalSide(valueOr(request.Params.Rows, defaultTerminalRows))

	auditObject(ctx, auditKindServer, server.ID.String())

	if err := checkUpgrade(stateFrom(ctx).request); err != nil {
		return nil, err
	}

	finishAudit := s.deferAudit(ctx)
	record := terminal.Record{ServerID: server.ID, ServerName: server.Name, Kind: terminal.KindHost}

	return terminalResponse{serve: func(w http.ResponseWriter) error {
		session, err := s.terminal.Open(ctx, server.ID, cols, rows)
		if err != nil {
			err = refusalProblem(err)
			finishAudit(err)

			return err
		}

		return s.serveShell(ctx, w, session, record, finishAudit)
	}}, nil
}

// refusalProblem turns an agent's refusal to open a shell into an answer
// that repeats the agent's reason. Other errors are returned as they are.
//
// The reason is written by the agent for the user to read ("the host
// terminal is turned off on this server"), and holds no secrets.
func refusalProblem(err error) error {
	if refused, isRefused := errors.AsType[*tunnel.RefusedError](err); isRefused {
		return newProblem(http.StatusConflict, refused.Reason)
	}

	return err
}
