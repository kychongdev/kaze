package docker

import (
	"context"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"
)

// Volume is a Docker volume.
type Volume struct {
	Name       string
	Driver     string
	Mountpoint string
	Scope      string
	// CreatedAt is Docker's own text; some drivers leave it empty.
	CreatedAt string
	Labels    map[string]string
}

// VolumeSpec describes a volume to create.
type VolumeSpec struct {
	Name string
	// Driver is the volume driver; empty means Docker's default, local.
	Driver string
	Labels map[string]string
}

// ListVolumes returns the volumes of a server.
//
//nolint:dupl // the same steps as ListImages, with other Docker calls and types
func (s *Service) ListVolumes(ctx context.Context, serverID uuid.UUID) ([]Volume, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, classify(err, "listing volumes")
	}

	volumes := make([]Volume, 0, len(result.Items))
	for _, item := range result.Items {
		volumes = append(volumes, toVolume(item))
	}

	return volumes, nil
}

// CreateVolume adds a volume.
func (s *Service) CreateVolume(ctx context.Context, serverID uuid.UUID, spec VolumeSpec) (Volume, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return Volume{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.VolumeCreate(ctx, client.VolumeCreateOptions{
		Name:   spec.Name,
		Driver: spec.Driver,
		Labels: spec.Labels,
	})
	if err != nil {
		return Volume{}, classify(err, "creating volume")
	}

	return toVolume(result.Volume), nil
}

// GetVolume returns one volume by name.
func (s *Service) GetVolume(ctx context.Context, serverID uuid.UUID, name string) (Volume, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return Volume{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
	if err != nil {
		return Volume{}, classify(err, "inspecting volume")
	}

	return toVolume(result.Volume), nil
}

// RemoveVolume deletes a volume and the data in it.
func (s *Service) RemoveVolume(ctx context.Context, serverID uuid.UUID, name string, force bool) error {
	return s.containerCall(ctx, serverID, "removing volume", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: force})

		return err
	})
}

func toVolume(item volume.Volume) Volume {
	labels := item.Labels
	if labels == nil {
		labels = map[string]string{}
	}

	return Volume{
		Name:       item.Name,
		Driver:     item.Driver,
		Mountpoint: item.Mountpoint,
		Scope:      item.Scope,
		CreatedAt:  item.CreatedAt,
		Labels:     labels,
	}
}
