package identity

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

// CheckPassword is step one of a login. It returns the user when the email
// and password are right. The caller must still call CheckTOTP before it
// treats the user as logged in.
//
// It returns ErrInvalidCredentials for an unknown email, a wrong password or
// an account that cannot log in (not set up, or disabled), and
// ErrTooManyAttempts while the account is throttled. Two of these say more
// to errors.Is, for the audit log only: ErrWrongPassword and
// ErrAccountThrottled mean the account exists.
func (s *Service) CheckPassword(ctx context.Context, email, password string) (User, error) {
	now := s.now()

	if s.guard.isBlocked(email, now) {
		return User{}, s.throttled(ctx, email)
	}

	row, err := s.queries.GetUserByEmail(ctx, email)
	if err != nil && !store.IsNotFound(err) {
		return User{}, fmt.Errorf("getting user by email: %w", err)
	}

	isKnown := err == nil
	if !isKnown || !canLogIn(row) {
		// Spend the same time as a real check, so the response does not
		// show whether the account exists.
		if err := burnPasswordCheck(password); err != nil {
			return User{}, err
		}

		s.guard.fail(email, now)

		return User{}, ErrInvalidCredentials
	}

	isMatch, err := verifyPassword(*row.PasswordHash, password)
	if err != nil {
		return User{}, fmt.Errorf("verifying password: %w", err)
	}

	if !isMatch {
		s.guard.fail(email, now)

		return User{}, ErrWrongPassword
	}

	return toUser(row), nil
}

// throttled returns the error for a login that is refused for too many
// failed attempts: ErrAccountThrottled when the email is that of an account
// that can sign in, plain ErrTooManyAttempts otherwise. The account is
// looked up for an unknown email too, so the two take the same time.
func (s *Service) throttled(ctx context.Context, email string) error {
	row, err := s.queries.GetUserByEmail(ctx, email)
	if err != nil || !canLogIn(row) {
		// Unknown, switched off, or the database did not answer: the
		// attempt is refused either way, and names nobody.
		return ErrTooManyAttempts
	}

	return ErrAccountThrottled
}

// CheckTOTP is step two of a login. It returns the user when the code is
// right and has not been used before. epoch is the user's SessionEpoch as
// it was at the password step.
//
// It returns ErrInvalidCode for a wrong or reused code, ErrInvalidCredentials
// when the account can no longer log in, ErrLoginStale when the account's
// sessions were ended since the password step, and ErrTooManyAttempts while
// the account is throttled.
func (s *Service) CheckTOTP(ctx context.Context, userID uuid.UUID, epoch int, code string) (User, error) {
	now := s.now()

	row, err := s.queries.GetUser(ctx, userID)
	if err != nil && !store.IsNotFound(err) {
		return User{}, fmt.Errorf("getting user: %w", err)
	}

	isKnown := err == nil
	if !isKnown || !canLogIn(row) {
		return User{}, ErrInvalidCredentials
	}

	// A password change or an account recovery since the password step
	// ends this login too: the password that was checked may be the old
	// one.
	if int(row.SessionEpoch) != epoch {
		return User{}, ErrLoginStale
	}

	if s.guard.isBlocked(row.Email, now) {
		return User{}, ErrTooManyAttempts
	}

	totpSecret, err := s.sealer.Open(row.TotpSecretEnc)
	if err != nil {
		return User{}, fmt.Errorf("opening totp secret: %w", err)
	}

	step, isMatch, err := matchTOTP(string(totpSecret), code, now)
	if err != nil {
		return User{}, err
	}

	if !isMatch {
		s.guard.fail(row.Email, now)

		return User{}, ErrInvalidCode
	}

	// The update only succeeds for a step newer than the last accepted one,
	// so a code that was already used (or an older one) is refused even when
	// two requests race.
	advanced, err := s.queries.AdvanceTOTPStep(ctx, store.AdvanceTOTPStepParams{ID: row.ID, Step: step})
	if err != nil {
		return User{}, fmt.Errorf("recording totp step: %w", err)
	}

	if advanced == 0 {
		s.guard.fail(row.Email, now)

		return User{}, ErrInvalidCode
	}

	s.guard.reset(row.Email)

	return toUser(row), nil
}

// ChangePassword replaces a user's password after checking the current one.
// It ends every session of the user; the returned User carries the new
// SessionEpoch so the caller can keep the current session alive.
//
// It returns ErrInvalidCredentials when the current password is wrong,
// ErrPasswordLength when the new one is outside the allowed length, and
// ErrTooManyAttempts while the account is throttled.
func (s *Service) ChangePassword(ctx context.Context, userID uuid.UUID, current, replacement string) (User, error) {
	now := s.now()

	row, err := s.queries.GetUser(ctx, userID)
	if err != nil && !store.IsNotFound(err) {
		return User{}, fmt.Errorf("getting user: %w", err)
	}

	isKnown := err == nil
	if !isKnown || !canLogIn(row) {
		return User{}, ErrInvalidCredentials
	}

	if s.guard.isBlocked(row.Email, now) {
		return User{}, ErrTooManyAttempts
	}

	isMatch, err := verifyPassword(*row.PasswordHash, current)
	if err != nil {
		return User{}, fmt.Errorf("verifying password: %w", err)
	}

	if !isMatch {
		s.guard.fail(row.Email, now)

		return User{}, ErrInvalidCredentials
	}

	hash, err := hashPassword(replacement)
	if err != nil {
		return User{}, err
	}

	// Written only if the sessions were not ended while the old password
	// was checked and the new one hashed. Otherwise an account recovery in
	// that time would be overwritten with a password the recovery meant to
	// replace.
	epoch, err := s.queries.SetPasswordHash(ctx, store.SetPasswordHashParams{
		ID:           row.ID,
		PasswordHash: &hash,
		SessionEpoch: row.SessionEpoch,
	})
	if err != nil {
		if store.IsNotFound(err) {
			return User{}, ErrSessionInvalid
		}

		return User{}, fmt.Errorf("saving password: %w", err)
	}

	user := toUser(row)
	user.SessionEpoch = int(epoch)

	return user, nil
}

// SessionUser returns the user a session belongs to, checking that the
// session is still good. epoch is the SessionEpoch stored in the session when
// it was created.
//
// It returns ErrSessionInvalid when the user is gone or disabled, or when
// their sessions were ended after this one was created.
func (s *Service) SessionUser(ctx context.Context, userID uuid.UUID, epoch int) (User, error) {
	row, err := s.queries.GetUser(ctx, userID)
	if err != nil {
		if store.IsNotFound(err) {
			return User{}, ErrSessionInvalid
		}

		return User{}, fmt.Errorf("getting session user: %w", err)
	}

	isStale := int(row.SessionEpoch) != epoch
	if row.DisabledAt != nil || isStale {
		return User{}, ErrSessionInvalid
	}

	return toUser(row), nil
}
