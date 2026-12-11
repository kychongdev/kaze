//go:build integration

package containerwatch

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/testdocker"
)

// testImage is small and has a shell, which is all the tests need.
const testImage = "busybox:1.37"

const (
	waitFor   = 30 * time.Second
	waitCheck = 100 * time.Millisecond
)

// daemon is a Docker daemon of the tests' own, never the machine's.
var daemon *testdocker.Daemon

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	started, err := testdocker.Start(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting test docker daemon:", err)

		return 1
	}

	defer func() {
		if err := started.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "stopping test docker daemon:", err)
		}
	}()

	daemon = started

	return m.Run()
}

type oneServer struct{ id uuid.UUID }

func (o oneServer) ListServers(context.Context, access.Scope) ([]fleet.Server, error) {
	return []fleet.Server{{ID: o.id, Name: "web-1"}}, nil
}

// connected is a server whose agent connected once and stays.
type connected struct {
	direct *docker.Direct
	since  time.Time
}

func (c connected) ConnectedSince(uuid.UUID) (time.Time, bool) { return c.since, true }

func (c connected) Client(ctx context.Context, serverID uuid.UUID) (*client.Client, error) {
	return c.direct.Client(ctx, serverID)
}

type noReboots struct{}

func (noReboots) RebootedWithin(uuid.UUID, time.Duration) bool { return false }

func TestWatcher_FollowsDocker(t *testing.T) {
	t.Parallel()

	serverID := uuid.New()

	direct, err := docker.NewDirect(daemon.Host(), serverID)
	require.NoError(t, err)

	t.Cleanup(func() { assert.NoError(t, direct.Close()) })

	containers := docker.New(direct)
	watcher := New(oneServer{id: serverID}, connected{direct: direct, since: time.Now()}, noReboots{}, slog.New(slog.DiscardHandler))

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		watcher.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	require.Eventually(t, func() bool {
		_, isLive, isKnown := watcher.Containers(serverID)

		return isLive && isKnown
	}, waitFor, waitCheck, "the containers are listed once the agent is there")

	run := func(name, command, restart string) string {
		created, err := containers.CreateContainer(t.Context(), serverID, docker.ContainerSpec{
			Name: name, Image: testImage, Command: []string{"sh", "-c", command},
			Restart:     docker.RestartPolicy{Name: restart},
			Labels:      map[string]string{projectLabel: "shop"},
			ShouldStart: true,
		})
		require.NoError(t, err)

		return created.ID
	}

	find := func(name string) (Container, bool) {
		items, _, _ := watcher.Containers(serverID)
		for _, item := range items {
			if item.Name == name {
				return item, true
			}
		}

		return Container{}, false
	}

	crashID := run("crash", "sleep 0.3; exit 3", "no")
	stopID := run("stopped", `trap "exit 0" TERM; while :; do sleep 0.1; done`, "no")
	run("loop", "exit 1", "always")

	require.Eventually(t, func() bool {
		item, found := find("crash")

		return found && item.HasCrashed
	}, waitFor, waitCheck, "a container that exits with an error has crashed")

	crash, _ := find("crash")
	assert.Equal(t, 3, crash.ExitCode)
	assert.Equal(t, "shop", crash.Project)
	assert.False(t, crash.EndedAt.IsZero())

	require.NoError(t, containers.StopContainer(t.Context(), serverID, stopID, new(5)))
	require.Eventually(t, func() bool {
		item, found := find("stopped")

		return found && !item.IsRunning
	}, waitFor, waitCheck)

	stopped, _ := find("stopped")
	assert.False(t, stopped.HasCrashed, "a stop that was asked for is no crash")

	require.Eventually(t, func() bool { return watcher.RestartLoops(serverID)["loop"] }, waitFor, waitCheck,
		"a container that keeps restarting is marked")

	require.NoError(t, containers.RemoveContainer(t.Context(), serverID, crashID, docker.RemoveParams{}))
	require.Eventually(t, func() bool {
		item, found := find("crash")

		return found && item.IsRemoved && !item.HasCrashed
	}, waitFor, waitCheck, "a removed container stays a while, removed")

	require.NoError(t, containers.RemoveContainer(t.Context(), serverID, "loop", docker.RemoveParams{Force: true}))
}
