//go:build integration

package docker

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCleanup(t *testing.T) { //nolint:paralleltest // removes from the whole daemon
	f := newFixture(t)
	ctx := t.Context()

	// Containers: a stopped one goes, a stopped one with the keep label
	// and a running one stay. One that stopped a moment ago stays too,
	// even with 0 days: Kaze may have stopped it for a backup.
	stopped := unique("stopped")
	f.create(ContainerSpec{Name: stopped, Command: idle})

	justStopped := unique("just-stopped")
	f.create(ContainerSpec{Name: justStopped, Command: idle, ShouldStart: true})
	f.removeLater(justStopped)
	require.NoError(t, f.service.StopContainer(ctx, f.serverID, justStopped, nil))

	labelled := unique("labelled")
	f.create(ContainerSpec{Name: labelled, Command: idle, Labels: map[string]string{KeepLabel: "true"}})

	// Images, made from a container: one nobody uses goes; one with the
	// keep label and one a Compose project names stay.
	commit := func(reference string, changes ...string) {
		_, err := f.raw.ContainerCommit(ctx, stopped, client.ContainerCommitOptions{Reference: reference, Changes: changes})
		require.NoError(t, err)

		t.Cleanup(func() {
			_, _ = f.raw.ImageRemove(context.WithoutCancel(ctx), reference, client.ImageRemoveOptions{Force: true})
		})
	}

	commit("kaze-test-gone:1", "LABEL kaze.test=gone")
	commit("kaze-test-label:1", "LABEL kaze.keep=true")
	commit("kaze-test-compose:1", "LABEL kaze.test=compose")

	// Networks: an unused one goes; one with the keep label and one a
	// running container uses stay.
	unused := unique("unused")
	unusedID, err := f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: unused})
	require.NoError(t, err)

	kept := unique("kept")
	keptID, err := f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: kept, Labels: map[string]string{KeepLabel: "true"}})
	require.NoError(t, err)

	used := unique("used")
	usedID, err := f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: used})
	require.NoError(t, err)

	running := unique("running")
	f.create(ContainerSpec{Name: running, Command: idle, Network: used, ShouldStart: true})

	t.Cleanup(func() {
		cleanupCtx := context.WithoutCancel(ctx)

		_ = f.service.RemoveContainer(cleanupCtx, f.serverID, running, RemoveParams{Force: true})
		for _, id := range []string{unusedID, keptID, usedID} {
			_ = f.service.RemoveNetwork(cleanupCtx, f.serverID, id)
		}
	})

	rules := CleanupRules{
		Containers: true,
		Images:     true,
		AllImages:  true,
		Networks:   true,
		BuildCache: true,
		KeptImages: []string{"docker.io/library/kaze-test-compose:1"},
	}

	nothingYet, err := f.service.FindUnused(ctx, f.serverID, rules, time.Now())
	require.NoError(t, err)
	assert.Empty(t, nothingYet.Containers, "what stopped less than ten minutes ago stays")

	// Ten minutes on, the container that never ran goes.
	require.NoError(t, f.service.RemoveContainer(ctx, f.serverID, justStopped, RemoveParams{Force: true}))

	later := time.Now().Add(MinStoppedAge + time.Minute)

	found, err := f.service.FindUnused(ctx, f.serverID, rules, later)
	require.NoError(t, err)

	assert.Equal(t, []string{stopped}, itemNames(found.Containers))
	assert.Equal(t, []string{"kaze-test-gone:1"}, itemNames(found.Images), "busybox stays: a kept container uses it")
	assert.Equal(t, []string{unused}, itemNames(found.Networks))
	assert.Positive(t, found.MaxSize())

	// Too young, or tagged when only untagged images go: nothing.
	young := rules
	young.ContainerAge = time.Hour
	young.ImageAge = time.Hour
	young.Networks = false

	none, err := f.service.FindUnused(ctx, f.serverID, young, time.Now())
	require.NoError(t, err)
	assert.Empty(t, none.Containers)
	assert.Empty(t, none.Images)

	dangling := rules
	dangling.AllImages = false

	none, err = f.service.FindUnused(ctx, f.serverID, dangling, later)
	require.NoError(t, err)
	assert.Empty(t, none.Images)

	// The cleanup removes what was found, and nothing else.
	result, err := f.service.Cleanup(ctx, f.serverID, rules, later, time.Millisecond)
	require.NoError(t, err)
	assert.Empty(t, result.Failures)
	assert.Equal(t, []string{stopped}, itemNames(result.Removed.Containers))
	assert.Equal(t, []string{"kaze-test-gone:1"}, itemNames(result.Removed.Images))
	assert.Equal(t, []string{unused}, itemNames(result.Removed.Networks))
	assert.GreaterOrEqual(t, result.SpaceReclaimed, int64(0))

	_, isListed := f.find(stopped)
	assert.False(t, isListed)

	_, isListed = f.find(labelled)
	assert.True(t, isListed)
	assert.Equal(t, "running", f.state(running))

	images, err := f.service.ListImages(ctx, f.serverID)
	require.NoError(t, err)

	var tags []string
	for _, image := range images {
		tags = append(tags, image.Tags...)
	}

	assert.NotContains(t, tags, "kaze-test-gone:1")
	assert.Contains(t, tags, "kaze-test-label:1")
	assert.Contains(t, tags, "kaze-test-compose:1")
	assert.Contains(t, tags, testImage)

	networks, err := f.service.ListNetworks(ctx, f.serverID)
	require.NoError(t, err)

	var networkNames []string
	for _, network := range networks {
		networkNames = append(networkNames, network.Name)
	}

	assert.NotContains(t, networkNames, unused)
	assert.Contains(t, networkNames, kept)
	assert.Contains(t, networkNames, used)
}

func TestCleanup_ImageWithSeveralNames(t *testing.T) { //nolint:paralleltest // removes from the whole daemon
	f := newFixture(t)
	ctx := t.Context()

	source := unique("source")
	f.create(ContainerSpec{Name: source, Command: idle})

	committed, err := f.raw.ContainerCommit(ctx, source, client.ContainerCommitOptions{
		Reference: "kaze-test-first:1",
		Changes:   []string{"LABEL kaze.test=several"},
	})
	require.NoError(t, err)

	_, err = f.raw.ImageTag(ctx, client.ImageTagOptions{Source: committed.ID, Target: "kaze-test-second:1"})
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = f.raw.ImageRemove(context.WithoutCancel(ctx), committed.ID, client.ImageRemoveOptions{Force: true})
	})

	rules := CleanupRules{Images: true, AllImages: true}

	// Either name may be the one listed.
	named := func(items []UnusedItem) bool {
		names := itemNames(items)

		return slices.Contains(names, "kaze-test-first:1") || slices.Contains(names, "kaze-test-second:1")
	}

	found, err := f.service.FindUnused(ctx, f.serverID, rules, time.Now())
	require.NoError(t, err)
	assert.True(t, named(found.Images), "listed: %v", itemNames(found.Images))

	result, err := f.service.Cleanup(ctx, f.serverID, rules, time.Now(), time.Millisecond)
	require.NoError(t, err)
	assert.Empty(t, result.Failures)
	assert.True(t, named(result.Removed.Images), "removed: %v", itemNames(result.Removed.Images))

	_, err = f.raw.ImageInspect(ctx, committed.ID)
	assert.Error(t, err, "the image is gone with both its names")
}
