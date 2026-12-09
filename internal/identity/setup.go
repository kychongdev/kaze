package identity

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
)

// SetupLink is a one-time link that lets a user choose a password and enrol
// TOTP. The token is shown once and only its hash is stored.
type SetupLink struct {
	Token     string
	ExpiresAt time.Time
}

// SetupInfo is what the setup page shows a user who opened a valid link.
type SetupInfo struct {
	Email string
	Name  string
	// TOTPSecret is the base32 secret, for typing into an authenticator app.
	TOTPSecret string
	// TOTPURL is the same secret as an otpauth URL, for a QR code.
	TOTPURL   string
	ExpiresAt time.Time
}

// NewSetupLink issues a fresh setup link for a user and closes any older one.
// It is used to resend a lost link and to reset a password and TOTP: the
// user's current credentials keep working until they finish the new link.
//
// It returns ErrNotFound when the user ID is unknown.
func (s *Service) NewSetupLink(ctx context.Context, userID uuid.UUID, createdBy *uuid.UUID) (SetupLink, error) {
	var link SetupLink

	err := store.InTx(ctx, s.pool, func(q *store.Queries) error {
		// Locked, so two reissues for the same user run one after the
		// other: the second then closes the link the first made. Without
		// it, both would close the older links and each add one, leaving
		// two valid links.
		if _, err := q.GetUserForUpdate(ctx, userID); err != nil {
			if store.IsNotFound(err) {
				return ErrNotFound
			}

			return fmt.Errorf("locking user: %w", err)
		}

		err := q.CloseSetupLinksForUser(ctx, store.CloseSetupLinksForUserParams{
			UserID: userID,
			Now:    new(s.now()),
		})
		if err != nil {
			return fmt.Errorf("closing earlier setup links: %w", err)
		}

		link, err = s.insertSetupLink(ctx, q, userID, createdBy)

		return err
	})
	if err != nil {
		return SetupLink{}, err
	}

	return link, nil
}

// Setup opens a setup link and returns what the user needs to enrol TOTP.
// The TOTP secret is created the first time the link is opened and stays the
// same until the link is used or expires.
//
// It returns ErrSetupLinkInvalid when the token is unknown, expired, already
// used, or belongs to a disabled user.
func (s *Service) Setup(ctx context.Context, token string) (SetupInfo, error) {
	var info SetupInfo

	err := store.InTx(ctx, s.pool, func(q *store.Queries) error {
		link, user, err := s.openSetupLink(ctx, q, token)
		if err != nil {
			return err
		}

		totpSecret, err := s.setupTOTPSecret(ctx, q, link, user.Email)
		if err != nil {
			return err
		}

		info = SetupInfo{
			Email:      user.Email,
			Name:       user.Name,
			TOTPSecret: totpSecret,
			TOTPURL:    totpURL(totpSecret, user.Email),
			ExpiresAt:  link.ExpiresAt,
		}

		return nil
	})
	if err != nil {
		return SetupInfo{}, err
	}

	return info, nil
}

// CompleteSetup sets the user's password and confirms their TOTP, then closes
// the link. Any session the user had is ended.
//
// It returns ErrSetupLinkInvalid for a bad link, ErrPasswordLength for a
// password outside the allowed length, and ErrInvalidCode when the code does
// not match the secret Setup returned.
func (s *Service) CompleteSetup(ctx context.Context, token, password, code string) (User, error) {
	var user User

	err := store.InTx(ctx, s.pool, func(q *store.Queries) error {
		link, row, err := s.openSetupLink(ctx, q, token)
		if err != nil {
			return err
		}

		if len(link.TotpSecretEnc) == 0 {
			// The link was never opened with Setup, so there is no secret
			// the code could have come from.
			return ErrInvalidCode
		}

		totpSecret, err := s.sealer.Open(link.TotpSecretEnc)
		if err != nil {
			return fmt.Errorf("opening totp secret: %w", err)
		}

		step, isMatch, err := matchTOTP(string(totpSecret), code, s.now())
		if err != nil {
			return err
		}

		if !isMatch {
			return ErrInvalidCode
		}

		// Hashing is slow on purpose. It runs only after the link and the
		// code were accepted, so it cannot be triggered by guessing.
		hash, err := hashPassword(password)
		if err != nil {
			return err
		}

		user, err = s.finishSetup(ctx, q, link, finishParams{
			userID:       row.ID,
			passwordHash: hash,
			totpStep:     step,
		})

		return err
	})
	if err != nil {
		return User{}, err
	}

	return user, nil
}

// finishParams carries the results of the checks in CompleteSetup.
type finishParams struct {
	userID       uuid.UUID
	passwordHash string
	totpStep     int64
}

// finishSetup writes the new credentials, closes every open link of the user
// and returns the user as they are now.
func (s *Service) finishSetup(
	ctx context.Context,
	q *store.Queries,
	link store.SetupLink,
	params finishParams,
) (User, error) {
	now := s.now()

	err := q.CompleteUserSetup(ctx, store.CompleteUserSetupParams{
		ID:            params.userID,
		PasswordHash:  &params.passwordHash,
		TotpSecretEnc: link.TotpSecretEnc,
		TotpLastStep:  params.totpStep,
	})
	if err != nil {
		return User{}, fmt.Errorf("saving credentials: %w", err)
	}

	used, err := q.MarkSetupLinkUsed(ctx, store.MarkSetupLinkUsedParams{ID: link.ID, Now: &now})
	if err != nil {
		return User{}, fmt.Errorf("closing setup link: %w", err)
	}

	if used == 0 {
		return User{}, ErrSetupLinkInvalid
	}

	err = q.CloseSetupLinksForUser(ctx, store.CloseSetupLinksForUserParams{UserID: params.userID, Now: &now})
	if err != nil {
		return User{}, fmt.Errorf("closing other setup links: %w", err)
	}

	updated, err := q.GetUser(ctx, params.userID)
	if err != nil {
		return User{}, fmt.Errorf("reloading user: %w", err)
	}

	return toUser(updated), nil
}

// openSetupLink finds a usable link by its token and locks its user and
// then the link, so the same link cannot be completed twice at once and a
// reissue for the same user waits. The user comes first, as in
// NewSetupLink: the same order everywhere means no deadlock.
func (s *Service) openSetupLink(
	ctx context.Context,
	q *store.Queries,
	token string,
) (store.SetupLink, store.User, error) {
	tokenHash := secret.HashToken(token)

	userID, err := q.GetOpenSetupLinkUserID(ctx, store.GetOpenSetupLinkUserIDParams{
		TokenHash: tokenHash,
		Now:       s.now(),
	})
	if err != nil {
		if store.IsNotFound(err) {
			return store.SetupLink{}, store.User{}, ErrSetupLinkInvalid
		}

		return store.SetupLink{}, store.User{}, fmt.Errorf("finding setup link: %w", err)
	}

	user, err := q.GetUserForUpdate(ctx, userID)
	if err != nil {
		if store.IsNotFound(err) {
			return store.SetupLink{}, store.User{}, ErrSetupLinkInvalid
		}

		return store.SetupLink{}, store.User{}, fmt.Errorf("locking user of setup link: %w", err)
	}

	// Asked again under the lock: a reissue may have closed the link
	// while this request waited for the user.
	link, err := q.GetOpenSetupLinkForUpdate(ctx, store.GetOpenSetupLinkForUpdateParams{
		TokenHash: tokenHash,
		Now:       s.now(),
	})
	if err != nil {
		if store.IsNotFound(err) {
			return store.SetupLink{}, store.User{}, ErrSetupLinkInvalid
		}

		return store.SetupLink{}, store.User{}, fmt.Errorf("getting setup link: %w", err)
	}

	if link.UserID != user.ID || user.DisabledAt != nil {
		return store.SetupLink{}, store.User{}, ErrSetupLinkInvalid
	}

	return link, user, nil
}

// setupTOTPSecret returns the TOTP secret offered through a link, creating
// and storing it (encrypted) when the link is opened for the first time.
func (s *Service) setupTOTPSecret(
	ctx context.Context,
	q *store.Queries,
	link store.SetupLink,
	email string,
) (string, error) {
	if len(link.TotpSecretEnc) > 0 {
		opened, err := s.sealer.Open(link.TotpSecretEnc)
		if err != nil {
			return "", fmt.Errorf("opening totp secret: %w", err)
		}

		return string(opened), nil
	}

	totpSecret, err := newTOTPSecret(email)
	if err != nil {
		return "", err
	}

	sealed, err := s.sealer.Seal([]byte(totpSecret))
	if err != nil {
		return "", fmt.Errorf("sealing totp secret: %w", err)
	}

	err = q.SetSetupLinkTOTPSecret(ctx, store.SetSetupLinkTOTPSecretParams{
		ID:            link.ID,
		TotpSecretEnc: sealed,
	})
	if err != nil {
		return "", fmt.Errorf("storing totp secret: %w", err)
	}

	return totpSecret, nil
}

// insertSetupLink stores a new link for a user and returns its token.
func (s *Service) insertSetupLink(
	ctx context.Context,
	q *store.Queries,
	userID uuid.UUID,
	createdBy *uuid.UUID,
) (SetupLink, error) {
	token, hash, err := secret.NewToken()
	if err != nil {
		return SetupLink{}, fmt.Errorf("creating setup token: %w", err)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return SetupLink{}, fmt.Errorf("generating setup link id: %w", err)
	}

	row, err := q.CreateSetupLink(ctx, store.CreateSetupLinkParams{
		ID:        id,
		UserID:    userID,
		TokenHash: hash,
		CreatedBy: createdBy,
		ExpiresAt: s.now().Add(s.setupLinkTTL),
	})
	if err != nil {
		return SetupLink{}, fmt.Errorf("inserting setup link: %w", err)
	}

	return SetupLink{Token: token, ExpiresAt: row.ExpiresAt}, nil
}
