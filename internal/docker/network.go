package docker

import (
	"context"
	"encoding/json"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// Network is one Docker network in a list.
type Network struct {
	ID         string
	Name       string
	Driver     string
	Scope      string
	IsInternal bool
	// Subnets are the address ranges of the network, in CIDR form.
	Subnets   []string
	CreatedAt time.Time
	Labels    map[string]string
}

// NetworkSpec describes a network to create.
type NetworkSpec struct {
	Name string
	// Driver is the network driver; empty means bridge.
	Driver string
	// IsInternal keeps the network's containers from reaching outside it.
	IsInternal bool
	// Subnet is an optional address range in CIDR form.
	Subnet string
	Labels map[string]string
}

// ListNetworks returns the networks of a server.
func (s *Service) ListNetworks(ctx context.Context, serverID uuid.UUID) ([]Network, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, classify(err, "listing networks")
	}

	networks := make([]Network, 0, len(result.Items))
	for _, item := range result.Items {
		networks = append(networks, toNetwork(item.Network))
	}

	return networks, nil
}

// CreateNetwork adds a network and returns its ID.
func (s *Service) CreateNetwork(ctx context.Context, serverID uuid.UUID, spec NetworkSpec) (string, error) {
	options := client.NetworkCreateOptions{
		Driver:   spec.Driver,
		Internal: spec.IsInternal,
		Labels:   spec.Labels,
	}

	if spec.Subnet != "" {
		subnet, err := netip.ParsePrefix(spec.Subnet)
		if err != nil {
			return "", invalid("the subnet must look like 172.30.0.0/24")
		}

		options.IPAM = &network.IPAM{Config: []network.IPAMConfig{{Subnet: subnet}}}
	}

	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.NetworkCreate(ctx, spec.Name, options)
	if err != nil {
		return "", classify(err, "creating network")
	}

	return result.ID, nil
}

// InspectNetwork returns Docker's full description of a network, including
// the containers attached to it.
func (s *Service) InspectNetwork(ctx context.Context, serverID uuid.UUID, networkID string) (json.RawMessage, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.NetworkInspect(ctx, networkID, client.NetworkInspectOptions{})
	if err != nil {
		return nil, classify(err, "inspecting network")
	}

	return result.Raw, nil
}

// RemoveNetwork deletes a network.
func (s *Service) RemoveNetwork(ctx context.Context, serverID uuid.UUID, networkID string) error {
	return s.containerCall(ctx, serverID, "removing network", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.NetworkRemove(ctx, networkID, client.NetworkRemoveOptions{})

		return err
	})
}

// ConnectNetwork attaches a container to a network.
func (s *Service) ConnectNetwork(ctx context.Context, serverID uuid.UUID, networkID, containerID string) error {
	return s.containerCall(ctx, serverID, "connecting network", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.NetworkConnect(ctx, networkID, client.NetworkConnectOptions{Container: containerID})

		return err
	})
}

// DisconnectNetwork detaches a container from a network. force does it
// even when the container is gone or not responding.
func (s *Service) DisconnectNetwork(
	ctx context.Context,
	serverID uuid.UUID,
	networkID, containerID string,
	force bool,
) error {
	return s.containerCall(ctx, serverID, "disconnecting network", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.NetworkDisconnect(ctx, networkID, client.NetworkDisconnectOptions{
			Container: containerID,
			Force:     force,
		})

		return err
	})
}

func toNetwork(item network.Network) Network {
	labels := item.Labels
	if labels == nil {
		labels = map[string]string{}
	}

	subnets := make([]string, 0, len(item.IPAM.Config))

	for _, config := range item.IPAM.Config {
		if config.Subnet.IsValid() {
			subnets = append(subnets, config.Subnet.String())
		}
	}

	return Network{
		ID:         item.ID,
		Name:       item.Name,
		Driver:     item.Driver,
		Scope:      item.Scope,
		IsInternal: item.Internal,
		Subnets:    subnets,
		CreatedAt:  item.Created.UTC(),
		Labels:     labels,
	}
}
