//go:build integration

package agent

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/bucket"
	"github.com/kychongdev/kaze/internal/testdocker"
	"github.com/kychongdev/kaze/internal/tests3"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const testHelperImage = "busybox:1.37"

func TestBackupAndRestore(t *testing.T) { //nolint:paralleltest // each step uses what the one before made
	ctx := t.Context()

	daemon, err := testdocker.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = daemon.Stop() })

	s3, err := tests3.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s3.Stop() })

	storage, err := s3.Bucket(ctx, "backups")
	require.NoError(t, err)

	agent, err := New(Config{
		ServerURL:  "http://127.0.0.1:1",
		ServerID:   uuid.New(),
		Credential: testCredential,
		DockerHost: daemon.Host(),
	}, "test", slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	docker := agent.docker
	identity, recipient, err := bucket.NewKey()
	require.NoError(t, err)

	require.NoError(t, agent.ensureImage(ctx, testHelperImage))

	_, err = docker.VolumeCreate(ctx, client.VolumeCreateOptions{Name: "shop_db"})
	require.NoError(t, err)
	runIn(t, docker, "shop_db", "echo hello > /v/a.txt && mkdir /v/sub && echo deep > /v/sub/b.txt && chown 999:999 /v/a.txt")

	// The "database": a running container that uses the volume.
	db := startUser(t, docker, "shop-db-1", "shop_db")

	header := func(mode string, keys ...string) tunnel.BackupHeader {
		volumes := make([]tunnel.BackupVolume, 0, len(keys))
		for _, volume := range keys {
			volumes = append(volumes, tunnel.BackupVolume{Volume: volume, Key: "kaze/s1/" + volume + "/" + mode + bucket.Extension})
		}

		return tunnel.BackupHeader{Storage: storage, Recipient: recipient, Volumes: volumes, Mode: mode, HelperImage: testHelperImage}
	}

	// Stop the containers while copying.
	{
		result := agent.backup(ctx, header(tunnel.BackupStopContainers, "shop_db"))
		require.Empty(t, result.Error)
		require.Len(t, result.Volumes, 1)
		assert.Empty(t, result.Volumes[0].Error)
		assert.Positive(t, result.Volumes[0].Size)
		assert.True(t, isRunning(t, docker, db), "started again")

		keys, err := s3.Keys(ctx, "backups", "kaze/s1/")
		require.NoError(t, err)
		assert.Contains(t, keys, "kaze/s1/shop_db/stop"+bucket.Extension)
	}

	// Run a command first.
	{
		backup := header(tunnel.BackupRunCommand, "shop_db")
		backup.Container, backup.Command = "shop-db-1", "echo dumped > /v/dump.sql"

		result := agent.backup(ctx, backup)
		require.Empty(t, result.Error)
		assert.Empty(t, result.Volumes[0].Error)

		backup.Command = "echo the disk is full >&2; exit 3"
		result = agent.backup(ctx, backup)
		assert.Contains(t, result.Error, "exited with code 3: the disk is full")
		assert.Empty(t, result.Volumes, "nothing copied after a failed command")
	}

	// A volume that is not there.
	{
		result := agent.backup(ctx, header(tunnel.BackupWhileRunning, "shop_db", "gone"))
		require.Empty(t, result.Error)
		require.Len(t, result.Volumes, 2)
		assert.Empty(t, result.Volumes[0].Error)
		assert.Contains(t, result.Volumes[1].Error, "no volume named gone")
	}

	restore := tunnel.RestoreHeader{
		Storage:     storage,
		Identity:    identity,
		Key:         "kaze/s1/shop_db/command" + bucket.Extension,
		Volume:      "restored",
		HelperImage: testHelperImage,
	}

	// Restore into a new volume.
	{
		result := agent.restore(ctx, restore)
		require.Empty(t, result.Error)
		assert.Positive(t, result.Size)

		assert.Equal(t, "hello\ndeep\ndumped\n999\n", runIn(t, docker, "restored", "cat /v/a.txt /v/sub/b.txt /v/dump.sql && stat -c %u /v/a.txt"))
	}

	// An existing volume needs overwrite.
	{
		result := agent.restore(ctx, restore)
		assert.Contains(t, result.Error, "exists already")
	}

	// A wrong key leaves the volume alone.
	{
		other, _, err := bucket.NewKey()
		require.NoError(t, err)

		wrong := restore
		wrong.Identity, wrong.Volume, wrong.Overwrite = other, "shop_db", true

		result := agent.restore(ctx, wrong)
		assert.Contains(t, result.Error, "another key")
		assert.Equal(t, "hello\n", runIn(t, docker, "shop_db", "cat /v/a.txt"))
	}

	// Overwrite an existing volume.
	{
		runIn(t, docker, "shop_db", "echo changed > /v/a.txt && echo extra > /v/extra.txt")

		over := restore
		over.Key, over.Volume, over.Overwrite = "kaze/s1/shop_db/stop"+bucket.Extension, "shop_db", true

		result := agent.restore(ctx, over)
		require.Empty(t, result.Error)
		assert.Equal(t, "hello\nabsent\n", runIn(t, docker, "shop_db", "cat /v/a.txt; test -e /v/extra.txt || echo absent"))
		assert.True(t, isRunning(t, docker, db), "started again")
	}

	// A missing backup.
	{
		missing := restore
		missing.Key, missing.Volume = "kaze/nothing"+bucket.Extension, "never"

		result := agent.restore(ctx, missing)
		assert.Contains(t, result.Error, "not in the storage")
	}

	// No helper containers are left.
	{
		listed, err := docker.ContainerList(ctx, client.ContainerListOptions{
			All:     true,
			Filters: make(client.Filters).Add("label", helperLabel),
		})
		require.NoError(t, err)
		assert.Empty(t, listed.Items)
	}
}

// runIn runs a shell command in a container with the volume at /v and
// returns what it printed.
func runIn(t *testing.T, docker *client.Client, volume, command string) string {
	t.Helper()

	ctx := t.Context()

	created, err := docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: &container.Config{Image: testHelperImage, Cmd: []string{"sh", "-c", command}},
		HostConfig: &container.HostConfig{
			Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: volume, Target: "/v"}},
		},
	})
	require.NoError(t, err)

	defer func() {
		_, _ = docker.ContainerRemove(context.WithoutCancel(ctx), created.ID, client.ContainerRemoveOptions{Force: true})
	}()

	waited := docker.ContainerWait(ctx, created.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})

	_, err = docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{})
	require.NoError(t, err)

	select {
	case <-waited.Result:
	case err := <-waited.Error:
		require.NoError(t, err)
	case <-time.After(time.Minute):
		t.Fatal("the command did not end")
	}

	logs, err := docker.ContainerLogs(ctx, created.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
	require.NoError(t, err)

	defer func() { _ = logs.Close() }()

	var output bytes.Buffer

	_, err = stdcopy.StdCopy(&output, &output, logs)
	require.NoError(t, err)

	return output.String()
}

// startUser starts a container that keeps running with the volume.
func startUser(t *testing.T, docker *client.Client, name, volume string) string {
	t.Helper()

	created, err := docker.ContainerCreate(t.Context(), client.ContainerCreateOptions{
		Name:   name,
		Config: &container.Config{Image: testHelperImage, Cmd: []string{"sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"}},
		HostConfig: &container.HostConfig{
			Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: volume, Target: "/v"}},
		},
	})
	require.NoError(t, err)

	_, err = docker.ContainerStart(t.Context(), created.ID, client.ContainerStartOptions{})
	require.NoError(t, err)

	return created.ID
}

func isRunning(t *testing.T, docker *client.Client, id string) bool {
	t.Helper()

	inspected, err := docker.ContainerInspect(t.Context(), id, client.ContainerInspectOptions{})
	require.NoError(t, err)

	return inspected.Container.State.Running
}
