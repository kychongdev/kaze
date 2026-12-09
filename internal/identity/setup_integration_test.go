//go:build integration

package identity

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/secret"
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

func newTestService(t *testing.T) *Service {
	t.Helper()

	sealer, err := secret.NewSealer(bytes.Repeat([]byte{1}, secret.KeySize))
	require.NoError(t, err)

	service, err := New(database.NewPool(t), sealer)
	require.NoError(t, err)

	return service
}

func createTestUser(t *testing.T, service *Service) (User, SetupLink) {
	t.Helper()

	user, link, err := service.Create(t.Context(), CreateParams{
		Email: "setup-" + uuid.NewString() + "@example.com",
		Name:  "Setup",
	})
	require.NoError(t, err)

	return user, link
}

func openSetupLinks(t *testing.T, service *Service, userID uuid.UUID) int {
	t.Helper()

	var count int

	err := service.pool.QueryRow(t.Context(),
		"SELECT count(*) FROM setup_links WHERE user_id = $1 AND used_at IS NULL", userID,
	).Scan(&count)
	require.NoError(t, err)

	return count
}

// Two administrators resending a user's link at the same moment must leave
// one valid link, not one each.
func TestNewSetupLink_ConcurrentReissuesLeaveOneLink(t *testing.T) {
	t.Parallel()

	service := newTestService(t)
	user, _ := createTestUser(t, service)

	// The race is a few milliseconds wide, so it is run many times.
	for round := range 40 {
		var reissues sync.WaitGroup

		for range 2 {
			reissues.Go(func() {
				_, err := service.NewSetupLink(t.Context(), user.ID, nil)
				assert.NoError(t, err)
			})
		}

		reissues.Wait()

		require.Equal(t, 1, openSetupLinks(t, service, user.ID), "round %d", round)
	}
}

// Opening a link takes the user and then the link; a reissue takes the
// user and then closes the links. Run together they must wait for each
// other, not deadlock.
func TestSetup_RacingAReissueDoesNotDeadlock(t *testing.T) {
	t.Parallel()

	service := newTestService(t)
	user, link := createTestUser(t, service)

	for round := range 40 {
		var both sync.WaitGroup

		token := link.Token

		both.Go(func() {
			_, err := service.Setup(t.Context(), token)
			// The reissue may have closed the link first.
			if err != nil {
				assert.ErrorIs(t, err, ErrSetupLinkInvalid, "round %d", round)
			}
		})

		var next SetupLink

		both.Go(func() {
			var err error

			next, err = service.NewSetupLink(t.Context(), user.ID, nil)
			assert.NoError(t, err, "round %d", round)
		})

		both.Wait()

		link = next
	}

	assert.Equal(t, 1, openSetupLinks(t, service, user.ID))
}

// A password change whose check ran before the sessions were ended, by an
// account recovery for example, must not be written over the recovery.
func TestSetPasswordHash_RefusedAfterSessionsEnded(t *testing.T) {
	t.Parallel()

	service := newTestService(t)
	user, _ := createTestUser(t, service)

	seen, err := service.queries.GetUser(t.Context(), user.ID)
	require.NoError(t, err)

	// Something ends the user's sessions in between.
	_, err = service.pool.Exec(t.Context(),
		"UPDATE users SET session_epoch = session_epoch + 1 WHERE id = $1", user.ID)
	require.NoError(t, err)

	hash := "not a real hash"
	_, err = service.queries.SetPasswordHash(t.Context(), store.SetPasswordHashParams{
		ID: user.ID, PasswordHash: &hash, SessionEpoch: seen.SessionEpoch,
	})
	require.True(t, store.IsNotFound(err), "got %v", err)

	after, err := service.queries.GetUser(t.Context(), user.ID)
	require.NoError(t, err)
	assert.Nil(t, after.PasswordHash, "the stale change must not be written")
}
