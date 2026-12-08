package api

import (
	"context"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
)

// auditKindVolume is the first part of an audit target such as
// "volume:pgdata".
const auditKindVolume = "volume"

// ListVolumes returns the volumes of a server.
func (s *Server) ListVolumes(
	ctx context.Context,
	_ openapi.ListVolumesRequestObject,
) (openapi.ListVolumesResponseObject, error) {
	volumes, err := s.docker.ListVolumes(ctx, serverFrom(ctx).ID)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListVolumes200JSONResponse, 0, len(volumes))
	for _, volume := range volumes {
		response = append(response, toAPIVolume(volume))
	}

	return response, nil
}

// GetVolume returns one volume.
func (s *Server) GetVolume(
	ctx context.Context,
	request openapi.GetVolumeRequestObject,
) (openapi.GetVolumeResponseObject, error) {
	volume, err := s.docker.GetVolume(ctx, serverFrom(ctx).ID, request.Name)
	if err != nil {
		return nil, err
	}

	return openapi.GetVolume200JSONResponse(toAPIVolume(volume)), nil
}

// CreateVolume adds a volume.
func (s *Server) CreateVolume(
	ctx context.Context,
	request openapi.CreateVolumeRequestObject,
) (openapi.CreateVolumeResponseObject, error) {
	auditObject(ctx, auditKindVolume, request.Body.Name)

	volume, err := s.docker.CreateVolume(ctx, serverFrom(ctx).ID, docker.VolumeSpec{
		Name:   request.Body.Name,
		Driver: valueOr(request.Body.Driver, ""),
		Labels: valueOr(request.Body.Labels, nil),
	})
	if err != nil {
		return nil, err
	}

	return openapi.CreateVolume201JSONResponse(toAPIVolume(volume)), nil
}

// PruneVolumes removes the volumes no container uses, named ones included.
func (s *Server) PruneVolumes(
	ctx context.Context,
	_ openapi.PruneVolumesRequestObject,
) (openapi.PruneVolumesResponseObject, error) {
	report, err := s.prune(ctx, docker.PruneParams{Volumes: true})
	if err != nil {
		return nil, err
	}

	return openapi.PruneVolumes200JSONResponse(report), nil
}

// RemoveVolume deletes a volume and the data in it.
func (s *Server) RemoveVolume(
	ctx context.Context,
	request openapi.RemoveVolumeRequestObject,
) (openapi.RemoveVolumeResponseObject, error) {
	force := valueOr(request.Params.Force, false)

	auditObject(ctx, auditKindVolume, request.Name)
	auditDetail(ctx, "force", force)

	if err := s.docker.RemoveVolume(ctx, serverFrom(ctx).ID, request.Name, force); err != nil {
		return nil, err
	}

	return openapi.RemoveVolume204Response{}, nil
}
