package api

import (
	"context"

	"github.com/kychongdev/kaze/internal/alerts"
	"github.com/kychongdev/kaze/internal/api/openapi"
)

// ListAlertExclusions returns the containers and projects of a server that
// container rules leave alone.
func (s *Server) ListAlertExclusions(
	ctx context.Context,
	_ openapi.ListAlertExclusionsRequestObject,
) (openapi.ListAlertExclusionsResponseObject, error) {
	exclusions, err := s.alertExclusions(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.ListAlertExclusions200JSONResponse(exclusions), nil
}

// SetAlertWatch switches a container, or a project, on or off for
// container rules.
func (s *Server) SetAlertWatch(
	ctx context.Context,
	request openapi.SetAlertWatchRequestObject,
) (openapi.SetAlertWatchResponseObject, error) {
	body := request.Body

	auditDetail(ctx, "is_watched", body.IsWatched)

	if body.ContainerName != nil {
		auditObject(ctx, auditKindContainer, *body.ContainerName)
	}

	if body.Project != nil {
		auditDetail(ctx, "project", *body.Project)
	}

	changed, err := s.alerts.SetWatched(ctx, alerts.ExclusionTarget{
		ServerID:      serverFrom(ctx).ID,
		ContainerName: body.ContainerName,
		Project:       body.Project,
	}, body.IsWatched, currentUserID(ctx))
	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "changed", changed)

	exclusions, err := s.alertExclusions(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetAlertWatch200JSONResponse(exclusions), nil
}

func (s *Server) alertExclusions(ctx context.Context) ([]openapi.AlertExclusion, error) {
	exclusions, err := s.alerts.ListExclusions(ctx, serverFrom(ctx).ID)
	if err != nil {
		return nil, err
	}

	converted := make([]openapi.AlertExclusion, 0, len(exclusions))
	for _, exclusion := range exclusions {
		converted = append(converted, openapi.AlertExclusion{
			ContainerName: exclusion.ContainerName,
			Project:       exclusion.Project,
			CreatedAt:     exclusion.CreatedAt,
		})
	}

	return converted, nil
}
