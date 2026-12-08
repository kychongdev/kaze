//go:build integration

package fleet

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/testdb"
)

// database is the PostgreSQL container shared by the tests of this package.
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

// fixture is a fleet Service on its own empty database.
type fixture struct {
	t       *testing.T
	service *Service
	groups  *access.Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	pool := database.NewPool(t)

	sealer, err := secret.NewSealer(bytes.Repeat([]byte{7}, secret.KeySize))
	require.NoError(t, err)

	return &fixture{t: t, service: New(pool, sealer), groups: access.New(pool)}
}

func (f *fixture) group(name string) uuid.UUID {
	f.t.Helper()

	group, err := f.groups.CreateGroup(f.t.Context(), name, "")
	require.NoError(f.t, err)

	return group.ID
}

func TestServers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	production := f.group("Production")
	staging := f.group("Staging")

	web, err := f.service.RegisterServer(ctx, RegisterParams{GroupID: production, Name: "  web-1 ", IsKazeHost: true})
	require.NoError(t, err)
	assert.Equal(t, "web-1", web.Name)
	assert.Equal(t, production, web.GroupID)
	assert.True(t, web.IsKazeHost)
	assert.Nil(t, web.LastSeenAt, "a server that never reported is not marked as seen")

	db, err := f.service.RegisterServer(ctx, RegisterParams{GroupID: staging, Name: "db-1"})
	require.NoError(t, err)

	_, err = f.service.RegisterServer(ctx, RegisterParams{GroupID: staging, Name: "web-1"})
	require.ErrorIs(t, err, ErrNameTaken)

	_, err = f.service.RegisterServer(ctx, RegisterParams{GroupID: uuid.New(), Name: "lost"})
	require.ErrorIs(t, err, ErrUnknownGroup)

	_, err = f.service.RegisterServer(ctx, RegisterParams{GroupID: staging, Name: "  "})
	require.ErrorIs(t, err, ErrInvalidName)

	all, err := f.service.ListServers(ctx, access.Scope{All: true})
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []string{"db-1", "web-1"}, []string{all[0].Name, all[1].Name})

	// A scope is how a user's permission narrows what they see.
	onlyStaging, err := f.service.ListServers(ctx, access.Scope{Groups: []uuid.UUID{staging}})
	require.NoError(t, err)
	require.Len(t, onlyStaging, 1)
	assert.Equal(t, db.ID, onlyStaging[0].ID)

	none, err := f.service.ListServers(ctx, access.Scope{})
	require.NoError(t, err)
	assert.Empty(t, none)

	found, err := f.service.ServerByName(ctx, "web-1")
	require.NoError(t, err)
	assert.Equal(t, web.ID, found.ID)

	_, err = f.service.ServerByName(ctx, "nope")
	require.ErrorIs(t, err, ErrServerNotFound)

	renamed, err := f.service.RenameServer(ctx, web.ID, "web-main")
	require.NoError(t, err)
	assert.Equal(t, "web-main", renamed.Name)

	_, err = f.service.RenameServer(ctx, web.ID, "db-1")
	require.ErrorIs(t, err, ErrNameTaken)

	_, err = f.service.RenameServer(ctx, uuid.New(), "ghost")
	require.ErrorIs(t, err, ErrServerNotFound)

	require.NoError(t, f.service.RecordFacts(ctx, web.ID, Facts{
		Hostname:      "web-main.internal",
		OS:            "Ubuntu 24.04",
		Arch:          "x86_64",
		Kernel:        "6.8.0",
		DockerVersion: "29.1.0",
	}))

	reported, err := f.service.GetServer(ctx, web.ID)
	require.NoError(t, err)
	assert.Equal(t, "web-main.internal", reported.Hostname)
	assert.Equal(t, "29.1.0", reported.DockerVersion)
	require.NotNil(t, reported.LastSeenAt)

	// A group cannot be deleted while it still has servers.
	require.ErrorIs(t, f.groups.DeleteGroup(ctx, production), access.ErrGroupInUse)

	require.NoError(t, f.service.DeleteServer(ctx, web.ID))
	require.ErrorIs(t, f.service.DeleteServer(ctx, web.ID), ErrServerNotFound)

	_, err = f.service.GetServer(ctx, web.ID)
	require.ErrorIs(t, err, ErrServerNotFound)

	require.NoError(t, f.groups.DeleteGroup(ctx, production))
}

func TestRegistries(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	production := f.group("Production")
	staging := f.group("Staging")

	const password = "registry-password-123"

	created, err := f.service.CreateRegistry(ctx, production, RegistryParams{
		Name:     "GitHub",
		Host:     "https://GHCR.io/",
		Username: " robot ",
		Password: password,
	})
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io", created.Host)
	assert.Equal(t, "robot", created.Username)
	assert.Equal(t, production, created.GroupID)

	// One login per registry and group; another group may have its own.
	_, err = f.service.CreateRegistry(ctx, production, RegistryParams{Name: "Again", Host: "ghcr.io", Username: "x", Password: "y"})
	require.ErrorIs(t, err, ErrRegistryExists)

	_, err = f.service.CreateRegistry(ctx, staging, RegistryParams{Name: "GitHub", Host: "ghcr.io", Username: "other", Password: "other-password"})
	require.NoError(t, err)

	_, err = f.service.CreateRegistry(ctx, uuid.New(), RegistryParams{Name: "Lost", Host: "ghcr.io", Username: "x", Password: "y"})
	require.ErrorIs(t, err, ErrUnknownGroup)

	_, err = f.service.CreateRegistry(ctx, production, RegistryParams{Name: "Bad", Host: "ghcr.io/acme", Username: "x", Password: "y"})
	require.ErrorIs(t, err, ErrInvalidHost)

	_, err = f.service.CreateRegistry(ctx, production, RegistryParams{Name: "Bad", Host: "quay.io", Username: "x", Password: ""})
	require.ErrorIs(t, err, ErrInvalidCredentials)

	_, err = f.service.CreateRegistry(ctx, production, RegistryParams{Name: "Bad", Host: "quay.io", Username: " ", Password: "y"})
	require.ErrorIs(t, err, ErrInvalidCredentials)

	listed, err := f.service.ListRegistries(ctx, production)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, created.ID, listed[0].ID)

	// The login is found whatever form of the host the image name has.
	credentials, hasLogin, err := f.service.Credentials(ctx, production, "GHCR.IO")
	require.NoError(t, err)
	require.True(t, hasLogin)
	assert.Equal(t, Credentials{Host: "ghcr.io", Username: "robot", Password: password}, credentials)

	// Another group's login is never handed out.
	other, hasLogin, err := f.service.Credentials(ctx, staging, "ghcr.io")
	require.NoError(t, err)
	require.True(t, hasLogin)
	assert.Equal(t, "other-password", other.Password)

	_, hasLogin, err = f.service.Credentials(ctx, production, "quay.io")
	require.NoError(t, err)
	assert.False(t, hasLogin)

	_, hasLogin, err = f.service.Credentials(ctx, production, "not a host")
	require.NoError(t, err)
	assert.False(t, hasLogin)

	newName := "GitHub Packages"
	newPassword := "rotated-password-456"

	updated, err := f.service.UpdateRegistry(ctx, created.ID, RegistryUpdate{Name: &newName, Password: &newPassword})
	require.NoError(t, err)
	assert.Equal(t, newName, updated.Name)
	assert.Equal(t, "robot", updated.Username, "a field that is not named keeps its value")

	credentials, _, err = f.service.Credentials(ctx, production, "ghcr.io")
	require.NoError(t, err)
	assert.Equal(t, newPassword, credentials.Password)

	empty := ""
	_, err = f.service.UpdateRegistry(ctx, created.ID, RegistryUpdate{Password: &empty})
	require.ErrorIs(t, err, ErrInvalidCredentials)

	_, err = f.service.UpdateRegistry(ctx, uuid.New(), RegistryUpdate{Name: &newName})
	require.ErrorIs(t, err, ErrRegistryNotFound)

	require.NoError(t, f.service.DeleteRegistry(ctx, created.ID))
	require.ErrorIs(t, f.service.DeleteRegistry(ctx, created.ID), ErrRegistryNotFound)

	_, err = f.service.GetRegistry(ctx, created.ID)
	require.ErrorIs(t, err, ErrRegistryNotFound)
}

func TestRegistries_PasswordIsEncryptedAtRest(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	group := f.group("Production")

	const password = "plain-text-must-not-be-stored"

	created, err := f.service.CreateRegistry(ctx, group, RegistryParams{
		Name:     "Quay",
		Host:     "quay.io",
		Username: "robot",
		Password: password,
	})
	require.NoError(t, err)

	var stored []byte

	err = f.service.pool.QueryRow(ctx, "SELECT password_enc FROM registries WHERE id = $1", created.ID).Scan(&stored)
	require.NoError(t, err)
	require.NotEmpty(t, stored)
	assert.NotContains(t, string(stored), password)

	// Deleting a group takes its registry logins with it.
	require.NoError(t, f.groups.DeleteGroup(ctx, group))

	_, err = f.service.GetRegistry(ctx, created.ID)
	require.ErrorIs(t, err, ErrRegistryNotFound)
}
