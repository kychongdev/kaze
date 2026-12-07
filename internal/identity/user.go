package identity

import (
	"context"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

const (
	maxEmailLength = 254
	maxNameLength  = 100
)

// CreateParams describes a new user.
type CreateParams struct {
	Email        string
	Name         string
	IsSuperadmin bool
	// CreatedBy is the user who made the account; nil when it was made from
	// the command line.
	CreatedBy *uuid.UUID
}

// UpdateParams lists the changes to make to a user. A nil field is left as
// it is.
type UpdateParams struct {
	Name         *string
	IsSuperadmin *bool
	IsDisabled   *bool
}

// Get returns one user. It returns ErrNotFound when the ID is unknown.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (User, error) {
	row, err := s.queries.GetUser(ctx, id)
	if err != nil {
		if store.IsNotFound(err) {
			return User{}, ErrNotFound
		}

		return User{}, fmt.Errorf("getting user: %w", err)
	}

	return toUser(row), nil
}

// ByEmail returns the user with an email address. The admin commands use it,
// where an operator names a user by email rather than by ID.
func (s *Service) ByEmail(ctx context.Context, email string) (User, error) {
	normalized, err := normalizeEmail(email)
	if err != nil {
		return User{}, err
	}

	row, err := s.queries.GetUserByEmail(ctx, normalized)
	if err != nil {
		if store.IsNotFound(err) {
			return User{}, ErrNotFound
		}

		return User{}, fmt.Errorf("getting user by email: %w", err)
	}

	return toUser(row), nil
}

// List returns every user, oldest first.
func (s *Service) List(ctx context.Context) ([]User, error) {
	rows, err := s.queries.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}

	users := make([]User, 0, len(rows))
	for _, row := range rows {
		users = append(users, toUser(row))
	}

	return users, nil
}

// Create adds a user and a one-time setup link for them. The user cannot log
// in until they open the link and choose a password and TOTP.
//
// It returns ErrInvalidEmail or ErrInvalidName for bad input and
// ErrEmailTaken when the email belongs to another user.
func (s *Service) Create(ctx context.Context, params CreateParams) (User, SetupLink, error) {
	email, err := normalizeEmail(params.Email)
	if err != nil {
		return User{}, SetupLink{}, err
	}

	name, err := normalizeName(params.Name)
	if err != nil {
		return User{}, SetupLink{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return User{}, SetupLink{}, fmt.Errorf("generating user id: %w", err)
	}

	var (
		user User
		link SetupLink
	)

	err = store.InTx(ctx, s.pool, func(q *store.Queries) error {
		row, err := q.CreateUser(ctx, store.CreateUserParams{
			ID:           id,
			Email:        email,
			Name:         name,
			IsSuperadmin: params.IsSuperadmin,
		})
		if err != nil {
			if store.IsUniqueViolation(err) {
				return ErrEmailTaken
			}

			return fmt.Errorf("inserting user: %w", err)
		}

		user = toUser(row)

		link, err = s.insertSetupLink(ctx, q, row.ID, params.CreatedBy)

		return err
	})
	if err != nil {
		return User{}, SetupLink{}, err
	}

	return user, link, nil
}

// Update changes a user's name, superadmin flag or disabled state. Disabling
// a user ends their sessions.
//
// It returns ErrNotFound when the ID is unknown and ErrLastSuperadmin when
// the change would leave no active superadmin.
func (s *Service) Update(ctx context.Context, id uuid.UUID, params UpdateParams) (User, error) {
	if params.Name != nil {
		name, err := normalizeName(*params.Name)
		if err != nil {
			return User{}, err
		}

		params.Name = &name
	}

	isDemoting := params.IsSuperadmin != nil && !*params.IsSuperadmin
	isDisabling := params.IsDisabled != nil && *params.IsDisabled

	var user User

	err := store.InTx(ctx, s.pool, func(q *store.Queries) error {
		if isDemoting || isDisabling {
			if err := keepOneSuperadmin(ctx, q, id); err != nil {
				return err
			}
		}

		row, err := q.UpdateUser(ctx, store.UpdateUserParams{
			ID:           id,
			Name:         params.Name,
			IsSuperadmin: params.IsSuperadmin,
			Disabled:     params.IsDisabled,
		})
		if err != nil {
			if store.IsNotFound(err) {
				return ErrNotFound
			}

			return fmt.Errorf("updating user: %w", err)
		}

		if isDisabling {
			// Sessions made before now must not come back if the user is
			// enabled again later.
			if err := q.BumpSessionEpoch(ctx, id); err != nil {
				return fmt.Errorf("ending sessions: %w", err)
			}

			row.SessionEpoch++
		}

		user = toUser(row)

		return nil
	})
	if err != nil {
		return User{}, err
	}

	return user, nil
}

// Delete removes a user and, through the database, their role assignments,
// direct permissions and setup links. Audit entries about them are kept.
//
// It returns ErrNotFound when the ID is unknown and ErrLastSuperadmin when
// the user is the only active superadmin.
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	return store.InTx(ctx, s.pool, func(q *store.Queries) error {
		if err := keepOneSuperadmin(ctx, q, id); err != nil {
			return err
		}

		deleted, err := q.DeleteUser(ctx, id)
		if err != nil {
			return fmt.Errorf("deleting user: %w", err)
		}

		if deleted == 0 {
			return ErrNotFound
		}

		return nil
	})
}

// keepOneSuperadmin returns ErrLastSuperadmin when user id is the only active
// superadmin. It locks the active superadmin rows for the rest of the
// transaction, so two requests cannot each remove "the other" superadmin and
// leave none.
func keepOneSuperadmin(ctx context.Context, q *store.Queries, id uuid.UUID) error {
	superadmins, err := q.LockActiveSuperadmins(ctx)
	if err != nil {
		return fmt.Errorf("locking superadmins: %w", err)
	}

	if len(superadmins) == 1 && slices.Contains(superadmins, id) {
		return ErrLastSuperadmin
	}

	return nil
}

// normalizeEmail trims the address and checks that it is a bare email
// address, not a "Name <address>" form.
func normalizeEmail(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	if email == "" || len(email) > maxEmailLength {
		return "", ErrInvalidEmail
	}

	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email {
		// The parse error is not kept: it would repeat the address.
		return "", ErrInvalidEmail
	}

	return email, nil
}

func normalizeName(raw string) (string, error) {
	name := strings.TrimSpace(raw)

	length := utf8.RuneCountInString(name)
	if length == 0 || length > maxNameLength {
		return "", ErrInvalidName
	}

	return name, nil
}
