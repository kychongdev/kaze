package api

import (
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
)

// This file turns servers, registries and Docker objects into the JSON
// shapes of api/openapi.yaml, and request bodies into what package docker
// takes. Lists are always non-nil, so they are sent as [] and never as null.

// toAPIServer adds what only the hub knows, whether the server can be
// reached right now, to what is stored about it. openTerminals is how many
// terminals are open on it.
func (s *Server) toAPIServer(server fleet.Server, openTerminals int) openapi.Server {
	status := openapi.ServerStatusOffline

	switch s.hub.Status(server.ID) {
	case hub.StatusOnline:
		status = openapi.ServerStatusOnline
	case hub.StatusOutdated:
		status = openapi.ServerStatusAgentOutdated
	case hub.StatusOffline, hub.StatusUnknown:
	}

	// A server whose clock is off sends samples Kaze cannot use. Saying so
	// here is what keeps "no metrics" from being a riddle.
	var clockAhead *int

	if ahead, isOff := s.metrics.ClockAhead(server.ID); isOff {
		clockAhead = new(int(ahead.Round(time.Second).Seconds()))
	}

	return openapi.Server{
		ClockAheadSeconds: clockAhead,
		Id:                server.ID,
		GroupId:           server.GroupID,
		Name:              server.Name,
		Status:            status,
		Hostname:          server.Hostname,
		Os:                server.OS,
		Arch:              server.Arch,
		Kernel:            server.Kernel,
		AgentVersion:      server.AgentVersion,
		DockerVersion:     server.DockerVersion,
		IsKazeHost:        server.IsKazeHost,
		KeepsTerminals:    s.terminal.KeepsShells(server.ID),
		// Rebooting Kaze's own server would take Kaze down with it.
		CanReboot:           !server.IsKazeHost && s.reboots.CanReboot(server.ID),
		ConnectedSince:      s.connectedSince(server.ID),
		OpenTerminals:       openTerminals,
		TerminalIdleMinutes: s.defaultIdleMinutes(),
		LastSeenAt:          server.LastSeenAt,
		CreatedAt:           server.CreatedAt,
	}
}

// connectedSince is when the server's agent connected, or nil while it is
// not connected.
func (s *Server) connectedSince(serverID uuid.UUID) *time.Time {
	since, isConnected := s.hub.ConnectedSince(serverID)
	if !isConnected {
		return nil
	}

	return &since
}

func toAPIRegistry(registry fleet.Registry) openapi.Registry {
	return openapi.Registry{
		Id:        registry.ID,
		GroupId:   registry.GroupID,
		Name:      registry.Name,
		Host:      registry.Host,
		Username:  registry.Username,
		UpdatedAt: registry.UpdatedAt,
	}
}

func toAPIContainer(container docker.Container) openapi.Container {
	ports := make([]openapi.Port, 0, len(container.Ports))
	for _, port := range container.Ports {
		ports = append(ports, toAPIPort(port))
	}

	return openapi.Container{
		Id:        container.ID,
		Name:      container.Name,
		Image:     container.Image,
		ImageId:   container.ImageID,
		Command:   container.Command,
		State:     container.State,
		Status:    container.Status,
		CreatedAt: container.CreatedAt,
		Ports:     ports,
		Labels:    container.Labels,
		Project:   container.Project,
	}
}

func toAPIPort(port docker.Port) openapi.Port {
	result := openapi.Port{
		ContainerPort: int(port.ContainerPort),
		Protocol:      openapi.PortProtocol(port.Protocol),
	}

	if port.IsPublished() {
		hostPort := int(port.HostPort)
		result.HostPort = &hostPort
		result.HostIp = &port.HostIP
	}

	return result
}

func toAPICreated(created docker.Created, extraWarnings []string) openapi.ContainerCreated {
	warnings := make([]string, 0, len(created.Warnings)+len(extraWarnings))
	warnings = append(warnings, extraWarnings...)
	warnings = append(warnings, created.Warnings...)

	return openapi.ContainerCreated{Id: created.ID, Warnings: warnings}
}

func toAPIImage(image docker.Image) openapi.Image {
	return openapi.Image{
		Id:         image.ID,
		Tags:       image.Tags,
		Digests:    image.Digests,
		Size:       image.Size,
		CreatedAt:  image.CreatedAt,
		Containers: image.Containers,
		Labels:     image.Labels,
	}
}

func toAPIRemovedImages(removed []docker.RemovedImage) []openapi.RemovedImage {
	result := make([]openapi.RemovedImage, 0, len(removed))

	for _, item := range removed {
		entry := openapi.RemovedImage{}

		if item.Untagged != "" {
			entry.Untagged = &item.Untagged
		}

		if item.Deleted != "" {
			entry.Deleted = &item.Deleted
		}

		result = append(result, entry)
	}

	return result
}

func toAPIVolume(volume docker.Volume) openapi.Volume {
	return openapi.Volume{
		Name:       volume.Name,
		Driver:     volume.Driver,
		Mountpoint: volume.Mountpoint,
		Scope:      volume.Scope,
		CreatedAt:  volume.CreatedAt,
		Labels:     volume.Labels,
	}
}

func toAPINetwork(network docker.Network) openapi.Network {
	return openapi.Network{
		Id:        network.ID,
		Name:      network.Name,
		Driver:    network.Driver,
		Scope:     network.Scope,
		Internal:  network.IsInternal,
		Subnets:   network.Subnets,
		CreatedAt: network.CreatedAt,
		Labels:    network.Labels,
	}
}

func toAPIPruneReport(report docker.PruneReport) openapi.PruneReport {
	return openapi.PruneReport{
		Containers:     report.Containers,
		Images:         report.Images,
		Volumes:        report.Volumes,
		Networks:       report.Networks,
		SpaceReclaimed: toInt64(report.SpaceReclaimed),
	}
}

func toAPIStats(stats docker.Stats) openapi.ContainerStats {
	return openapi.ContainerStats{
		At:          stats.At,
		CpuPercent:  float32(stats.CPUPercent),
		MemoryUsed:  toInt64(stats.MemoryUsed),
		MemoryLimit: toInt64(stats.MemoryLimit),
		NetworkRx:   toInt64(stats.NetworkRx),
		NetworkTx:   toInt64(stats.NetworkTx),
		BlockRead:   toInt64(stats.BlockRead),
		BlockWrite:  toInt64(stats.BlockWrite),
		Processes:   toInt64(stats.Processes),
	}
}

func toAPIEvent(event docker.Event) openapi.DockerEvent {
	return openapi.DockerEvent{
		At:         event.At,
		Type:       event.Type,
		Action:     event.Action,
		Id:         event.ID,
		Attributes: event.Attributes,
	}
}

// fromAPIPorts turns the ports of a request into publications.
func fromAPIPorts(ports *[]openapi.Port) []docker.Port {
	if ports == nil {
		return nil
	}

	result := make([]docker.Port, 0, len(*ports))

	for _, port := range *ports {
		result = append(result, docker.Port{
			ContainerPort: toPortNumber(port.ContainerPort),
			Protocol:      string(port.Protocol),
			HostIP:        valueOr(port.HostIp, ""),
			HostPort:      toPortNumber(valueOr(port.HostPort, 0)),
		})
	}

	return result
}

func fromAPIMounts(mounts *[]openapi.Mount) []docker.Mount {
	if mounts == nil {
		return nil
	}

	result := make([]docker.Mount, 0, len(*mounts))

	for _, mount := range *mounts {
		result = append(result, docker.Mount{
			Type:       string(mount.Type),
			Source:     mount.Source,
			Target:     mount.Target,
			IsReadOnly: valueOr(mount.ReadOnly, false),
		})
	}

	return result
}

func fromAPIRestartPolicy(policy *openapi.RestartPolicy) docker.RestartPolicy {
	if policy == nil {
		return docker.RestartPolicy{}
	}

	return docker.RestartPolicy{
		Name:       string(policy.Name),
		MaxRetries: valueOr(policy.MaxRetries, 0),
	}
}

func fromAPIContainerSpec(body openapi.ContainerSpec) docker.ContainerSpec {
	return docker.ContainerSpec{
		Name:        valueOr(body.Name, ""),
		Image:       body.Image,
		Command:     valueOr(body.Command, nil),
		Entrypoint:  valueOr(body.Entrypoint, nil),
		Env:         valueOr(body.Env, nil),
		Ports:       fromAPIPorts(body.Ports),
		Mounts:      fromAPIMounts(body.Mounts),
		Restart:     fromAPIRestartPolicy(body.RestartPolicy),
		Labels:      valueOr(body.Labels, nil),
		Network:     valueOr(body.Network, ""),
		ShouldStart: valueOr(body.Start, true),
	}
}

func fromAPIContainerEdit(body openapi.ContainerEdit) docker.Edit {
	edit := docker.Edit{Image: body.Image, Env: body.Env}

	if body.Ports != nil {
		ports := fromAPIPorts(body.Ports)
		edit.Ports = &ports
	}

	if body.Mounts != nil {
		mounts := fromAPIMounts(body.Mounts)
		edit.Mounts = &mounts
	}

	if body.RestartPolicy != nil {
		restart := fromAPIRestartPolicy(body.RestartPolicy)
		edit.Restart = &restart
	}

	return edit
}

// toInt64 converts a byte or object count for JSON. Counts never get near
// the limit; clamping only makes the conversion safe.
func toInt64(value uint64) int64 {
	if value > math.MaxInt64 {
		return math.MaxInt64
	}

	return int64(value)
}

// toPortNumber converts a port from a request. The OpenAPI spec already
// limits it to 0..65535; anything else becomes 0, which package docker
// rejects as a container port.
func toPortNumber(value int) uint16 {
	if value < 0 || value > math.MaxUint16 {
		return 0
	}

	return uint16(value)
}
