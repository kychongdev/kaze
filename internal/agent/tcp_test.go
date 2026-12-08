package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// fakeDockerAPI answers the two questions the agent asks Docker: "are you
// there" and "where is this container". It knows the given containers.
func fakeDockerAPI(t *testing.T, containers map[string]container.InspectResponse) (host string) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.44")
		w.Header().Set("Ostype", "linux")

		if strings.HasSuffix(r.URL.Path, "/_ping") {
			_, _ = io.WriteString(w, "OK")

			return
		}

		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		isInspect := len(parts) >= 3 && parts[len(parts)-3] == "containers" && parts[len(parts)-1] == "json"

		inspected, isKnown := containers[parts[max(len(parts)-2, 0)]]
		if !isInspect || !isKnown {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such container"}`)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(inspected)
	}))
	t.Cleanup(server.Close)

	return "tcp://" + server.Listener.Addr().String()
}

// running describes a running container with one address.
func running(address string) container.InspectResponse {
	return container.InspectResponse{
		State:      &container.State{Running: true},
		HostConfig: &container.HostConfig{NetworkMode: "bridge"},
		NetworkSettings: &container.NetworkSettings{
			Networks: map[string]*network.EndpointSettings{"bridge": {IPAddress: netip.MustParseAddr(address)}},
		},
	}
}

// echoServer stands in for a web app in a container: it sends back what it
// reads. It returns the port it listens on.
func echoServer(t *testing.T) uint16 {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				_, _ = io.Copy(conn, conn)
			}()
		}
	}()

	return portOf(t, listener)
}

// portOf returns the port a listener of a test listens on.
func portOf(t *testing.T, listener net.Listener) uint16 {
	t.Helper()

	address, err := netip.ParseAddrPort(listener.Addr().String())
	require.NoError(t, err)

	return address.Port()
}

func TestAgent_TCP_ReachesAContainerPort(t *testing.T) {
	t.Parallel()

	port := echoServer(t)
	kaze := newFakeKaze(t)
	startAgent(t, kaze, fakeDockerAPI(t, map[string]container.InspectResponse{"web": running("127.0.0.1")}))

	conn, err := kaze.nextSession().Open(t.Context(), tunnel.StreamTCP, tunnel.TCPHeader{Container: "web", Port: port})
	require.NoError(t, err)

	defer func() { _ = conn.Close() }()

	require.NoError(t, conn.SetDeadline(time.Now().Add(waitFor)))

	_, err = io.WriteString(conn, "GET / HTTP/1.1\r\n")
	require.NoError(t, err)

	reply := make([]byte, len("GET / HTTP/1.1\r\n"))
	_, err = io.ReadFull(conn, reply)
	require.NoError(t, err)
	assert.Equal(t, "GET / HTTP/1.1\r\n", string(reply))
}

func TestAgent_TCP_Refusals(t *testing.T) {
	t.Parallel()

	stopped := running("127.0.0.1")
	stopped.State.Running = false

	unreachable := running("127.0.0.1")
	unreachable.NetworkSettings.Networks = map[string]*network.EndpointSettings{"none": {}}

	// A port nothing listens on: taken from a listener that is closed again.
	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	closedPort := portOf(t, listener)
	require.NoError(t, listener.Close())

	docker := fakeDockerAPI(t, map[string]container.InspectResponse{
		"web":         running("127.0.0.1"),
		"stopped":     stopped,
		"unreachable": unreachable,
	})

	kaze := newFakeKaze(t)
	startAgent(t, kaze, docker)

	session := kaze.nextSession()

	tests := []struct {
		name     string
		header   any
		expected string
	}{
		{name: "no header", header: nil, expected: "missing or not valid"},
		{name: "no port", header: tunnel.TCPHeader{Container: "web"}, expected: "missing or not valid"},
		// security: Kaze names a container, never an address.
		{name: "an address instead of a container", header: tunnel.TCPHeader{Container: "10.0.0.1:22", Port: 22}, expected: "missing or not valid"},
		{name: "a path instead of a container", header: tunnel.TCPHeader{Container: "../../etc", Port: 80}, expected: "missing or not valid"},
		{name: "unknown container", header: tunnel.TCPHeader{Container: "ghost", Port: 80}, expected: reasonNoContainer},
		{name: "stopped container", header: tunnel.TCPHeader{Container: "stopped", Port: 80}, expected: reasonNotRunning},
		{name: "no address", header: tunnel.TCPHeader{Container: "unreachable", Port: 80}, expected: reasonNoAddress},
		{name: "nothing listens", header: tunnel.TCPHeader{Container: "web", Port: closedPort}, expected: reasonNoAnswer},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := session.Open(t.Context(), tunnel.StreamTCP, tt.header)

			refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
			require.True(t, isRefused, "got %v", err)
			assert.Contains(t, refused.Reason, tt.expected)
		})
	}
}

func TestAgent_TCP_DockerDown(t *testing.T) {
	t.Parallel()

	// Nothing listens where the agent expects Docker.
	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	nowhere := "tcp://" + listener.Addr().String()
	require.NoError(t, listener.Close())

	kaze := newFakeKaze(t)
	startAgent(t, kaze, nowhere)

	_, err = kaze.nextSession().Open(t.Context(), tunnel.StreamTCP, tunnel.TCPHeader{Container: "web", Port: 80})

	refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.Contains(t, refused.Reason, "Docker is not reachable")
}

func TestAddressOf(t *testing.T) {
	t.Parallel()

	onHost := running("10.0.0.9")
	onHost.HostConfig.NetworkMode = "host"

	address, reason := addressOf(onHost)
	assert.Empty(t, reason)
	assert.Equal(t, "127.0.0.1", address.String(), "a container on the host's network listens on the host")

	// With several networks the choice must not change between calls.
	several := running("10.0.0.9")
	several.NetworkSettings.Networks = map[string]*network.EndpointSettings{
		"zeta":  {IPAddress: netip.MustParseAddr("10.0.3.3")},
		"alpha": {IPAddress: netip.MustParseAddr("10.0.1.1")},
		"empty": {},
		"nil":   nil,
	}

	for range 20 {
		address, reason = addressOf(several)
		assert.Empty(t, reason)
		assert.Equal(t, "10.0.1.1", address.String())
	}

	_, reason = addressOf(container.InspectResponse{})
	assert.Equal(t, reasonNotRunning, reason)

	_, reason = addressOf(container.InspectResponse{State: &container.State{Running: true}})
	assert.Equal(t, reasonNoAddress, reason)
}

func TestTCPHeader_IsValid(t *testing.T) {
	t.Parallel()

	assert.True(t, tunnel.TCPHeader{Container: "web-1", Port: 80}.IsValid())
	assert.True(t, tunnel.TCPHeader{Container: strings.Repeat("a", 64), Port: 65535}.IsValid())
	assert.False(t, tunnel.TCPHeader{Container: "web", Port: 0}.IsValid())
	assert.False(t, tunnel.TCPHeader{Container: "", Port: 80}.IsValid())
	assert.False(t, tunnel.TCPHeader{Container: "host:22", Port: 22}.IsValid())
	assert.False(t, tunnel.TCPHeader{Container: "a/b", Port: 80}.IsValid())
}
