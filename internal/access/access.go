package access

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/store"
)

const (
	maxNameLength        = 64
	maxDescriptionLength = 500
)

// Errors returned by Service. Callers match them with errors.Is.
var (
	// ErrRoleNotFound is returned when no role has the given ID.
	ErrRoleNotFound = errors.New("access: role not found")
	// ErrGroupNotFound is returned when no server group has the given ID.
	ErrGroupNotFound = errors.New("access: group not found")
	// ErrGroupInUse is returned when a group that still has servers,
	// uptime checks or backup destinations is deleted.
	ErrGroupInUse = errors.New("access: group still has servers, uptime checks or backup destinations")
	// ErrNameTaken is returned when another role or group has the name.
	ErrNameTaken = errors.New("access: name already in use")
	// ErrInvalidName is returned when a name is empty or too long.
	ErrInvalidName = errors.New("access: name must be 1 to 64 characters")
	// ErrInvalidDescription is returned when a description is too long.
	ErrInvalidDescription = errors.New("access: description must be at most 500 characters")
	// ErrUnknownPermission is returned when a permission is not in the catalog.
	ErrUnknownPermission = errors.New("access: unknown permission")
	// ErrUnknownRole is returned when a grant names a role that does not exist.
	ErrUnknownRole = errors.New("access: grant refers to an unknown role")
	// ErrTooManyGrants is returned when one user is given more grants than allowed.
	ErrTooManyGrants = errors.New("access: too many grants for one user")
	// ErrUnknownGroup is returned when a grant names a group that does not exist.
	ErrUnknownGroup = errors.New("access: grant refers to an unknown group")
	// ErrUserNotFound is returned when the user whose grants are replaced
	// does not exist (any more).
	ErrUserNotFound = errors.New("access: user not found")
)

// Subject is the user a decision is made about.
type Subject struct {
	ID           uuid.UUID
	IsSuperadmin bool
}

// Service answers permission questions and manages what they are based on:
// roles, server groups and the grants given to users. It is the only place
// access is decided.
type Service struct {
	pool    *pgxpool.Pool
	queries *store.Queries
}

// New returns a Service reading and writing grants through pool.
func New(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, queries: store.New(pool)}
}

// Can reports whether the subject holds permission p for the given group.
//
// A user's access is everything their roles give for that group, plus their
// direct permissions for it. Grants made for "all groups" count for every
// group. Superadmins can do everything. There are no deny rules.
func (s *Service) Can(ctx context.Context, subject Subject, p Permission, groupID uuid.UUID) (bool, error) {
	if subject.IsSuperadmin {
		return true, nil
	}

	isAllowed, err := s.queries.HasPermission(ctx, store.HasPermissionParams{
		UserID:     subject.ID,
		Permission: string(p),
		GroupID:    &groupID,
	})
	if err != nil {
		return false, fmt.Errorf("checking permission: %w", err)
	}

	return isAllowed, nil
}

// Scope says where a subject holds one permission.
type Scope struct {
	// All is true when the permission applies to every group.
	All bool
	// Groups lists the single groups it applies to when All is false.
	Groups []uuid.UUID
}

// Any reports whether the permission is held anywhere at all.
func (s Scope) Any() bool {
	return s.All || len(s.Groups) > 0
}

// Contains reports whether the scope covers the group.
func (s Scope) Contains(groupID uuid.UUID) bool {
	return s.All || slices.Contains(s.Groups, groupID)
}

// ScopeOf returns the groups for which the subject holds permission p.
func (s *Service) ScopeOf(ctx context.Context, subject Subject, p Permission) (Scope, error) {
	if subject.IsSuperadmin {
		return Scope{All: true, Groups: []uuid.UUID{}}, nil
	}

	rows, err := s.queries.ListEffectivePermissions(ctx, subject.ID)
	if err != nil {
		return Scope{}, fmt.Errorf("listing effective permissions: %w", err)
	}

	scope := Scope{Groups: []uuid.UUID{}}

	for _, row := range rows {
		if row.Permission != string(p) {
			continue
		}

		if row.GroupID == nil {
			return Scope{All: true, Groups: []uuid.UUID{}}, nil
		}

		scope.Groups = append(scope.Groups, *row.GroupID)
	}

	return scope, nil
}

// Effective is everything a subject may do, for display.
type Effective struct {
	IsSuperadmin bool
	// AllGroups holds permissions that apply to every group.
	AllGroups []Permission
	// Groups holds the extra permissions that apply to single groups.
	Groups map[uuid.UUID][]Permission
}

// VisibleGroups reports which groups the subject has any access to.
func (e Effective) VisibleGroups() Scope {
	if e.IsSuperadmin || len(e.AllGroups) > 0 {
		return Scope{All: true, Groups: []uuid.UUID{}}
	}

	return Scope{Groups: slices.Collect(maps.Keys(e.Groups))}
}

// EffectiveFor lists the subject's permissions. Names that are no longer in
// the catalog are left out. For a superadmin both lists are empty, because
// the flag already means "everything".
func (s *Service) EffectiveFor(ctx context.Context, subject Subject) (Effective, error) {
	effective := Effective{
		IsSuperadmin: subject.IsSuperadmin,
		AllGroups:    []Permission{},
		Groups:       map[uuid.UUID][]Permission{},
	}

	if subject.IsSuperadmin {
		return effective, nil
	}

	rows, err := s.queries.ListEffectivePermissions(ctx, subject.ID)
	if err != nil {
		return Effective{}, fmt.Errorf("listing effective permissions: %w", err)
	}

	everywhere := map[Permission]struct{}{}

	for _, row := range rows {
		if row.GroupID == nil && Valid(row.Permission) {
			everywhere[Permission(row.Permission)] = struct{}{}
		}
	}

	effective.AllGroups = slices.Sorted(maps.Keys(everywhere))

	for _, row := range rows {
		if row.GroupID == nil || !Valid(row.Permission) {
			continue
		}

		p := Permission(row.Permission)
		if _, isEverywhere := everywhere[p]; isEverywhere {
			continue
		}

		effective.Groups[*row.GroupID] = append(effective.Groups[*row.GroupID], p)
	}

	for _, permissions := range effective.Groups {
		slices.Sort(permissions)
	}

	return effective, nil
}

// normalizeName trims a role or group name and checks its length.
func normalizeName(raw string) (string, error) {
	name := strings.TrimSpace(raw)

	length := utf8.RuneCountInString(name)
	if length == 0 || length > maxNameLength {
		return "", ErrInvalidName
	}

	return name, nil
}

// normalizeDescription trims a description and checks its length.
func normalizeDescription(raw string) (string, error) {
	description := strings.TrimSpace(raw)
	if utf8.RuneCountInString(description) > maxDescriptionLength {
		return "", ErrInvalidDescription
	}

	return description, nil
}

// normalizeText applies normalizeName and normalizeDescription to the fields
// of an update that are set.
func normalizeText(name, description *string) (*string, *string, error) {
	if name != nil {
		normalized, err := normalizeName(*name)
		if err != nil {
			return nil, nil, err
		}

		name = &normalized
	}

	if description != nil {
		normalized, err := normalizeDescription(*description)
		if err != nil {
			return nil, nil, err
		}

		description = &normalized
	}

	return name, description, nil
}
