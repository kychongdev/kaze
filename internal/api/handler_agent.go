package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	auditKindServer = "server"
	auditKindGroup  = "group"

	// agentFactsTimeout bounds asking a freshly connected server about
	// itself.
	agentFactsTimeout = 20 * time.Second
	// agentCleanupTimeout bounds the bookkeeping after an agent went away.
	agentCleanupTimeout = 5 * time.Second
)

// CreateEnrollmentToken makes a one-time token that adds a server to the
// group.
func (s *Server) CreateEnrollmentToken(
	ctx context.Context,
	request openapi.CreateEnrollmentTokenRequestObject,
) (openapi.CreateEnrollmentTokenResponseObject, error) {
	user, _ := currentUser(ctx)
	isKazeHost := valueOr(request.Body.KazeHost, false)

	// The token itself never goes into the audit log.
	auditTarget(ctx, auditKindGroup, request.Id)
	auditDetail(ctx, "server_name", request.Body.ServerName)
	auditDetail(ctx, "kaze_host", isKazeHost)

	token, err := s.fleet.NewEnrollmentToken(ctx, fleet.TokenParams{
		GroupID:    request.Id,
		ServerName: request.Body.ServerName,
		IsKazeHost: isKazeHost,
		CreatedBy:  &user.ID,
	})
	if err != nil {
		return nil, err
	}

	return openapi.CreateEnrollmentToken201JSONResponse(toAPIEnrollmentToken(token)), nil
}

// RotateAgentCredential takes away a server's agent credential and returns
// a token to enroll the server again.
func (s *Server) RotateAgentCredential(
	ctx context.Context,
	_ openapi.RotateAgentCredentialRequestObject,
) (openapi.RotateAgentCredentialResponseObject, error) {
	user, _ := currentUser(ctx)
	server := serverFrom(ctx)

	auditTarget(ctx, auditKindServer, server.ID)
	auditDetail(ctx, "name", server.Name)

	token, err := s.fleet.RotateCredential(ctx, server.ID, &user.ID)
	if err != nil {
		return nil, err
	}

	// The credential no longer works for new connections; this ends the
	// one that was made with it.
	s.hub.Disconnect(server.ID)

	return openapi.RotateAgentCredential200JSONResponse(toAPIEnrollmentToken(token)), nil
}

func toAPIEnrollmentToken(token fleet.EnrollmentToken) openapi.EnrollmentToken {
	return openapi.EnrollmentToken{
		Token:      token.Token,
		GroupId:    token.GroupID,
		ServerName: token.ServerName,
		ServerId:   token.ServerID,
		ExpiresAt:  token.ExpiresAt,
	}
}

// EnrollAgent trades an enrollment token for an agent credential. It is
// called by `kaze agent enroll` on the server that joins, without a login:
// the token is the proof.
func (s *Server) EnrollAgent(
	ctx context.Context,
	request openapi.EnrollAgentRequestObject,
) (openapi.EnrollAgentResponseObject, error) {
	enrollment, err := s.fleet.Enroll(ctx, fleet.EnrollParams{
		Token:        request.Body.Token,
		Hostname:     valueOr(request.Body.Hostname, ""),
		OS:           valueOr(request.Body.Os, ""),
		Arch:         valueOr(request.Body.Arch, ""),
		Kernel:       valueOr(request.Body.Kernel, ""),
		AgentVersion: valueOr(request.Body.AgentVersion, ""),
	})
	if errors.Is(err, fleet.ErrEnrollmentTokenInvalid) {
		// Anyone on the internet can send a wrong token. Writing each try
		// to the audit log would let them fill it.
		auditSkip(ctx)

		return nil, err
	}

	if err != nil {
		return nil, err
	}

	server := enrollment.Server

	draft := draftFrom(ctx)
	draft.entry.ServerID = &server.ID
	draft.entry.GroupID = &server.GroupID

	auditTarget(ctx, auditKindServer, server.ID)
	auditDetail(ctx, "name", server.Name)
	auditDetail(ctx, "new_server", enrollment.IsNew)

	if !enrollment.IsNew {
		// A connection made with the credential this one replaces must
		// not stay open.
		s.hub.Disconnect(server.ID)
	}

	return openapi.EnrollAgent201JSONResponse{
		ServerId:   server.ID,
		ServerName: server.Name,
		Credential: enrollment.Credential,
	}, nil
}

// agentResponse is the response of the agent's tunnel endpoint. Like the
// event streams it writes to the connection itself.
type agentResponse struct {
	serve func(w http.ResponseWriter) error
}

// VisitConnectAgentResponse implements the generated response type.
func (r agentResponse) VisitConnectAgentResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// ConnectAgent turns the request of a server's agent into its tunnel and
// keeps it open until the agent goes away. authorize has already checked
// the agent's credential and found its server.
func (s *Server) ConnectAgent(
	ctx context.Context,
	request openapi.ConnectAgentRequestObject,
) (openapi.ConnectAgentResponseObject, error) {
	server := serverFrom(ctx)
	httpRequest := stateFrom(ctx).request

	if err := checkUpgrade(httpRequest); err != nil {
		return nil, err
	}

	protocol := valueOr(request.Params.XKazeProtocol, 0)

	if !tunnel.SupportsProtocol(protocol) {
		return s.refuseAgentProtocol(ctx, server, protocol), nil
	}

	agentVersion := valueOr(request.Params.XKazeAgentVersion, "")

	return agentResponse{serve: func(w http.ResponseWriter) error {
		if !s.beginAgentConn() {
			s.writeProblem(w, httpRequest, http.StatusServiceUnavailable,
				"Kaze is shutting down. The agent connects again when it is back.")

			return nil
		}

		defer s.agentConns.Done()

		s.serveAgent(ctx, w, httpRequest, server, agentConn{version: agentVersion, protocol: protocol})

		return nil
	}}, nil
}

// refuseAgentProtocol turns away an agent that speaks a protocol version
// Kaze does not: one older than tunnel.MinProtocolVersion, or one newer
// than this Kaze.
func (s *Server) refuseAgentProtocol(ctx context.Context, server fleet.Server, protocol int) agentResponse {
	s.hub.MarkOutdated(server.ID)
	s.logger.WarnContext(ctx, "agent turned away: kaze does not speak its protocol version",
		slog.String("server_id", server.ID.String()),
		slog.Int("agent_protocol", protocol),
		slog.Int("min_protocol", tunnel.MinProtocolVersion),
		slog.Int("protocol", tunnel.ProtocolVersion),
	)

	detail := "This agent is too old for this version of Kaze. Replace the agent's binary with Kaze's."
	if protocol > tunnel.ProtocolVersion {
		detail = "This agent is newer than this version of Kaze. Upgrade Kaze, or replace the agent's binary with Kaze's."
	}

	httpRequest := stateFrom(ctx).request

	return agentResponse{serve: func(w http.ResponseWriter) error {
		// The header tells the agent which version Kaze speaks.
		w.Header().Set(tunnel.HeaderProtocol, strconv.Itoa(tunnel.ProtocolVersion))
		s.writeProblem(w, httpRequest, http.StatusUpgradeRequired, detail)

		return nil
	}}
}

// agentConn is what an agent says about itself when it connects.
type agentConn struct {
	// version is the version of the agent binary.
	version string
	// protocol is the tunnel.ProtocolVersion it speaks.
	protocol int
}

// serveAgent runs the tunnel of one agent until it ends.
func (s *Server) serveAgent(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	server fleet.Server,
	agent agentConn,
) {
	// The tunnel stays open for days. The server's read and write timeouts
	// are meant for short requests, so they are cleared first.
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Time{})
	_ = controller.SetWriteDeadline(time.Time{})

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		// Accept has already answered the agent.
		s.logger.DebugContext(ctx, "agent websocket upgrade failed", "error", err)

		return
	}

	// CloseNow is a no-op once the tunnel has closed the connection.
	defer func() { _ = conn.CloseNow() }()

	attributes := []any{
		slog.String("server_id", server.ID.String()),
		slog.String("server", server.Name),
		slog.String("agent_version", agent.version),
		slog.Int("agent_protocol", agent.protocol),
	}

	if err := s.fleet.RecordAgentConnected(ctx, server.ID, agent.version); err != nil {
		s.logger.ErrorContext(ctx, "recording agent connection", append(attributes, "error", err)...)
	}

	s.logger.InfoContext(ctx, "agent connected", attributes...)

	err = s.hub.Serve(ctx, server.ID, agent.protocol, websocket.NetConn(ctx, conn, websocket.MessageBinary), func(ctx context.Context) {
		s.updateTerminalRecords(ctx, server)
		s.recordAgentFacts(ctx, server)
	})

	s.logger.InfoContext(ctx, "agent disconnected", append(attributes, "reason", err)...)

	// The request context may be over by now; "last seen" is recorded
	// regardless.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentCleanupTimeout)
	defer cancel()

	if err := s.fleet.TouchServer(cleanupCtx, server.ID); err != nil {
		s.logger.ErrorContext(ctx, "recording last seen", append(attributes, "error", err)...)
	}
}

// updateTerminalRecords brings the records of a server's terminals up to
// date once its agent is connected: an agent that keeps shells says which
// it still has, and with any other none survived the last connection.
func (s *Server) updateTerminalRecords(ctx context.Context, server fleet.Server) {
	ctx, cancel := context.WithTimeout(ctx, agentFactsTimeout)
	defer cancel()

	if err := s.terminal.AgentConnected(ctx, server.ID); err != nil && ctx.Err() == nil {
		s.logger.WarnContext(ctx, "updating the terminal records of a connected server",
			slog.String("server_id", server.ID.String()), slog.Any("error", err))
	}
}

// recordAgentFacts asks the Docker daemon of a server that just connected
// about its machine and stores the answer. A server whose Docker does not
// answer is still connected; it only keeps the facts it had.
func (s *Server) recordAgentFacts(ctx context.Context, server fleet.Server) {
	ctx, cancel := context.WithTimeout(ctx, agentFactsTimeout)
	defer cancel()

	facts, err := s.docker.Facts(ctx, server.ID)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.WarnContext(ctx, "the docker daemon of a connected server did not answer",
				slog.String("server_id", server.ID.String()),
				slog.Any("error", err),
			)
		}

		return
	}

	err = s.fleet.RecordFacts(ctx, server.ID, fleet.Facts{
		Hostname:      facts.Hostname,
		OS:            facts.OS,
		Arch:          facts.Arch,
		Kernel:        facts.Kernel,
		DockerVersion: facts.DockerVersion,
	})
	if err != nil && ctx.Err() == nil {
		s.logger.ErrorContext(ctx, "recording server facts", slog.String("server_id", server.ID.String()), slog.Any("error", err))
	}
}
