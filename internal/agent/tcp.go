package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// inspectTimeout bounds asking Docker where a container is.
	inspectTimeout = 10 * time.Second
	// containerDialTimeout bounds connecting to a container's port.
	containerDialTimeout = 10 * time.Second
)

// localhost is where a container that shares the server's network listens.
var localhost = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// Reasons a tcp stream is refused. Kaze shows them to whoever opened the
// preview, so they say what is wrong in plain words and nothing else.
const (
	reasonNoContainer = "There is no such container on this server."
	reasonNotRunning  = "The container is not running."
	reasonNoAddress   = "The container has no network address this server can reach."
	reasonNoAnswer    = "Nothing answers on that port of the container."
)

// serveTCP connects one stream to a port of a container and copies bytes
// both ways. Preview URLs reach web apps in containers this way.
//
// security: Kaze names a container, never an address. The agent asks Docker
// where that container is and connects only there, so a stream cannot be
// pointed at another machine in the server's network.
func (a *Agent) serveTCP(ctx context.Context, stream *tunnel.Incoming) {
	var header tunnel.TCPHeader
	if err := json.Unmarshal(stream.Header, &header); err != nil || !header.IsValid() {
		a.refuse(ctx, stream, "The container or the port is missing or not valid.")

		return
	}

	address, reason := a.containerAddress(ctx, header.Container)
	if reason != "" {
		a.refuse(ctx, stream, reason)

		return
	}

	dialer := net.Dialer{Timeout: containerDialTimeout}

	target, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(address.String(), strconv.Itoa(int(header.Port))))
	if err != nil {
		a.refuse(ctx, stream, reasonNoAnswer)

		return
	}

	defer func() { _ = target.Close() }()

	kaze, err := stream.Accept()
	if err != nil {
		a.logger.DebugContext(ctx, "accepting tcp stream", slog.Any("error", err))

		return
	}

	pipe(ctx, kaze, target)
}

// containerAddress asks Docker where a container can be reached from this
// server. reason is empty when an address was found, and otherwise says
// why there is none.
func (a *Agent) containerAddress(ctx context.Context, ref string) (address netip.Addr, reason string) {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()

	result, err := a.docker.ContainerInspect(ctx, ref, client.ContainerInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return netip.Addr{}, reasonNoContainer
		}

		a.logger.WarnContext(ctx, "asking docker for a container's address", slog.Any("error", err))

		return netip.Addr{}, "Docker is not reachable on this server. Is it running?"
	}

	return addressOf(result.Container)
}

// addressOf picks the address of a running container.
func addressOf(inspected container.InspectResponse) (address netip.Addr, reason string) {
	if inspected.State == nil || !inspected.State.Running {
		return netip.Addr{}, reasonNotRunning
	}

	// A container on the host's own network listens on the host itself.
	if inspected.HostConfig != nil && inspected.HostConfig.NetworkMode.IsHost() {
		return localhost, ""
	}

	if inspected.NetworkSettings == nil {
		return netip.Addr{}, reasonNoAddress
	}

	// A container can be on several networks. The order of a map changes
	// from call to call, so the networks are tried by name.
	names := make([]string, 0, len(inspected.NetworkSettings.Networks))
	for name := range inspected.NetworkSettings.Networks {
		names = append(names, name)
	}

	slices.Sort(names)

	for _, name := range names {
		endpoint := inspected.NetworkSettings.Networks[name]
		if endpoint != nil && endpoint.IPAddress.IsValid() {
			return endpoint.IPAddress, ""
		}
	}

	return netip.Addr{}, reasonNoAddress
}

// newDockerClient returns the client the agent itself asks Docker with.
// Kaze's own Docker calls do not use it: they are piped through as bytes.
func newDockerClient(network, address string) (*client.Client, error) {
	docker, err := client.New(client.WithHost(network + "://" + address))
	if err != nil {
		return nil, errors.Join(ErrInvalidConfig, err)
	}

	return docker, nil
}
