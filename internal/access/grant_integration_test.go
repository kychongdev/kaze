//go:build integration

package access

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/testdb"
)

var database *testdb.Server

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	server, err := testdb.Start(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting test database:", err)

		return 1
	}

	defer func() {
		if err := server.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "stopping test database:", err)
		}
	}()

	database = server

	return m.Run()
}

// Two administrators replacing one user's grants at the same moment must
// leave one of the two lists, never both together.
func TestSetUserGrants_ConcurrentReplacementsDoNotMerge(t *testing.T) {
	t.Parallel()

	pool := database.NewPool(t)
	service := New(pool)

	user, err := store.New(pool).CreateUser(t.Context(), store.CreateUserParams{
		ID: uuid.New(), Email: "grants-" + uuid.NewString() + "@example.com", Name: "Grants",
	})
	require.NoError(t, err)

	first := Grants{Permissions: []PermissionGrant{{Permission: "server.view"}, {Permission: "server.edit"}}}
	second := Grants{Permissions: []PermissionGrant{{Permission: "server.enroll"}, {Permission: "server.remove"}}}

	// The race is a few milliseconds wide, so it is run many times.
	for round := range 40 {
		var replacements sync.WaitGroup

		for _, grants := range []Grants{first, second} {
			replacements.Go(func() {
				_, err := service.SetUserGrants(t.Context(), user.ID, grants)
				assert.NoError(t, err)
			})
		}

		replacements.Wait()

		saved, err := service.UserGrants(t.Context(), user.ID)
		require.NoError(t, err)
		require.Len(t, saved.Permissions, 2, "round %d left %v", round, saved.Permissions)
	}
}

func TestSetUserGrants_UnknownUser(t *testing.T) {
	t.Parallel()

	service := New(database.NewPool(t))

	_, err := service.SetUserGrants(t.Context(), uuid.New(), Grants{})
	require.ErrorIs(t, err, ErrUserNotFound)
}
