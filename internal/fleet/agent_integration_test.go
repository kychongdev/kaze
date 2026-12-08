//go:build integration

package fleet

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/secret"
)

// clock is the time the service sees. Tests move it instead of waiting.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// timedFixture is a fixture whose clock the test controls.
type timedFixture struct {
	*fixture

	clock *clock
	pool  *pgxpool.Pool
}

func newTimedFixture(t *testing.T) *timedFixture {
	t.Helper()

	pool := database.NewPool(t)

	sealer, err := secret.NewSealer(bytes.Repeat([]byte{7}, secret.KeySize))
	require.NoError(t, err)

	now := &clock{now: time.Now()}

	return &timedFixture{
		fixture: &fixture{t: t, service: New(pool, sealer, WithClock(now.Now)), groups: access.New(pool)},
		clock:   now,
		pool:    pool,
	}
}

func TestEnrollment(t *testing.T) {
	t.Parallel()

	f := newTimedFixture(t)
	ctx := t.Context()
	groupID := f.group("Production")

	token, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "  web-1 ", IsKazeHost: true})
	require.NoError(t, err)
	assert.NotEmpty(t, token.Token)
	assert.Equal(t, "web-1", token.ServerName)
	assert.Equal(t, groupID, token.GroupID)
	assert.Nil(t, token.ServerID)
	assert.WithinDuration(t, f.clock.Now().Add(time.Hour), token.ExpiresAt, time.Second)

	// The token alone does not make a server.
	servers, err := f.service.ListServers(ctx, access.Scope{All: true})
	require.NoError(t, err)
	assert.Empty(t, servers)

	enrollment, err := f.service.Enroll(ctx, EnrollParams{
		Token:        token.Token,
		Hostname:     "web-1.internal",
		OS:           "Ubuntu 24.04.1 LTS",
		Arch:         "arm64",
		Kernel:       "6.8.0-45-generic",
		AgentVersion: "0.3.0",
	})
	require.NoError(t, err)
	assert.True(t, enrollment.IsNew)
	assert.NotEmpty(t, enrollment.Credential)
	assert.NotEqual(t, token.Token, enrollment.Credential)

	server := enrollment.Server
	assert.Equal(t, "web-1", server.Name)
	assert.Equal(t, groupID, server.GroupID)
	assert.True(t, server.IsKazeHost)
	assert.Equal(t, "web-1.internal", server.Hostname)
	assert.Equal(t, "Ubuntu 24.04.1 LTS", server.OS)
	assert.Equal(t, "arm64", server.Arch)
	assert.Equal(t, "6.8.0-45-generic", server.Kernel)
	assert.Equal(t, "0.3.0", server.AgentVersion)
	assert.Nil(t, server.LastSeenAt, "an enrolled server has not connected yet")

	// The credential says which server an agent is.
	authenticated, err := f.service.AuthenticateAgent(ctx, enrollment.Credential)
	require.NoError(t, err)
	assert.Equal(t, server.ID, authenticated.ID)

	// The token worked once. It is not a credential either.
	_, err = f.service.Enroll(ctx, EnrollParams{Token: token.Token})
	require.ErrorIs(t, err, ErrEnrollmentTokenInvalid)

	_, err = f.service.AuthenticateAgent(ctx, token.Token)
	require.ErrorIs(t, err, ErrAgentCredentialInvalid)

	_, err = f.service.AuthenticateAgent(ctx, "")
	require.ErrorIs(t, err, ErrAgentCredentialInvalid)

	_, err = f.service.Enroll(ctx, EnrollParams{Token: enrollment.Credential})
	require.ErrorIs(t, err, ErrEnrollmentTokenInvalid)
}

func TestEnrollment_TokenRules(t *testing.T) {
	t.Parallel()

	f := newTimedFixture(t)
	ctx := t.Context()
	groupID := f.group("Production")

	_, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "   "})
	require.ErrorIs(t, err, ErrInvalidName)

	_, err = f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: uuid.New(), ServerName: "web-1"})
	require.ErrorIs(t, err, ErrUnknownGroup)

	_, err = f.service.RegisterServer(ctx, RegisterParams{GroupID: groupID, Name: "taken"})
	require.NoError(t, err)

	_, err = f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "taken"})
	require.ErrorIs(t, err, ErrNameTaken)

	// A token is good for one hour.
	expiring, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "late"})
	require.NoError(t, err)

	f.clock.Advance(59 * time.Minute)

	stillGood, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "in-time"})
	require.NoError(t, err)

	f.clock.Advance(2 * time.Minute)

	_, err = f.service.Enroll(ctx, EnrollParams{Token: expiring.Token})
	require.ErrorIs(t, err, ErrEnrollmentTokenInvalid)

	_, err = f.service.Enroll(ctx, EnrollParams{Token: stillGood.Token})
	require.NoError(t, err)

	// Two tokens for the same name: the first one to be used wins, and the
	// loser's token is not spent by the failed try.
	first, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "twice"})
	require.NoError(t, err)

	second, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "twice"})
	require.NoError(t, err)

	won, err := f.service.Enroll(ctx, EnrollParams{Token: first.Token})
	require.NoError(t, err)

	_, err = f.service.Enroll(ctx, EnrollParams{Token: second.Token})
	require.ErrorIs(t, err, ErrNameTaken)

	require.NoError(t, f.service.DeleteServer(ctx, won.Server.ID))

	_, err = f.service.Enroll(ctx, EnrollParams{Token: second.Token})
	require.NoError(t, err, "the token was still unused")

	// Deleting the group takes its unused tokens with it.
	otherGroup := f.group("Staging")

	orphan, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: otherGroup, ServerName: "orphan"})
	require.NoError(t, err)
	require.NoError(t, f.groups.DeleteGroup(ctx, otherGroup))

	_, err = f.service.Enroll(ctx, EnrollParams{Token: orphan.Token})
	require.ErrorIs(t, err, ErrEnrollmentTokenInvalid)
}

// Only hashes are stored: a copy of the database must not be enough to
// enroll a server or to pretend to be one.
func TestEnrollment_SecretsAreNotStored(t *testing.T) {
	t.Parallel()

	f := newTimedFixture(t)
	ctx := t.Context()
	groupID := f.group("Production")

	token, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "web-1"})
	require.NoError(t, err)

	enrollment, err := f.service.Enroll(ctx, EnrollParams{Token: token.Token})
	require.NoError(t, err)

	var tokenRows, credentialRows string

	require.NoError(t, f.pool.QueryRow(ctx, `SELECT coalesce(string_agg(t::text, ' '), '') FROM enrollment_tokens t`).Scan(&tokenRows))
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT coalesce(string_agg(c::text, ' '), '') FROM agent_credentials c`).Scan(&credentialRows))

	require.NotEmpty(t, tokenRows)
	require.NotEmpty(t, credentialRows)
	assert.NotContains(t, tokenRows, token.Token)
	assert.NotContains(t, credentialRows, enrollment.Credential)

	var tokenHash, credentialHash []byte

	require.NoError(t, f.pool.QueryRow(ctx, `SELECT token_hash FROM enrollment_tokens`).Scan(&tokenHash))
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT token_hash FROM agent_credentials`).Scan(&credentialHash))
	assert.Equal(t, secret.HashToken(token.Token), tokenHash)
	assert.Equal(t, secret.HashToken(enrollment.Credential), credentialHash)
}

func TestRotateCredential(t *testing.T) {
	t.Parallel()

	f := newTimedFixture(t)
	ctx := t.Context()
	groupID := f.group("Production")

	token, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "web-1", IsKazeHost: true})
	require.NoError(t, err)

	original, err := f.service.Enroll(ctx, EnrollParams{Token: token.Token, Hostname: "web-1.internal"})
	require.NoError(t, err)

	serverID := original.Server.ID

	// Rotating takes the credential away at once, before anyone has
	// enrolled the server again.
	first, err := f.service.RotateCredential(ctx, serverID, nil)
	require.NoError(t, err)
	require.NotNil(t, first.ServerID)
	assert.Equal(t, serverID, *first.ServerID)
	assert.Equal(t, "web-1", first.ServerName)

	_, err = f.service.AuthenticateAgent(ctx, original.Credential)
	require.ErrorIs(t, err, ErrAgentCredentialInvalid)

	// Rotating again makes the earlier token useless: only the newest
	// one may bring the server back.
	second, err := f.service.RotateCredential(ctx, serverID, nil)
	require.NoError(t, err)

	_, err = f.service.Enroll(ctx, EnrollParams{Token: first.Token})
	require.ErrorIs(t, err, ErrEnrollmentTokenInvalid)

	renewed, err := f.service.Enroll(ctx, EnrollParams{Token: second.Token, Hostname: "ignored.internal"})
	require.NoError(t, err)
	assert.False(t, renewed.IsNew)
	assert.Equal(t, serverID, renewed.Server.ID, "the same server, not a second one")
	assert.True(t, renewed.Server.IsKazeHost)
	assert.NotEqual(t, original.Credential, renewed.Credential)

	servers, err := f.service.ListServers(ctx, access.Scope{All: true})
	require.NoError(t, err)
	assert.Len(t, servers, 1)

	authenticated, err := f.service.AuthenticateAgent(ctx, renewed.Credential)
	require.NoError(t, err)
	assert.Equal(t, serverID, authenticated.ID)

	_, err = f.service.AuthenticateAgent(ctx, original.Credential)
	require.ErrorIs(t, err, ErrAgentCredentialInvalid, "the old credential stays dead")

	_, err = f.service.RotateCredential(ctx, uuid.New(), nil)
	require.ErrorIs(t, err, ErrServerNotFound)

	// A removed server's agent can no longer log in, and a token that was
	// waiting for it is gone too.
	pending, err := f.service.RotateCredential(ctx, serverID, nil)
	require.NoError(t, err)
	require.NoError(t, f.service.DeleteServer(ctx, serverID))

	_, err = f.service.AuthenticateAgent(ctx, renewed.Credential)
	require.ErrorIs(t, err, ErrAgentCredentialInvalid)

	_, err = f.service.Enroll(ctx, EnrollParams{Token: pending.Token})
	require.ErrorIs(t, err, ErrEnrollmentTokenInvalid)
}

func TestAgentConnectionRecords(t *testing.T) {
	t.Parallel()

	f := newTimedFixture(t)
	ctx := t.Context()

	server, err := f.service.RegisterServer(ctx, RegisterParams{GroupID: f.group("Production"), Name: "web-1"})
	require.NoError(t, err)
	assert.Nil(t, server.LastSeenAt)

	require.NoError(t, f.service.RecordAgentConnected(ctx, server.ID, "0.4.0"))

	connected, err := f.service.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "0.4.0", connected.AgentVersion)
	require.NotNil(t, connected.LastSeenAt)

	require.NoError(t, f.service.TouchServer(ctx, server.ID))

	touched, err := f.service.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, touched.LastSeenAt)
	assert.False(t, touched.LastSeenAt.Before(*connected.LastSeenAt))
	assert.Equal(t, "0.4.0", touched.AgentVersion)

	// A server that is gone is not an error here: the agent went away at
	// the same moment the server was removed.
	require.NoError(t, f.service.TouchServer(ctx, uuid.New()))
}

// Old tokens are cleaned up when new ones are made, so the table does not
// grow forever.
func TestEnrollment_OldTokensAreDeleted(t *testing.T) {
	t.Parallel()

	f := newTimedFixture(t)
	ctx := t.Context()
	groupID := f.group("Production")

	count := func() int {
		var rows int

		require.NoError(t, f.pool.QueryRow(ctx, `SELECT count(*) FROM enrollment_tokens`).Scan(&rows))

		return rows
	}

	_, err := f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "one"})
	require.NoError(t, err)

	f.clock.Advance(2 * time.Hour)

	_, err = f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "two"})
	require.NoError(t, err)
	assert.Equal(t, 2, count(), "an expired token is kept for a day")

	f.clock.Advance(26 * time.Hour)

	_, err = f.service.NewEnrollmentToken(ctx, TokenParams{GroupID: groupID, ServerName: "three"})
	require.NoError(t, err)
	assert.Equal(t, 1, count())
}
