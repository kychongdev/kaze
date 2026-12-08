package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/upgrade"
)

const (
	// upgradeWait is how long an upgrade request may wait for the agent,
	// a little longer than the upgrade package waits.
	upgradeWait = 11 * time.Minute
	// downloadTime is how long sending an agent its binary may take, for
	// servers behind slow links.
	downloadTime = 15 * time.Minute
)

// UpgradeAgent asks the server's agent to replace itself with the version
// of this Kaze and answers once it has.
func (s *Server) UpgradeAgent(
	ctx context.Context,
	_ openapi.UpgradeAgentRequestObject,
) (openapi.UpgradeAgentResponseObject, error) {
	server := serverFrom(ctx)

	auditTarget(ctx, auditKindServer, server.ID)
	auditDetail(ctx, "name", server.Name)
	auditDetail(ctx, "from_version", server.AgentVersion)
	auditDetail(ctx, "version", s.upgrades.Version())

	if s.hub.Status(server.ID) == hub.StatusOutdated {
		return nil, newProblem(http.StatusConflict,
			"This agent speaks an older protocol, so it cannot connect to this Kaze and cannot be upgraded from here. "+
				"Replace its binary by hand and restart it.")
	}

	keepWriting(ctx, upgradeWait)

	err := s.upgrades.Upgrade(ctx, server.ID, server.AgentVersion)
	if errors.Is(err, hub.ErrNoAgent) {
		return nil, newProblem(http.StatusConflict, "This server is reached without an agent, so there is no agent to upgrade.")
	}

	if err != nil {
		return nil, err
	}

	return openapi.UpgradeAgent200JSONResponse{
		FromVersion: server.AgentVersion,
		Version:     s.upgrades.Version(),
	}, nil
}

// DownloadAgentBinary sends an upgrading agent the binary for its
// platform. authorize has already checked the agent's credential.
func (s *Server) DownloadAgentBinary(
	ctx context.Context,
	request openapi.DownloadAgentBinaryRequestObject,
) (openapi.DownloadAgentBinaryResponseObject, error) {
	binary, err := s.upgrades.Binary(request.Params.Os, request.Params.Arch)
	if errors.Is(err, upgrade.ErrNoBinary) {
		return nil, newProblem(http.StatusNotFound,
			fmt.Sprintf("Kaze has no agent binary for %s/%s.", request.Params.Os, request.Params.Arch))
	}

	if err != nil {
		return nil, err
	}

	file, err := os.Open(binary.Path)
	if err != nil {
		return nil, fmt.Errorf("opening agent binary: %w", err)
	}

	// The request's context ends once the answer is written, or when the
	// agent goes away.
	context.AfterFunc(ctx, func() { _ = file.Close() })

	keepWriting(ctx, downloadTime)

	return openapi.DownloadAgentBinary200ApplicationoctetStreamResponse{
		Body:          file,
		ContentLength: binary.Size,
		Headers:       openapi.DownloadAgentBinary200ResponseHeaders{XKazeSHA256: &binary.SHA256},
	}, nil
}

// keepWriting gives the answer to this request longer than the server's
// write timeout.
func keepWriting(ctx context.Context, d time.Duration) {
	if writer := stateFrom(ctx).writer; writer != nil {
		_ = http.NewResponseController(writer).SetWriteDeadline(time.Now().Add(d))
	}
}
