package docker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPort_IsPublic(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		port            Port
		expected        bool
		expectedBinding bool
	}{
		{
			name:            "not published",
			port:            Port{ContainerPort: 80, Protocol: "tcp"},
			expected:        false,
			expectedBinding: true,
		},
		{
			name:            "published on every ipv4 address",
			port:            Port{ContainerPort: 80, Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 8080},
			expected:        true,
			expectedBinding: true,
		},
		{
			name:            "published on every ipv6 address",
			port:            Port{ContainerPort: 80, Protocol: "tcp", HostIP: "::", HostPort: 8080},
			expected:        true,
			expectedBinding: true,
		},
		{
			// Docker binds to every address when none is given.
			name:            "published with no address",
			port:            Port{ContainerPort: 80, Protocol: "tcp", HostPort: 8080},
			expected:        true,
			expectedBinding: true,
		},
		{
			name:            "published on a lan address",
			port:            Port{ContainerPort: 80, Protocol: "tcp", HostIP: "192.168.1.10", HostPort: 8080},
			expected:        true,
			expectedBinding: true,
		},
		{
			name:            "published on loopback only",
			port:            Port{ContainerPort: 80, Protocol: "tcp", HostIP: "127.0.0.1", HostPort: 8080},
			expected:        false,
			expectedBinding: false,
		},
		{
			name:            "published on ipv6 loopback only",
			port:            Port{ContainerPort: 80, Protocol: "tcp", HostIP: "::1", HostPort: 8080},
			expected:        false,
			expectedBinding: false,
		},
		{
			// In a spec, host port 0 means "any free port": still open to all.
			name:            "any free port on every address",
			port:            Port{ContainerPort: 80, Protocol: "tcp", HostIP: "0.0.0.0"},
			expected:        false,
			expectedBinding: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, test.expected, test.port.IsPublic())
			assert.Equal(t, test.expectedBinding, test.port.IsPublicBinding())
		})
	}
}

func TestPortBindings(t *testing.T) {
	t.Parallel()

	exposed, bindings, err := portBindings([]Port{
		{ContainerPort: 80, HostIP: "127.0.0.1", HostPort: 8080},
		{ContainerPort: 80, Protocol: "tcp", HostPort: 8081},
		{ContainerPort: 53, Protocol: "udp"},
	})
	require.NoError(t, err)

	web := network.MustParsePort("80/tcp")
	dns := network.MustParsePort("53/udp")

	assert.Len(t, exposed, 2)
	assert.Contains(t, exposed, web)
	assert.Contains(t, exposed, dns)

	require.Len(t, bindings[web], 2)
	assert.Equal(t, "127.0.0.1", bindings[web][0].HostIP.String())
	assert.Equal(t, "8080", bindings[web][0].HostPort)
	assert.False(t, bindings[web][1].HostIP.IsValid(), "no address means every address")
	assert.Equal(t, "8081", bindings[web][1].HostPort)

	require.Len(t, bindings[dns], 1)
	assert.Empty(t, bindings[dns][0].HostPort, "host port 0 lets Docker pick one")
}

func TestPortBindings_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		port Port
	}{
		{name: "port zero", port: Port{ContainerPort: 0, Protocol: "tcp"}},
		{name: "unknown protocol", port: Port{ContainerPort: 80, Protocol: "icmp"}},
		{name: "host address is a name", port: Port{ContainerPort: 80, Protocol: "tcp", HostIP: "example.com"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := portBindings([]Port{test.port})

			requireKind(t, KindInvalid, err)
		})
	}
}

func TestToMounts_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		mount Mount
	}{
		{name: "unknown type", mount: Mount{Type: "tmpfs", Source: "data", Target: "/data"}},
		{name: "no source", mount: Mount{Type: MountVolume, Target: "/data"}},
		{name: "relative target", mount: Mount{Type: MountVolume, Source: "data", Target: "data"}},
		{name: "relative bind source", mount: Mount{Type: MountBind, Source: "data", Target: "/data"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := toMounts([]Mount{test.mount})

			requireKind(t, KindInvalid, err)
		})
	}
}

func TestToRestartPolicy(t *testing.T) {
	t.Parallel()

	policy, err := toRestartPolicy(RestartPolicy{})
	require.NoError(t, err)
	assert.Equal(t, container.RestartPolicyDisabled, policy.Name)

	policy, err = toRestartPolicy(RestartPolicy{Name: "on-failure", MaxRetries: 3})
	require.NoError(t, err)
	assert.Equal(t, container.RestartPolicyOnFailure, policy.Name)
	assert.Equal(t, 3, policy.MaximumRetryCount)

	_, err = toRestartPolicy(RestartPolicy{Name: "sometimes"})
	requireKind(t, KindInvalid, err)

	_, err = toRestartPolicy(RestartPolicy{Name: "on-failure", MaxRetries: -1})
	requireKind(t, KindInvalid, err)
}

func TestHideEnv(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{
		"Id": "abc",
		"SizeRw": 9007199254740993,
		"Config": {"Env": ["DB_PASSWORD=hunter2", "EMPTY=", "PATH=/usr/bin:/bin", "A=b=c"], "Image": "nginx"}
	}`)

	hidden, err := hideEnv(raw)
	require.NoError(t, err)

	text := string(hidden)
	assert.NotContains(t, text, "hunter2")
	assert.NotContains(t, text, "/usr/bin")
	assert.NotContains(t, text, "b=c")
	// A number too large for a float64 must come through digit for digit.
	assert.Contains(t, text, "9007199254740993")

	var document struct {
		ID     string `json:"Id"`
		Config struct {
			Env   []string
			Image string
		}
	}

	require.NoError(t, json.Unmarshal(hidden, &document))
	assert.Equal(t, "abc", document.ID)
	assert.Equal(t, "nginx", document.Config.Image)
	assert.Equal(t, []string{"DB_PASSWORD=********", "EMPTY=********", "PATH=********", "A=********"}, document.Config.Env)
}

func TestHideEnv_NoEnv(t *testing.T) {
	t.Parallel()

	hidden, err := hideEnv(json.RawMessage(`{"Id":"abc","Config":{"Env":null}}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"Id":"abc","Config":{"Env":null}}`, string(hidden))

	_, err = hideEnv(json.RawMessage(`not json`))
	require.Error(t, err)
}

func TestLineWriter(t *testing.T) {
	t.Parallel()

	var lines []LogLine

	writer := &lineWriter{stream: StreamStderr, emit: func(line LogLine) error {
		lines = append(lines, line)

		return nil
	}}

	// Lines arrive cut at any byte, and may end in \r\n.
	for _, chunk := range []string{"first li", "ne\nsecond\r\n", "\n", "last without newline"} {
		count, err := writer.Write([]byte(chunk))
		require.NoError(t, err)
		require.Equal(t, len(chunk), count)
	}

	require.NoError(t, writer.flush())
	require.NoError(t, writer.flush(), "a second flush has nothing left to emit")

	assert.Equal(t, []LogLine{
		{Stream: StreamStderr, Text: "first line"},
		{Stream: StreamStderr, Text: "second"},
		{Stream: StreamStderr, Text: ""},
		{Stream: StreamStderr, Text: "last without newline"},
	}, lines)
}

func TestLineWriter_LongLineIsCut(t *testing.T) {
	t.Parallel()

	var lines []LogLine

	writer := &lineWriter{stream: StreamStdout, emit: func(line LogLine) error {
		lines = append(lines, line)

		return nil
	}}

	// A program that never writes a newline must not make Kaze buffer
	// without limit.
	_, err := writer.Write([]byte(strings.Repeat("x", maxLogLine+10)))
	require.NoError(t, err)
	require.NoError(t, writer.flush())

	require.Len(t, lines, 2)
	assert.Len(t, lines[0].Text, maxLogLine)
	assert.Len(t, lines[1].Text, 10)
}

func TestLineWriter_EmitError(t *testing.T) {
	t.Parallel()

	errGone := errors.New("client went away")
	writer := &lineWriter{stream: StreamStdout, emit: func(LogLine) error { return errGone }}

	_, err := writer.Write([]byte("line\n"))

	require.ErrorIs(t, err, errGone)
}

func TestCPUPercent(t *testing.T) {
	t.Parallel()

	sample := container.StatsResponse{
		PreCPUStats: container.CPUStats{
			CPUUsage:    container.CPUUsage{TotalUsage: 1_000},
			SystemUsage: 10_000,
		},
		CPUStats: container.CPUStats{
			CPUUsage:    container.CPUUsage{TotalUsage: 1_500},
			SystemUsage: 12_000,
			OnlineCPUs:  4,
		},
	}

	// 500 of 2000 units on 4 cores is one whole core: 100%.
	assert.InDelta(t, 100.0, CPUPercent(sample), 0.001)

	first := container.StatsResponse{CPUStats: sample.CPUStats}
	assert.Zero(t, CPUPercent(first), "the first sample has nothing to compare with")
}

func TestMemoryUsed(t *testing.T) {
	t.Parallel()

	assert.Equal(t, uint64(700), MemoryUsed(container.MemoryStats{
		Usage: 1_000,
		Stats: map[string]uint64{"inactive_file": 300},
	}))
	assert.Equal(t, uint64(600), MemoryUsed(container.MemoryStats{
		Usage: 1_000,
		Stats: map[string]uint64{"total_inactive_file": 400},
	}))
	assert.Equal(t, uint64(1_000), MemoryUsed(container.MemoryStats{
		Usage: 1_000,
		Stats: map[string]uint64{"inactive_file": 5_000},
	}))
}

func TestDropImageDefaults(t *testing.T) {
	t.Parallel()

	image := &ocispec.ImageConfig{
		Env:        []string{"PATH=/usr/bin", "NGINX_VERSION=1.27"},
		Cmd:        []string{"nginx", "-g", "daemon off;"},
		Entrypoint: []string{"/docker-entrypoint.sh"},
		WorkingDir: "/app",
		User:       "nginx",
		StopSignal: "SIGQUIT",
		Labels:     map[string]string{"maintainer": "nginx", "version": "1"},
		Volumes:    map[string]struct{}{"/var/cache": {}},
	}

	config := &container.Config{
		Env:        []string{"PATH=/usr/bin", "NGINX_VERSION=1.27", "APP_MODE=prod"},
		Cmd:        []string{"nginx", "-g", "daemon off;"},
		Entrypoint: []string{"/docker-entrypoint.sh"},
		WorkingDir: "/app",
		User:       "nginx",
		StopSignal: "SIGQUIT",
		Labels:     map[string]string{"maintainer": "nginx", "version": "2", "team": "web"},
		Volumes:    map[string]struct{}{"/var/cache": {}, "/data": {}},
	}

	dropImageDefaults(config, image)

	assert.Equal(t, []string{"APP_MODE=prod"}, config.Env)
	assert.Nil(t, config.Cmd)
	assert.Nil(t, config.Entrypoint)
	assert.Empty(t, config.WorkingDir)
	assert.Empty(t, config.User)
	assert.Empty(t, config.StopSignal)
	// A label the user changed is theirs, even when the key is the image's.
	assert.Equal(t, map[string]string{"version": "2", "team": "web"}, config.Labels)
	assert.Equal(t, map[string]struct{}{"/data": {}}, config.Volumes)
}

func TestDropImageDefaults_KeepsWhatTheUserSet(t *testing.T) {
	t.Parallel()

	image := &ocispec.ImageConfig{Cmd: []string{"nginx"}, User: "nginx"}
	config := &container.Config{Cmd: []string{"nginx", "-T"}, User: "root"}

	dropImageDefaults(config, image)

	assert.Equal(t, []string{"nginx", "-T"}, config.Cmd)
	assert.Equal(t, "root", config.User)

	untouched := &container.Config{Cmd: []string{"nginx"}}
	dropImageDefaults(untouched, nil)
	assert.Equal(t, []string{"nginx"}, untouched.Cmd, "without the image nothing can be told apart")
}

func TestRegistryHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		image    string
		expected string
	}{
		{image: "nginx", expected: "docker.io"},
		{image: "nginx:1.27", expected: "docker.io"},
		{image: "library/nginx", expected: "docker.io"},
		{image: "ghcr.io/acme/api:v2", expected: "ghcr.io"},
		{image: "localhost:5000/app", expected: "localhost:5000"},
		{image: "registry.example.com:8443/team/app@sha256:" + strings.Repeat("a", 64), expected: "registry.example.com:8443"},
	}

	for _, test := range tests {
		t.Run(test.image, func(t *testing.T) {
			t.Parallel()

			host, err := RegistryHost(test.image)

			require.NoError(t, err)
			assert.Equal(t, test.expected, host)
		})
	}

	_, err := RegistryHost("Not A Name")
	requireKind(t, KindInvalid, err)
}

func TestEncodeAuth(t *testing.T) {
	t.Parallel()

	encoded, err := encodeAuth(nil)
	require.NoError(t, err)
	assert.Empty(t, encoded, "no login means an anonymous pull")

	encoded, err = encodeAuth(&RegistryAuth{Host: "ghcr.io", Username: "robot", Password: "s3cret"})
	require.NoError(t, err)
	assert.NotContains(t, encoded, "s3cret", "the header value is base64, not the bare password")
	assert.NotEmpty(t, encoded)
}

func TestClassify(t *testing.T) {
	t.Parallel()

	require.NoError(t, classify(nil, "doing"))

	notFound := classify(cerrdefs.ErrNotFound.WithMessage("Error response from daemon: No such container: web"), "doing")
	assert.Equal(t, "No such container: web", requireKind(t, KindNotFound, notFound))

	requireKind(t, KindConflict, classify(cerrdefs.ErrConflict, "doing"))
	requireKind(t, KindConflict, classify(cerrdefs.ErrAlreadyExists, "doing"))
	requireKind(t, KindInvalid, classify(cerrdefs.ErrInvalidArgument, "doing"))
	requireKind(t, KindFailed, classify(cerrdefs.ErrInternal, "doing"))

	// A cancelled request is not something to show as a Docker problem.
	cancelled := classify(context.Canceled, "listing containers")
	_, isDockerErr := errors.AsType[*Error](cancelled)
	assert.False(t, isDockerErr)
	require.ErrorIs(t, cancelled, context.Canceled)

	unexpected := classify(errors.New("boom"), "listing containers")
	_, isDockerErr = errors.AsType[*Error](unexpected)
	assert.False(t, isDockerErr)
	assert.EqualError(t, unexpected, "listing containers: boom")
}

func TestDirect_ServesOneServer(t *testing.T) {
	t.Parallel()

	serverID := uuid.New()

	// No daemon is contacted: making the client only parses the address.
	direct, err := NewDirect("tcp://127.0.0.1:1", serverID)
	require.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, direct.Close()) })

	dockerClient, err := direct.Client(t.Context(), serverID)
	require.NoError(t, err)
	assert.NotNil(t, dockerClient)

	// Another server must never be handed this daemon by mistake.
	_, err = direct.Client(t.Context(), uuid.New())
	require.ErrorIs(t, err, ErrOffline)
}

// requireKind checks that err is a docker Error of the given kind.
func requireKind(t *testing.T, kind ErrorKind, err error) (message string) {
	t.Helper()

	dockerErr, isDockerErr := errors.AsType[*Error](err)
	require.True(t, isDockerErr, "expected a docker.Error, got %v", err)
	require.Equal(t, kind, dockerErr.Kind)

	return dockerErr.Message
}

func TestLineRing(t *testing.T) {
	t.Parallel()

	texts := func(ring *lineRing) []string {
		var kept []string

		for _, line := range ring.lines() {
			kept = append(kept, line.Text)
		}

		return kept
	}

	t.Run("keeps the newest lines up to its size", func(t *testing.T) {
		t.Parallel()

		ring := newLineRing(3, 100)

		for _, text := range []string{"a", "b", "c", "d", "e"} {
			require.NoError(t, ring.add(LogLine{Text: text}))
		}

		assert.Equal(t, []string{"c", "d", "e"}, texts(ring))
		assert.False(t, ring.isOverBytes, "dropped for their number, not their size")
	})

	t.Run("keeps no more text than it may", func(t *testing.T) {
		t.Parallel()

		ring := newLineRing(10, 10)

		for _, text := range []string{"aaaa", "bbbb", "cccc", "dd"} {
			require.NoError(t, ring.add(LogLine{Text: text}))
		}

		// "aaaa" went when "cccc" came: twelve characters are too many.
		assert.Equal(t, []string{"bbbb", "cccc", "dd"}, texts(ring))
		assert.True(t, ring.isOverBytes)
		assert.Equal(t, 10, ring.bytes)
	})

	t.Run("keeps the newest line however long", func(t *testing.T) {
		t.Parallel()

		ring := newLineRing(10, 4)

		require.NoError(t, ring.add(LogLine{Text: "short"}))
		require.NoError(t, ring.add(LogLine{Text: "a line longer than the ring may keep"}))

		assert.Equal(t, []string{"a line longer than the ring may keep"}, texts(ring))
		assert.True(t, ring.isOverBytes)
	})

	t.Run("is empty before the first line", func(t *testing.T) {
		t.Parallel()

		assert.Empty(t, newLineRing(3, 100).lines())
	})
}
