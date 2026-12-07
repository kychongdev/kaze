package access

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

// Role is a named set of permissions that can be given to users.
type Role struct {
	ID          uuid.UUID
	Name        string
	Description string
	// IsStarter marks the roles Kaze created on first start. It is only a
	// label: starter roles can be changed and deleted like any other.
	IsStarter   bool
	Permissions []Permission
}

// RoleParams describes a new role.
type RoleParams struct {
	Name        string
	Description string
	Permissions []Permission
}

// RoleUpdate lists the changes to make to a role. A nil field is left as it
// is. A non-nil Permissions replaces the whole set.
type RoleUpdate struct {
	Name        *string
	Description *string
	Permissions *[]Permission
}

// ListRoles returns every role with its permissions, ordered by name.
func (s *Service) ListRoles(ctx context.Context) ([]Role, error) {
	rows, err := s.queries.ListRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing roles: %w", err)
	}

	// One query for all permissions, instead of one per role.
	grants, err := s.queries.ListAllRolePermissions(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing role permissions: %w", err)
	}

	byRole := make(map[uuid.UUID][]Permission, len(rows))
	for _, grant := range grants {
		byRole[grant.RoleID] = append(byRole[grant.RoleID], Permission(grant.Permission))
	}

	roles := make([]Role, 0, len(rows))
	for _, row := range rows {
		roles = append(roles, toRole(row, byRole[row.ID]))
	}

	return roles, nil
}

// GetRole returns one role. It returns ErrRoleNotFound when the ID is unknown.
func (s *Service) GetRole(ctx context.Context, id uuid.UUID) (Role, error) {
	return getRole(ctx, s.queries, id)
}

// CreateRole adds a role.
//
// It returns ErrInvalidName or ErrInvalidDescription for bad text,
// ErrUnknownPermission when a permission is not in the catalog, and
// ErrNameTaken when another role has the name.
func (s *Service) CreateRole(ctx context.Context, params RoleParams) (Role, error) {
	name, err := normalizeName(params.Name)
	if err != nil {
		return Role{}, err
	}

	description, err := normalizeDescription(params.Description)
	if err != nil {
		return Role{}, err
	}

	permissions, err := checkPermissions(params.Permissions)
	if err != nil {
		return Role{}, err
	}

	var role Role

	err = store.InTx(ctx, s.pool, func(q *store.Queries) error {
		role, err = insertRole(ctx, q, insertRoleParams{
			name:        name,
			description: description,
			permissions: permissions,
		})

		return err
	})
	if err != nil {
		return Role{}, err
	}

	return role, nil
}

// UpdateRole changes a role's name, description or permissions. Changing the
// permissions changes what every user holding the role may do, at once.
//
// It returns ErrRoleNotFound when the ID is unknown, and the same input
// errors as CreateRole.
func (s *Service) UpdateRole(ctx context.Context, id uuid.UUID, update RoleUpdate) (Role, error) {
	name, description, err := normalizeText(update.Name, update.Description)
	if err != nil {
		return Role{}, err
	}

	var permissions []string

	if update.Permissions != nil {
		permissions, err = checkPermissions(*update.Permissions)
		if err != nil {
			return Role{}, err
		}
	}

	var role Role

	err = store.InTx(ctx, s.pool, func(q *store.Queries) error {
		_, err := q.UpdateRole(ctx, store.UpdateRoleParams{ID: id, Name: name, Description: description})
		if err != nil {
			return roleWriteError(err, "updating role")
		}

		if update.Permissions != nil {
			if err := replaceRolePermissions(ctx, q, id, permissions); err != nil {
				return err
			}
		}

		role, err = getRole(ctx, q, id)

		return err
	})
	if err != nil {
		return Role{}, err
	}

	return role, nil
}

// DeleteRole removes a role. Users who held it lose what it gave them.
// It returns ErrRoleNotFound when the ID is unknown.
func (s *Service) DeleteRole(ctx context.Context, id uuid.UUID) error {
	deleted, err := s.queries.DeleteRole(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting role: %w", err)
	}

	if deleted == 0 {
		return ErrRoleNotFound
	}

	return nil
}

type insertRoleParams struct {
	name        string
	description string
	permissions []string
	isStarter   bool
}

// insertRole stores a role and its permissions. Input must be checked already.
func insertRole(ctx context.Context, q *store.Queries, params insertRoleParams) (Role, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Role{}, fmt.Errorf("generating role id: %w", err)
	}

	row, err := q.CreateRole(ctx, store.CreateRoleParams{
		ID:          id,
		Name:        params.name,
		Description: params.description,
		IsStarter:   params.isStarter,
	})
	if err != nil {
		return Role{}, roleWriteError(err, "inserting role")
	}

	err = q.AddRolePermissions(ctx, store.AddRolePermissionsParams{RoleID: id, Permissions: params.permissions})
	if err != nil {
		return Role{}, fmt.Errorf("inserting role permissions: %w", err)
	}

	return getRole(ctx, q, row.ID)
}

func replaceRolePermissions(ctx context.Context, q *store.Queries, id uuid.UUID, permissions []string) error {
	if err := q.DeleteRolePermissions(ctx, id); err != nil {
		return fmt.Errorf("clearing role permissions: %w", err)
	}

	err := q.AddRolePermissions(ctx, store.AddRolePermissionsParams{RoleID: id, Permissions: permissions})
	if err != nil {
		return fmt.Errorf("inserting role permissions: %w", err)
	}

	return nil
}

func getRole(ctx context.Context, q *store.Queries, id uuid.UUID) (Role, error) {
	row, err := q.GetRole(ctx, id)
	if err != nil {
		return Role{}, roleWriteError(err, "getting role")
	}

	names, err := q.ListRolePermissions(ctx, id)
	if err != nil {
		return Role{}, fmt.Errorf("listing role permissions: %w", err)
	}

	permissions := make([]Permission, 0, len(names))
	for _, name := range names {
		permissions = append(permissions, Permission(name))
	}

	return toRole(row, permissions), nil
}

// roleWriteError turns database errors about roles into the package's errors.
func roleWriteError(err error, doing string) error {
	switch {
	case store.IsNotFound(err):
		return ErrRoleNotFound
	case store.IsUniqueViolation(err):
		return ErrNameTaken
	default:
		return fmt.Errorf("%s: %w", doing, err)
	}
}

func toRole(row store.Role, permissions []Permission) Role {
	if permissions == nil {
		permissions = []Permission{}
	}

	return Role{
		ID:          row.ID,
		Name:        row.Name,
		Description: row.Description,
		IsStarter:   row.IsStarter,
		Permissions: permissions,
	}
}

// checkPermissions returns the permissions as sorted, unique strings. It
// returns ErrUnknownPermission when one is not in the catalog.
func checkPermissions(permissions []Permission) ([]string, error) {
	names := make([]string, 0, len(permissions))

	for _, p := range permissions {
		if !Valid(string(p)) {
			return nil, ErrUnknownPermission
		}

		names = append(names, string(p))
	}

	slices.Sort(names)

	return slices.Compact(names), nil
}
