package api

import (
	"context"
	"net/http"

	"github.com/kychongdev/kaze/internal/api/openapi"
)

// RebootServer asks the server's agent to reboot it, and answers once the
// reboot is under way.
func (s *Server) RebootServer(
	ctx context.Context,
	_ openapi.RebootServerRequestObject,
) (openapi.RebootServerResponseObject, error) {
	server := serverFrom(ctx)

	auditTarget(ctx, auditKindServer, server.ID)
	auditDetail(ctx, "name", server.Name)

	if server.IsKazeHost {
		return nil, newProblem(http.StatusConflict,
			"Kaze runs on this server, so it is not rebooted from here: Kaze would go down with it. Reboot it from a terminal.")
	}

	if err := s.reboots.Reboot(ctx, server.ID); err != nil {
		return nil, err
	}

	return openapi.RebootServer204Response{}, nil
}
