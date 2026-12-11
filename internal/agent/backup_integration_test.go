//go:build integration

package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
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

	// A backup cut short fails before the volume is touched.
	{
		open, err := bucket.Open(storage)
		require.NoError(t, err)

		whole, err := open.Get(ctx, "kaze/s1/shop_db/stop"+bucket.Extension)
		require.NoError(t, err)

		content, err := io.ReadAll(whole)
		require.NoError(t, err)
		require.NoError(t, whole.Close())

		_, err = open.Put(ctx, "kaze/s1/shop_db/cut"+bucket.Extension, bytes.NewReader(content[:len(content)-20]))
		require.NoError(t, err)

		runIn(t, docker, "shop_db", "echo kept > /v/a.txt")

		cut := restore
		cut.Key, cut.Volume, cut.Overwrite = "kaze/s1/shop_db/cut"+bucket.Extension, "shop_db", true

		result := agent.restore(ctx, cut)
		assert.Contains(t, result.Error, "cannot be read to its end")
		assert.Contains(t, result.Error, "The volume was not changed")
		assert.Equal(t, "kept\n", runIn(t, docker, "shop_db", "cat /v/a.txt"))
		assert.True(t, isRunning(t, docker, db), "never stopped")
	}

	// A restore that breaks after the volume was emptied leaves its
	// containers stopped and says so. This backup reads whole, but Docker
	// cannot unpack it: a file is put inside a file.
	{
		var packed bytes.Buffer

		packer, err := bucket.Pack(&packed, recipient)
		require.NoError(t, err)

		files := tar.NewWriter(packer)
		require.NoError(t, files.WriteHeader(&tar.Header{Name: "volume/", Typeflag: tar.TypeDir, Mode: 0o755}))
		require.NoError(t, files.WriteHeader(&tar.Header{Name: "volume/a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2}))
		_, err = files.Write([]byte("x\n"))
		require.NoError(t, err)
		require.NoError(t, files.WriteHeader(&tar.Header{Name: "volume/a.txt/inside", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2}))
		_, err = files.Write([]byte("y\n"))
		require.NoError(t, err)
		require.NoError(t, files.Close())
		require.NoError(t, packer.Close())

		open, err := bucket.Open(storage)
		require.NoError(t, err)

		_, err = open.Put(ctx, "kaze/s1/shop_db/broken"+bucket.Extension, &packed)
		require.NoError(t, err)

		broken := restore
		broken.Key, broken.Volume, broken.Overwrite = "kaze/s1/shop_db/broken"+bucket.Extension, "shop_db", true

		result := agent.restore(ctx, broken)
		assert.Contains(t, result.Error, "The volume holds part of the backup. Its containers were left stopped: shop-db-1. Restore again")
		assert.False(t, isRunning(t, docker, db), "left stopped")

		_, err = docker.ContainerStart(ctx, db, client.ContainerStartOptions{})
		require.NoError(t, err)
	}

	// Containers a backup stopped start again when the agent comes back
	// after dying before it started them.
	{
		stopped, err := agent.stopUsers(ctx, testHelperImage, []string{"shop_db"})
		require.NoError(t, err)
		require.Equal(t, []string{"shop-db-1"}, stopped.names)
		assert.False(t, isRunning(t, docker, db))

		agent.cleanUpAfterBackups(ctx)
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
