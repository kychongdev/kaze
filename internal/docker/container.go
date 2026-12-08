package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const (
	// hiddenValue replaces environment values the caller may not see.
	hiddenValue = "********"

	// composeProjectLabel is set by Docker Compose on the containers of a
	// project.
	composeProjectLabel = "com.docker.compose.project"
)

// Mount types a container can be created with.
const (
	MountVolume = "volume"
	MountBind   = "bind"
)

// Port is one port of a container. In a list or an inspect result it says
// whether the port is published; in a ContainerSpec every Port is a
// publication.
type Port struct {
	ContainerPort uint16
	// Protocol is tcp, udp or sctp.
	Protocol string
	// HostIP is the host address the port is bound to. It is empty when the
	// port is not published, and the unspecified address (0.0.0.0 or ::)
	// when it is published on every address.
	HostIP string
	// HostPort is 0 when the port is not published. In a ContainerSpec, 0
	// asks Docker to pick a free port.
	HostPort uint16
}

// IsPublished reports whether the port is reachable from outside the
// container's network.
func (p Port) IsPublished() bool {
	return p.HostPort != 0
}

// IsPublic reports whether a published port is reachable from other
// machines: it is bound to every address, or to one that is not loopback.
func (p Port) IsPublic() bool {
	return p.IsPublished() && p.IsPublicBinding()
}

// IsPublicBinding reports whether the port's host address can be reached
// from other machines. It is the check for a Port in a ContainerSpec, where
// every port is a publication and HostPort 0 means "any free port".
func (p Port) IsPublicBinding() bool {
	addr, err := netip.ParseAddr(p.HostIP)
	if err != nil {
		// No address means Docker's default, which is every address.
		return true
	}

	return !addr.IsLoopback()
}

// Mount attaches a volume or a host directory to a container.
type Mount struct {
	// Type is MountVolume or MountBind.
	Type string
	// Source is the volume name, or the host path for a bind mount.
	Source string
	// Target is the path inside the container.
	Target     string
	IsReadOnly bool
}

// RestartPolicy says what Docker does when a container stops.
type RestartPolicy struct {
	// Name is no, always, unless-stopped or on-failure. Empty means no.
	Name string
	// MaxRetries applies to on-failure only.
	MaxRetries int
}

// Container is one container in a list.
type Container struct {
	ID      string
	Name    string
	Image   string
	ImageID string
	Command string
	// State is Docker's state word, such as running or exited.
	State string
	// Status is Docker's sentence, such as "Up 2 hours".
	Status    string
	CreatedAt time.Time
	Ports     []Port
	Labels    map[string]string
	// Project is the Compose project the container belongs to, if any.
	Project string
}

// ContainerSpec describes a container to create.
type ContainerSpec struct {
	Name  string
	Image string
	// Command and Entrypoint replace the image's own when not empty.
	Command    []string
	Entrypoint []string
	// Env holds KEY=VALUE entries.
	Env     []string
	Ports   []Port
	Mounts  []Mount
	Restart RestartPolicy
	Labels  map[string]string
	// Network is the network to join; empty means Docker's default bridge.
	Network string
	// ShouldStart starts the container after creating it.
	ShouldStart bool
	// Auth is the login for the image's registry, if the image is private.
	Auth *RegistryAuth
}

// Created is the result of creating a container.
type Created struct {
	ID       string
	Warnings []string
}

// RemoveParams says how to remove a container.
type RemoveParams struct {
	// Force removes the container even when it is running.
	Force bool
	// WithVolumes also removes the anonymous volumes of the container.
	WithVolumes bool
}

// Processes is the result of running ps inside a container.
type Processes struct {
	Titles []string
	Rows   [][]string
}

// ListContainers returns the containers of a server. Stopped ones are
// included only when all is true.
func (s *Service) ListContainers(ctx context.Context, serverID uuid.UUID, all bool) ([]Container, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ContainerList(ctx, client.ContainerListOptions{All: all})
	if err != nil {
		return nil, classify(err, "listing containers")
	}

	containers := make([]Container, 0, len(result.Items))
	for _, item := range result.Items {
		containers = append(containers, toContainer(item))
	}

	return containers, nil
}

// CreateContainer creates a container, pulling its image first when the
// server does not have it, and starts it when the spec says so.
func (s *Service) CreateContainer(ctx context.Context, serverID uuid.UUID, spec ContainerSpec) (Created, error) {
	options, err := createOptions(spec)
	if err != nil {
		return Created{}, err
	}

	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return Created{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()

	if err := ensureImage(ctx, docker, spec.Image, spec.Auth); err != nil {
		return Created{}, err
	}

	result, err := docker.ContainerCreate(ctx, options)
	if err != nil {
		return Created{}, classify(err, "creating container")
	}

	created := Created{ID: result.ID, Warnings: append([]string{}, result.Warnings...)}

	if !spec.ShouldStart {
		return created, nil
	}

	if _, err := docker.ContainerStart(ctx, result.ID, client.ContainerStartOptions{}); err != nil {
		// The container exists but did not start. It is kept, as Docker
		// itself does, so the user can read its logs or fix and start it.
		return created, classify(err, "starting container")
	}

	return created, nil
}

// InspectContainer returns Docker's full description of a container, as
// Docker's own JSON. The values of environment variables are replaced by a
// placeholder unless showEnv is true.
func (s *Service) InspectContainer(
	ctx context.Context,
	serverID uuid.UUID,
	containerID string,
	showEnv bool,
) (json.RawMessage, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return nil, classify(err, "inspecting container")
	}

	if showEnv {
		return result.Raw, nil
	}

	return hideEnv(result.Raw)
}

// RemoveContainer deletes a container.
func (s *Service) RemoveContainer(
	ctx context.Context,
	serverID uuid.UUID,
	containerID string,
	params RemoveParams,
) error {
	return s.containerCall(ctx, serverID, "removing container", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{
			Force:         params.Force,
			RemoveVolumes: params.WithVolumes,
		})

		return err
	})
}

// StartContainer starts a stopped container.
func (s *Service) StartContainer(ctx context.Context, serverID uuid.UUID, containerID string) error {
	return s.containerCall(ctx, serverID, "starting container", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ContainerStart(ctx, containerID, client.ContainerStartOptions{})

		return err
	})
}

// StopContainer stops a container. timeout is how many seconds Docker waits
// before killing it; nil uses the container's own setting.
func (s *Service) StopContainer(ctx context.Context, serverID uuid.UUID, containerID string, timeout *int) error {
	return s.containerCall(ctx, serverID, "stopping container", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ContainerStop(ctx, containerID, client.ContainerStopOptions{Timeout: timeout})

		return err
	})
}

// RestartContainer stops and starts a container. timeout works as in
// StopContainer.
func (s *Service) RestartContainer(ctx context.Context, serverID uuid.UUID, containerID string, timeout *int) error {
	return s.containerCall(ctx, serverID, "restarting container", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ContainerRestart(ctx, containerID, client.ContainerRestartOptions{Timeout: timeout})

		return err
	})
}

// KillContainer sends a signal to a container. An empty signal means
// SIGKILL.
func (s *Service) KillContainer(ctx context.Context, serverID uuid.UUID, containerID, signal string) error {
	return s.containerCall(ctx, serverID, "killing container", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ContainerKill(ctx, containerID, client.ContainerKillOptions{Signal: signal})

		return err
	})
}

// PauseContainer freezes the processes of a container.
func (s *Service) PauseContainer(ctx context.Context, serverID uuid.UUID, containerID string) error {
	return s.containerCall(ctx, serverID, "pausing container", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ContainerPause(ctx, containerID, client.ContainerPauseOptions{})

		return err
	})
}

// UnpauseContainer resumes a paused container.
func (s *Service) UnpauseContainer(ctx context.Context, serverID uuid.UUID, containerID string) error {
	return s.containerCall(ctx, serverID, "unpausing container", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ContainerUnpause(ctx, containerID, client.ContainerUnpauseOptions{})

		return err
	})
}

// RenameContainer gives a container a new name.
func (s *Service) RenameContainer(ctx context.Context, serverID uuid.UUID, containerID, name string) error {
	return s.containerCall(ctx, serverID, "renaming container", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ContainerRename(ctx, containerID, client.ContainerRenameOptions{NewName: name})

		return err
	})
}

// TopContainer lists the processes running inside a container.
func (s *Service) TopContainer(ctx context.Context, serverID uuid.UUID, containerID string) (Processes, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return Processes{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ContainerTop(ctx, containerID, client.ContainerTopOptions{})
	if err != nil {
		return Processes{}, classify(err, "listing container processes")
	}

	processes := Processes{Titles: result.Titles, Rows: result.Processes}
	if processes.Titles == nil {
		processes.Titles = []string{}
	}

	if processes.Rows == nil {
		processes.Rows = [][]string{}
	}

	return processes, nil
}

// containerCall runs one short Docker call on a server and classifies its
// error.
func (s *Service) containerCall(
	ctx context.Context,
	serverID uuid.UUID,
	doing string,
	call func(ctx context.Context, docker *client.Client) error,
) error {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	return classify(call(ctx, docker), doing)
}

// createOptions turns a spec into what the Docker client needs. It returns
// an *Error of KindInvalid for input Docker would reject or misread.
func createOptions(spec ContainerSpec) (client.ContainerCreateOptions, error) {
	if strings.TrimSpace(spec.Image) == "" {
		return client.ContainerCreateOptions{}, invalid("an image is required")
	}

	for _, entry := range spec.Env {
		if !isEnvEntry(entry) {
			return client.ContainerCreateOptions{}, invalid("environment entries must look like KEY=VALUE")
		}
	}

	exposed, bindings, err := portBindings(spec.Ports)
	if err != nil {
		return client.ContainerCreateOptions{}, err
	}

	mounts, err := toMounts(spec.Mounts)
	if err != nil {
		return client.ContainerCreateOptions{}, err
	}

	restart, err := toRestartPolicy(spec.Restart)
	if err != nil {
		return client.ContainerCreateOptions{}, err
	}

	return client.ContainerCreateOptions{
		Name: spec.Name,
		Config: &container.Config{
			Image:        spec.Image,
			Cmd:          spec.Command,
			Entrypoint:   spec.Entrypoint,
			Env:          spec.Env,
			Labels:       spec.Labels,
			ExposedPorts: exposed,
		},
		HostConfig: &container.HostConfig{
			PortBindings:  bindings,
			Mounts:        mounts,
			RestartPolicy: restart,
			NetworkMode:   container.NetworkMode(spec.Network),
		},
	}, nil
}

// isEnvEntry reports whether entry is KEY=VALUE with a non-empty key.
func isEnvEntry(entry string) bool {
	return strings.Index(entry, "=") > 0
}

// portBindings turns the publications of a spec into Docker's two maps.
func portBindings(ports []Port) (network.PortSet, network.PortMap, error) {
	exposed := network.PortSet{}
	bindings := network.PortMap{}

	for _, port := range ports {
		protocol := port.Protocol
		if protocol == "" {
			protocol = string(network.TCP)
		}

		isKnownProtocol := protocol == string(network.TCP) ||
			protocol == string(network.UDP) ||
			protocol == string(network.SCTP)

		containerPort, isValid := network.PortFrom(port.ContainerPort, network.IPProtocol(protocol))
		if !isValid || !isKnownProtocol || port.ContainerPort == 0 {
			return nil, nil, invalid("a port needs a number from 1 to 65535 and the protocol tcp, udp or sctp")
		}

		binding := network.PortBinding{}

		if port.HostIP != "" {
			addr, err := netip.ParseAddr(port.HostIP)
			if err != nil {
				return nil, nil, invalid("a port's host address must be an IP address")
			}

			binding.HostIP = addr
		}

		if port.HostPort != 0 {
			binding.HostPort = strconv.Itoa(int(port.HostPort))
		}

		exposed[containerPort] = struct{}{}
		bindings[containerPort] = append(bindings[containerPort], binding)
	}

	return exposed, bindings, nil
}

func toMounts(mounts []Mount) ([]mount.Mount, error) {
	result := make([]mount.Mount, 0, len(mounts))

	for _, item := range mounts {
		var kind mount.Type

		switch item.Type {
		case MountVolume:
			kind = mount.TypeVolume
		case MountBind:
			kind = mount.TypeBind
		default:
			return nil, invalid("a mount must be of type volume or bind")
		}

		isAbsoluteTarget := strings.HasPrefix(item.Target, "/")
		if item.Source == "" || !isAbsoluteTarget {
			return nil, invalid("a mount needs a source and an absolute path inside the container")
		}

		if kind == mount.TypeBind && !strings.HasPrefix(item.Source, "/") {
			return nil, invalid("a bind mount needs an absolute path on the server")
		}

		result = append(result, mount.Mount{
			Type:     kind,
			Source:   item.Source,
			Target:   item.Target,
			ReadOnly: item.IsReadOnly,
		})
	}

	return result, nil
}

func toRestartPolicy(policy RestartPolicy) (container.RestartPolicy, error) {
	mode := container.RestartPolicyMode(policy.Name)

	switch mode {
	case "":
		return container.RestartPolicy{Name: container.RestartPolicyDisabled}, nil
	case container.RestartPolicyDisabled, container.RestartPolicyAlways, container.RestartPolicyUnlessStopped:
		return container.RestartPolicy{Name: mode}, nil
	case container.RestartPolicyOnFailure:
		if policy.MaxRetries < 0 {
			return container.RestartPolicy{}, invalid("the restart retry count cannot be negative")
		}

		return container.RestartPolicy{Name: mode, MaximumRetryCount: policy.MaxRetries}, nil
	default:
		return container.RestartPolicy{}, invalid("the restart policy must be no, always, unless-stopped or on-failure")
	}
}

// hideEnv replaces the values of Config.Env in a container's inspect JSON.
// The rest of the document is passed through as Docker wrote it.
func hideEnv(raw json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	// Numbers are kept as written, so large IDs and sizes are not rounded.
	decoder.UseNumber()

	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("decoding container inspect result: %w", err)
	}

	config, _ := document["Config"].(map[string]any)
	if entries, hasEnv := config["Env"].([]any); hasEnv {
		for i, entry := range entries {
			text, _ := entry.(string)
			key, _, _ := strings.Cut(text, "=")
			entries[i] = key + "=" + hiddenValue
		}
	}

	hidden, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("encoding container inspect result: %w", err)
	}

	return hidden, nil
}

func toContainer(item container.Summary) Container {
	name := ""
	if len(item.Names) > 0 {
		name = strings.TrimPrefix(item.Names[0], "/")
	}

	labels := item.Labels
	if labels == nil {
		labels = map[string]string{}
	}

	ports := make([]Port, 0, len(item.Ports))
	for _, port := range item.Ports {
		ports = append(ports, toPort(port))
	}

	return Container{
		ID:        item.ID,
		Name:      name,
		Image:     item.Image,
		ImageID:   item.ImageID,
		Command:   item.Command,
		State:     string(item.State),
		Status:    item.Status,
		CreatedAt: time.Unix(item.Created, 0).UTC(),
		Ports:     ports,
		Labels:    labels,
		Project:   labels[composeProjectLabel],
	}
}

func toPort(port container.PortSummary) Port {
	result := Port{
		ContainerPort: port.PrivatePort,
		Protocol:      port.Type,
		HostPort:      port.PublicPort,
	}

	if port.PublicPort != 0 && port.IP.IsValid() {
		result.HostIP = port.IP.String()
	}

	return result
}
