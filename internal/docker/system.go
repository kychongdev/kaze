package docker

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

// Kinds of things Docker keeps on disk, as reported by DiskUsage.
const (
	UsageImages     = "images"
	UsageContainers = "containers"
	UsageVolumes    = "volumes"
	UsageBuildCache = "build_cache"
)

// HostFacts is what a Docker daemon says about the machine it runs on.
type HostFacts struct {
	Hostname      string
	OS            string
	Arch          string
	Kernel        string
	DockerVersion string
}

// Usage is the disk space one kind of Docker object takes.
type Usage struct {
	// Kind is one of the Usage constants.
	Kind string
	// Total and Active count the objects, and those in use.
	Total  int64
	Active int64
	// Size and Reclaimable are bytes.
	Size        int64
	Reclaimable int64
}

// PruneParams says what to clean up. Only the kinds set to true are touched.
type PruneParams struct {
	// Containers removes stopped containers.
	Containers bool
	// Images removes images no container uses. Unless AllImages is set, only
	// images without a tag go.
	Images    bool
	AllImages bool
	// Volumes removes volumes no container uses, named ones included.
	Volumes bool
	// Networks removes networks no container uses.
	Networks bool
	// BuildCache removes the build cache.
	BuildCache bool
}

// PruneReport is what a prune removed.
type PruneReport struct {
	Containers int
	Images     int
	Volumes    int
	Networks   int
	// SpaceReclaimed is in bytes.
	SpaceReclaimed uint64
}

// Info returns the daemon's description of itself, as `docker info` shows
// it, in Docker's own JSON.
func (s *Service) Info(ctx context.Context, serverID uuid.UUID) (json.RawMessage, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return nil, classify(err, "reading docker info")
	}

	raw, err := json.Marshal(result.Info)
	if err != nil {
		return nil, fmt.Errorf("encoding docker info: %w", err)
	}

	return raw, nil
}

// Facts returns the few facts about a server that Kaze stores.
func (s *Service) Facts(ctx context.Context, serverID uuid.UUID) (HostFacts, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return HostFacts{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return HostFacts{}, classify(err, "reading docker info")
	}

	return HostFacts{
		Hostname:      result.Info.Name,
		OS:            result.Info.OperatingSystem,
		Arch:          result.Info.Architecture,
		Kernel:        result.Info.KernelVersion,
		DockerVersion: result.Info.ServerVersion,
	}, nil
}

// Version returns the daemon's version details in Docker's own JSON.
func (s *Service) Version(ctx context.Context, serverID uuid.UUID) (json.RawMessage, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return nil, classify(err, "reading docker version")
	}

	raw, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encoding docker version: %w", err)
	}

	return raw, nil
}

// DiskUsage returns how much space images, containers, volumes and the
// build cache take, one entry per kind.
func (s *Service) DiskUsage(ctx context.Context, serverID uuid.UUID) ([]Usage, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()

	result, err := docker.DiskUsage(ctx, client.DiskUsageOptions{
		Containers: true,
		Images:     true,
		Volumes:    true,
		BuildCache: true,
	})
	if err != nil {
		return nil, classify(err, "reading disk usage")
	}

	return []Usage{
		{
			Kind:        UsageImages,
			Total:       result.Images.TotalCount,
			Active:      result.Images.ActiveCount,
			Size:        result.Images.TotalSize,
			Reclaimable: result.Images.Reclaimable,
		},
		{
			Kind:        UsageContainers,
			Total:       result.Containers.TotalCount,
			Active:      result.Containers.ActiveCount,
			Size:        result.Containers.TotalSize,
			Reclaimable: result.Containers.Reclaimable,
		},
		{
			Kind:        UsageVolumes,
			Total:       result.Volumes.TotalCount,
			Active:      result.Volumes.ActiveCount,
			Size:        result.Volumes.TotalSize,
			Reclaimable: result.Volumes.Reclaimable,
		},
		{
			Kind:        UsageBuildCache,
			Total:       result.BuildCache.TotalCount,
			Active:      result.BuildCache.ActiveCount,
			Size:        result.BuildCache.TotalSize,
			Reclaimable: result.BuildCache.Reclaimable,
		},
	}, nil
}

// Prune removes unused Docker objects of the kinds named in params. It
// stops at the first kind that fails; what was removed before that stays
// removed and is in the report.
func (s *Service) Prune(ctx context.Context, serverID uuid.UUID, params PruneParams) (PruneReport, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return PruneReport{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()

	var report PruneReport

	// Containers go first: removing them is what frees images, volumes and
	// networks for the steps after.
	if params.Containers {
		result, err := docker.ContainerPrune(ctx, client.ContainerPruneOptions{})
		if err != nil {
			return report, classify(err, "pruning containers")
		}

		report.Containers = len(result.Report.ContainersDeleted)
		report.SpaceReclaimed += result.Report.SpaceReclaimed
	}

	if params.Images {
		filters := client.Filters{}
		if params.AllImages {
			filters.Add("dangling", "false")
		}

		result, err := docker.ImagePrune(ctx, client.ImagePruneOptions{Filters: filters})
		if err != nil {
			return report, classify(err, "pruning images")
		}

		report.Images = len(result.Report.ImagesDeleted)
		report.SpaceReclaimed += result.Report.SpaceReclaimed
	}

	if params.Volumes {
		result, err := docker.VolumePrune(ctx, client.VolumePruneOptions{All: true})
		if err != nil {
			return report, classify(err, "pruning volumes")
		}

		report.Volumes = len(result.Report.VolumesDeleted)
		report.SpaceReclaimed += result.Report.SpaceReclaimed
	}

	if params.Networks {
		result, err := docker.NetworkPrune(ctx, client.NetworkPruneOptions{})
		if err != nil {
			return report, classify(err, "pruning networks")
		}

		report.Networks = len(result.Report.NetworksDeleted)
	}

	if params.BuildCache {
		result, err := docker.BuildCachePrune(ctx, client.BuildCachePruneOptions{All: true})
		if err != nil {
			return report, classify(err, "pruning build cache")
		}

		report.SpaceReclaimed += result.Report.SpaceReclaimed
	}

	return report, nil
}
