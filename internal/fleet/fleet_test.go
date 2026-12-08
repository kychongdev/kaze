package fleet

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeRegistryHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		raw      string
		expected string
	}{
		{raw: "ghcr.io", expected: "ghcr.io"},
		{raw: "  GHCR.io  ", expected: "ghcr.io"},
		{raw: "https://registry.example.com/", expected: "registry.example.com"},
		{raw: "http://localhost:5000", expected: "localhost:5000"},
		{raw: "registry.example.com:8443", expected: "registry.example.com:8443"},
		{raw: "10.0.0.5:5000", expected: "10.0.0.5:5000"},
		{raw: "[::1]:5000", expected: "[::1]:5000"},
		// Every name people use for Docker Hub is the one Docker itself
		// puts in image names, so a login is found whatever was typed.
		{raw: "docker.io", expected: "docker.io"},
		{raw: "index.docker.io", expected: "docker.io"},
		{raw: "https://index.docker.io/", expected: "docker.io"},
		{raw: "registry-1.docker.io", expected: "docker.io"},
		{raw: "hub.docker.com", expected: "docker.io"},
	}

	for _, test := range tests {
		t.Run(test.raw, func(t *testing.T) {
			t.Parallel()

			host, err := NormalizeRegistryHost(test.raw)

			require.NoError(t, err)
			assert.Equal(t, test.expected, host)
		})
	}
}

func TestNormalizeRegistryHost_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: "   "},
		{name: "with a path", raw: "ghcr.io/acme"},
		// A pasted URL with a password in it must not end up as the host.
		{name: "with a login", raw: "user:pass@ghcr.io"},
		{name: "with a login and a port", raw: "https://user:pass@ghcr.io:443"},
		{name: "port is not a number", raw: "ghcr.io:https"},
		{name: "port out of range", raw: "ghcr.io:70000"},
		{name: "with a space", raw: "ghcr io"},
		{name: "with a query", raw: "ghcr.io?x=1"},
		{name: "too long", raw: strings.Repeat("a", 300) + ".io"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := NormalizeRegistryHost(test.raw)

			require.ErrorIs(t, err, ErrInvalidHost)
		})
	}
}

func TestNormalizeName(t *testing.T) {
	t.Parallel()

	name, err := normalizeName("  web-1  ")
	require.NoError(t, err)
	assert.Equal(t, "web-1", name)

	_, err = normalizeName("   ")
	require.ErrorIs(t, err, ErrInvalidName)

	_, err = normalizeName(strings.Repeat("n", 65))
	require.ErrorIs(t, err, ErrInvalidName)
}
