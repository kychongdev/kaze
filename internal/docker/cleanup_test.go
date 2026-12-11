package docker

import (
	"context"
	"errors"
	"fmt"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemoveEach(t *testing.T) {
	t.Parallel()

	conflict := fmt.Errorf("cannot remove: %w", cerrdefs.ErrConflict)
	gone := fmt.Errorf("no such thing: %w", cerrdefs.ErrNotFound)
	other := errors.New("disk on fire")

	items := []UnusedItem{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}, {ID: "3", Name: "c"}, {ID: "4", Name: "d"}}
	answers := map[string]error{"1": nil, "2": conflict, "3": gone, "4": other}
	remove := func(_ context.Context, item UnusedItem) error { return answers[item.ID] }

	// A container that runs again since it was listed is no failure.
	removed, failures, err := removeEach(t.Context(), "Container", items, 0, remove)
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, itemNames(removed))
	assert.Equal(t, []string{"Container d: disk on fire"}, failures)

	// An image's conflict says why, unless a container uses it again.
	answers["3"] = errInUse
	_, failures, err = removeEach(t.Context(), "Image", items, 0, remove)
	require.NoError(t, err)
	assert.Equal(t, []string{"Image b: cannot remove: conflict", "Image d: disk on fire"}, failures)
}

func itemNames(items []UnusedItem) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.Name)
	}

	return names
}
