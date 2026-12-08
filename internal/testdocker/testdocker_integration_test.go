//go:build integration

package testdocker_test

import (
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/testdocker"
)

func TestStart(t *testing.T) {
	t.Parallel()

	started := time.Now()

	daemon, err := testdocker.Start(t.Context())
	require.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, daemon.Stop()) })
	t.Logf("docker-in-docker was ready after %s", time.Since(started).Round(time.Millisecond))

	docker, err := client.New(client.WithHost(daemon.Host()))
	require.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, docker.Close()) })

	// A fresh daemon has no containers: this is not the machine's own.
	list, err := docker.ContainerList(t.Context(), client.ContainerListOptions{All: true})
	require.NoError(t, err)
	require.Empty(t, list.Items)
}
