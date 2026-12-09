package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/terminal"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// terminalResponse is the response of the terminal operations that turn
// the request into a WebSocket and run a shell over it.
type terminalResponse struct {
	serve func(w http.ResponseWriter) error
}

// VisitOpenTerminalResponse implements the generated response type.
func (r terminalResponse) VisitOpenTerminalResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitAttachTerminalResponse implements the generated response type.
func (r terminalResponse) VisitAttachTerminalResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// OpenTerminal opens a shell on the server itself over a WebSocket. An
// agent that keeps shells keeps this one when the WebSocket ends.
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
		if s.terminal.KeepsShells(server.ID) {
			return s.openKeptShell(ctx, w, terminal.OpenParams{
				Record: record, Cols: cols, Rows: rows, Idle: idleMinutes(request.Params.IdleMinutes),
			}, finishAudit)
		}

		session, err := s.terminal.Open(ctx, server.ID, cols, rows)
		if err != nil {
			err = refusalProblem(err)
			finishAudit(err)

			return err
		}

		return s.serveShell(ctx, w, session, record, finishAudit)
	}}, nil
}

// openKeptShell opens a shell the agent keeps and serves it over the
// request's WebSocket.
func (s *Server) openKeptShell(
	ctx context.Context,
	w http.ResponseWriter,
	params terminal.OpenParams,
	finishAudit func(error),
) error {
	user, _ := currentUser(ctx)
	params.Record.UserID = user.ID
	params.Record.UserEmail = user.Email
	params.Record.ClientIP = clientIP(ctx)
	// One limit, whether a browser is connected or not: the one the user
	// asked for, or KAZE_TERMINAL_IDLE.
	params.Idle = cmp.Or(params.Idle, s.terminalIdle)
	auditDetail(ctx, "idle_minutes", strconv.Itoa(wholeMinutes(params.Idle)))

	session, err := s.terminal.OpenKept(ctx, params)
	if err != nil {
		err = refusalProblem(err)
		finishAudit(err)

		return err
	}

	auditDetail(ctx, "terminal", session.ID().String())

	return s.serveKeptShell(ctx, w, session, finishAudit)
}

// idleMinutes is the idle limit a user asked for, in minutes; zero when
// they did not ask.
func idleMinutes(minutes *int) time.Duration {
	return time.Duration(valueOr(minutes, 0)) * time.Minute
}

// wholeMinutes is a limit in minutes, as idle_minutes takes it: rounded,
// and at least one.
func wholeMinutes(limit time.Duration) int {
	return int(max(limit.Round(time.Minute)/time.Minute, 1))
}

// defaultIdleMinutes is the idle limit of a terminal opened without
// idle_minutes, for the dashboard's field to start with: never more than
// can be asked for.
func (s *Server) defaultIdleMinutes() int {
	return min(wholeMinutes(s.terminalIdle), int(terminal.MaxAge/time.Minute))
}

// ListTerminals lists the caller's kept shells on the server, or, for a
// superadmin who asks, everyone's.
func (s *Server) ListTerminals(
	ctx context.Context,
	request openapi.ListTerminalsRequestObject,
) (openapi.ListTerminalsResponseObject, error) {
	server := serverFrom(ctx)
	user, _ := currentUser(ctx)

	isEveryone := valueOr(request.Params.Everyone, false)
	if isEveryone && !user.IsSuperadmin {
		return nil, newProblem(http.StatusForbidden, "Only superadmins may see everyone's terminals.")
	}

	shells, err := s.terminal.ListOpen(ctx, server.ID)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListTerminals200JSONResponse, 0, len(shells))

	for _, shell := range shells {
		isOwn := shell.UserID != nil && *shell.UserID == user.ID
		if !isOwn && !isEveryone {
			continue
		}

		response = append(response, openapi.OpenTerminal{
			Id:             shell.ID,
			Kind:           openapi.OpenTerminalKind(shell.Kind),
			ContainerId:    shell.ContainerID,
			StartedAt:      shell.StartedAt,
			ExpiresAt:      shell.StartedAt.Add(s.terminal.MaxAge()),
			LastActivityAt: shell.LastActivityAt,
			IsAttached:     shell.IsAttached,
			UserEmail:      shell.UserEmail,
		})
	}

	return response, nil
}

// AttachTerminal reconnects the caller to one of their kept shells over a
// WebSocket.
//
// security: only the shell's owner may reconnect, never a superadmin, and
// only while they may still open a shell of its kind on this server.
func (s *Server) AttachTerminal(
	ctx context.Context,
	request openapi.AttachTerminalRequestObject,
) (openapi.AttachTerminalResponseObject, error) {
	server := serverFrom(ctx)
	user, _ := currentUser(ctx)

	cols := toTerminalSide(valueOr(request.Params.Cols, defaultTerminalCols))
	rows := toTerminalSide(valueOr(request.Params.Rows, defaultTerminalRows))

	auditObject(ctx, auditKindTerminal, request.Tid.String())

	if err := checkUpgrade(stateFrom(ctx).request); err != nil {
		return nil, err
	}

	shell, err := s.terminal.Get(ctx, server.ID, request.Tid)
	if err != nil {
		return nil, err
	}

	if shell.UserID == nil || *shell.UserID != user.ID {
		// Someone else's shell is as good as not there.
		return nil, terminal.ErrNotFound
	}

	if shell.Kind == terminal.KindExec {
		auditDetail(ctx, "container", shell.ContainerID)
	}

	isAllowed, err := s.access.Can(ctx, subjectOf(user), terminal.PermissionFor(shell.Kind), server.GroupID)
	if err != nil {
		return nil, err
	}

	if !isAllowed {
		return nil, newProblem(http.StatusForbidden, "You may no longer open this kind of terminal on this server.")
	}

	finishAudit := s.deferAudit(ctx)

	return terminalResponse{serve: func(w http.ResponseWriter) error {
		session, err := s.terminal.Attach(ctx, server.ID, shell, cols, rows)
		if err != nil {
			err = refusalProblem(err)
			finishAudit(err)

			return err
		}

		return s.serveKeptShell(ctx, w, session, finishAudit)
	}}, nil
}

// EndTerminal ends a kept shell: the caller's own, or anyone's for a
// superadmin.
func (s *Server) EndTerminal(
	ctx context.Context,
	request openapi.EndTerminalRequestObject,
) (openapi.EndTerminalResponseObject, error) {
	server := serverFrom(ctx)
	user, _ := currentUser(ctx)

	auditObject(ctx, auditKindTerminal, request.Tid.String())

	shell, err := s.terminal.Get(ctx, server.ID, request.Tid)
	if err != nil {
		return nil, err
	}

	isOwn := shell.UserID != nil && *shell.UserID == user.ID
	if !isOwn {
		if !user.IsSuperadmin {
			return nil, terminal.ErrNotFound
		}

		// Ending someone else's shell is written down with whose it was.
		auditDetail(ctx, "owner", shell.UserEmail)
	}

	if err := s.terminal.EndKept(ctx, server.ID, request.Tid); err != nil {
		return nil, err
	}

	return openapi.EndTerminal204Response{}, nil
}

// endKeptShells ends every kept shell of a server, for a server that is
// removed. What cannot be ended is logged.
func (s *Server) endKeptShells(ctx context.Context, serverID uuid.UUID) {
	shells, err := s.terminal.ListOpen(ctx, serverID)
	if err != nil {
		s.logger.WarnContext(ctx, "listing the terminals of a removed server", "error", err)

		return
	}

	for _, shell := range shells {
		if err := s.terminal.EndKept(ctx, serverID, shell.ID); err != nil {
			s.logger.WarnContext(ctx, "ending a terminal of a removed server", "error", err)
		}
	}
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
