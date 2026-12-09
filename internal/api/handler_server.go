package api

import (
	"context"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
)

// The handlers for operations under /servers/{id} do not check access
// themselves: authorize has already loaded the server and checked the
// operation's permission for the server's group. They get the server with
// serverFrom.

// ListServers returns the servers the user may see.
func (s *Server) ListServers(
	ctx context.Context,
	_ openapi.ListServersRequestObject,
) (openapi.ListServersResponseObject, error) {
	user, _ := currentUser(ctx)

	scope, err := s.access.ScopeOf(ctx, subjectOf(user), access.ServerView)
	if err != nil {
		return nil, err
	}

	servers, err := s.fleet.ListServers(ctx, scope)
	if err != nil {
		return nil, err
	}

	openTerminals, err := s.terminal.OpenCounts(ctx)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListServers200JSONResponse, 0, len(servers))
	for _, server := range servers {
		response = append(response, s.toAPIServer(server, openTerminals[server.ID]))
	}

	return response, nil
}

// GetServer returns one server.
func (s *Server) GetServer(
	ctx context.Context,
	_ openapi.GetServerRequestObject,
) (openapi.GetServerResponseObject, error) {
	server := serverFrom(ctx)

	openTerminals, err := s.terminal.OpenCounts(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.GetServer200JSONResponse(s.toAPIServer(server, openTerminals[server.ID])), nil
}

// UpdateServer renames a server.
func (s *Server) UpdateServer(
	ctx context.Context,
	request openapi.UpdateServerRequestObject,
) (openapi.UpdateServerResponseObject, error) {
	server := serverFrom(ctx)

	auditTarget(ctx, "server", server.ID)
	auditDetail(ctx, "name", request.Body.Name)

	renamed, err := s.fleet.RenameServer(ctx, server.ID, request.Body.Name)
	if err != nil {
		return nil, err
	}

	openTerminals, err := s.terminal.OpenCounts(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateServer200JSONResponse(s.toAPIServer(renamed, openTerminals[server.ID])), nil
}

// DeleteServer removes a server from Kaze and disconnects its agent, which
// can then no longer log in. Nothing else on the server is touched.
func (s *Server) DeleteServer(
	ctx context.Context,
	_ openapi.DeleteServerRequestObject,
) (openapi.DeleteServerResponseObject, error) {
	server := serverFrom(ctx)

	auditTarget(ctx, "server", server.ID)
	auditDetail(ctx, "name", server.Name)

	// Nobody could reach its open terminals once it is gone.
	s.endKeptShells(ctx, server.ID)

	if err := s.fleet.DeleteServer(ctx, server.ID); err != nil {
		return nil, err
	}

	// The credential is gone with the server, so its agent must go too.
	s.hub.Disconnect(server.ID)
	s.metrics.Forget(server.ID)

	if _, err := s.terminal.EndOrphans(ctx); err != nil {
		s.logger.ErrorContext(ctx, "ending the terminal records of a removed server", "error", err)
	}

	return openapi.DeleteServer204Response{}, nil
}
