// Package identity owns user accounts and everything needed to prove who
// someone is: passwords, TOTP codes, one-time setup links and the throttle on
// failed logins.
//
// The HTTP API and the `kaze user` commands both go through Service, so the
// rules (for example "the last superadmin cannot be removed") live in one
// place. Sessions are not handled here; the API layer owns them.
package identity

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
)

// defaultSetupLinkTTL is how long a setup link works when no option sets it.
const defaultSetupLinkTTL = 24 * time.Hour

// Errors returned by Service. Callers match them with errors.Is.
var (
	// ErrNotFound is returned when no user has the given ID.
	ErrNotFound = errors.New("identity: user not found")
	// ErrEmailTaken is returned when another user already has the email.
	ErrEmailTaken = errors.New("identity: email already in use")
	// ErrInvalidEmail is returned when an email address is not well formed.
	ErrInvalidEmail = errors.New("identity: email address is not valid")
	// ErrInvalidName is returned when a display name is empty or too long.
	ErrInvalidName = errors.New("identity: name must be 1 to 100 characters")
	// ErrPasswordLength is returned when a new password is too short or too long.
	ErrPasswordLength = errors.New("identity: password must be 12 to 128 characters")
	// ErrInvalidCredentials is returned for a wrong email or password. It is
	// deliberately the same for both, and for accounts that cannot log in.
	ErrInvalidCredentials = errors.New("identity: invalid credentials")
	// ErrInvalidCode is returned for a wrong, expired or already used TOTP code.
	ErrInvalidCode = errors.New("identity: invalid totp code")
	// ErrTooManyAttempts is returned while an account is throttled after
	// repeated failed logins.
	ErrTooManyAttempts = errors.New("identity: too many failed attempts")
	// ErrSetupLinkInvalid is returned when a setup link is unknown, expired
	// or already used.
	ErrSetupLinkInvalid = errors.New("identity: setup link is not valid")
	// ErrLastSuperadmin is returned when a change would leave Kaze without
	// an active superadmin.
	ErrLastSuperadmin = errors.New("identity: cannot remove the last active superadmin")
	// ErrSessionInvalid is returned when a session no longer belongs to an
	// active user, or was issued before the user's sessions were ended.
	ErrSessionInvalid = errors.New("identity: session is no longer valid")
	// ErrWrongPassword is returned by CheckPassword when the account exists
	// and can sign in but the password is wrong. It is an
	// ErrInvalidCredentials, and callers must answer it the same way; it
	// only lets the audit log name an account that exists.
	ErrWrongPassword = fmt.Errorf("%w: wrong password", ErrInvalidCredentials)
	// ErrAccountThrottled is returned by CheckPassword while an account
	// that exists and can sign in has too many failed attempts. It is an
	// ErrTooManyAttempts, and callers must answer it the same way; like
	// ErrWrongPassword it only lets the audit log name an account that
	// exists.
	ErrAccountThrottled = fmt.Errorf("%w: the account exists", ErrTooManyAttempts)
	// ErrLoginStale is returned by CheckTOTP when the account's sessions
	// were ended after the password step, for example by a password change.
	// The login has to start again from the password.
	ErrLoginStale = errors.New("identity: login started before the account changed")
	// ErrInvalidOption is returned by New when an option has a bad value.
	ErrInvalidOption = errors.New("identity: invalid option")
)

// User is an account as the rest of Kaze sees it. It never carries the
// password hash or the TOTP secret.
type User struct {
	ID           uuid.UUID
	Email        string
	Name         string
	IsSuperadmin bool
	IsDisabled   bool
	// IsReady is true once the user has set a password and confirmed TOTP.
	IsReady bool
	// SessionEpoch changes whenever all of the user's sessions must end.
	SessionEpoch int
	CreatedAt    time.Time
}

// Service manages users and checks credentials.
type Service struct {
	pool         *pgxpool.Pool
	queries      *store.Queries
	sealer       *secret.Sealer
	guard        *loginGuard
	now          func() time.Time
	setupLinkTTL time.Duration
}

// Option changes how a Service behaves.
type Option func(*Service) error

// WithClock replaces the clock. Tests use it to move time forward.
func WithClock(now func() time.Time) Option {
	return func(s *Service) error {
		if now == nil {
			return errors.Join(ErrInvalidOption, errors.New("clock is nil"))
		}

		s.now = now

		return nil
	}
}

// WithSetupLinkTTL sets how long a setup link works. The default is 24 hours.
func WithSetupLinkTTL(ttl time.Duration) Option {
	return func(s *Service) error {
		if ttl <= 0 {
			return errors.Join(ErrInvalidOption, errors.New("setup link ttl must be positive"))
		}

		s.setupLinkTTL = ttl

		return nil
	}
}

// New returns a Service that stores users through pool and encrypts TOTP
// secrets with sealer.
func New(pool *pgxpool.Pool, sealer *secret.Sealer, opts ...Option) (*Service, error) {
	s := &Service{
		pool:         pool,
		queries:      store.New(pool),
		sealer:       sealer,
		guard:        newLoginGuard(),
		now:          time.Now,
		setupLinkTTL: defaultSetupLinkTTL,
	}

	for _, opt := range opts {
		if err := opt(s); err != nil {
			return nil, err
		}
	}

	return s, nil
}

// toUser converts a database row, leaving the secrets behind.
func toUser(row store.User) User {
	return User{
		ID:           row.ID,
		Email:        row.Email,
		Name:         row.Name,
		IsSuperadmin: row.IsSuperadmin,
		IsDisabled:   row.DisabledAt != nil,
		IsReady:      row.PasswordHash != nil && row.TotpConfirmedAt != nil,
		SessionEpoch: int(row.SessionEpoch),
		CreatedAt:    row.CreatedAt,
	}
}

// canLogIn reports whether the account is set up and enabled.
func canLogIn(row store.User) bool {
	hasPassword := row.PasswordHash != nil
	hasTOTP := row.TotpConfirmedAt != nil && len(row.TotpSecretEnc) > 0
	isEnabled := row.DisabledAt == nil

	return hasPassword && hasTOTP && isEnabled
}
