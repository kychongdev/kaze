//go:build integration

package app

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/identity"
)

func TestApp_CreateUser(t *testing.T) {
	t.Parallel()

	application := newTestApp(t)

	invite, err := application.CreateUser(t.Context(), CreateUserParams{
		Email:        "root@example.com",
		Name:         "Root",
		IsSuperadmin: true,
	})
	require.NoError(t, err)

	assert.Equal(t, "root@example.com", invite.Email)
	assert.True(t, strings.HasPrefix(invite.URL, "https://kaze.example.com/setup/"), "got %q", invite.URL)
	assert.WithinDuration(t, time.Now().Add(time.Hour), invite.ExpiresAt, time.Minute)

	user, err := application.identity.ByEmail(t.Context(), "root@example.com")
	require.NoError(t, err)
	assert.True(t, user.IsSuperadmin)
	assert.False(t, user.IsReady, "the user still has to open the link")

	// The link works: it opens the setup page data.
	info, err := application.identity.Setup(t.Context(), strings.TrimPrefix(invite.URL, "https://kaze.example.com/setup/"))
	require.NoError(t, err)
	assert.Equal(t, "root@example.com", info.Email)

	// What was done on the command line is in the audit log.
	entries, err := application.audit.List(t.Context(), audit.Filter{IncludeGlobal: true, AllGroups: true})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, actionUserCreate, entries[0].Action)
	assert.Equal(t, "user:"+user.ID.String(), entries[0].Target)
	assert.Equal(t, "cli", entries[0].Detail["source"])
	assert.Nil(t, entries[0].UserID, "nobody is logged in on the command line")
}

func TestApp_CreateUser_Invalid(t *testing.T) {
	t.Parallel()

	application := newTestApp(t)

	_, err := application.CreateUser(t.Context(), CreateUserParams{Email: "root@example.com", Name: "Root"})
	require.NoError(t, err)

	tests := []struct {
		name    string
		params  CreateUserParams
		wantErr error
	}{
		{
			name:    "email already used",
			params:  CreateUserParams{Email: "Root@example.com", Name: "Other"},
			wantErr: identity.ErrEmailTaken,
		},
		{
			name:    "not an email",
			params:  CreateUserParams{Email: "root", Name: "Root"},
			wantErr: identity.ErrInvalidEmail,
		},
		{
			name:    "no name",
			params:  CreateUserParams{Email: "ada@example.com", Name: "  "},
			wantErr: identity.ErrInvalidName,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := application.CreateUser(t.Context(), tt.params)

			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestApp_ResetUser(t *testing.T) {
	t.Parallel()

	application := newTestApp(t)

	first, err := application.CreateUser(t.Context(), CreateUserParams{Email: "root@example.com", Name: "Root"})
	require.NoError(t, err)

	second, err := application.ResetUser(t.Context(), "ROOT@example.com")
	require.NoError(t, err)

	assert.Equal(t, "root@example.com", second.Email)
	assert.NotEqual(t, first.URL, second.URL)

	// Only the newest link works.
	const prefix = "https://kaze.example.com/setup/"

	_, err = application.identity.Setup(t.Context(), strings.TrimPrefix(first.URL, prefix))
	require.ErrorIs(t, err, identity.ErrSetupLinkInvalid)

	_, err = application.identity.Setup(t.Context(), strings.TrimPrefix(second.URL, prefix))
	require.NoError(t, err)
}

func TestApp_ResetUser_Unknown(t *testing.T) {
	t.Parallel()

	application := newTestApp(t)

	_, err := application.ResetUser(t.Context(), "nobody@example.com")

	require.ErrorIs(t, err, identity.ErrNotFound)
}
