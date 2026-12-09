package access

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

// maxGrants caps how many role assignments and direct permissions one user
// may hold, so a single request cannot write an unbounded number of rows.
const maxGrants = 500

// RoleGrant gives a user a role, for one group or for all groups.
type RoleGrant struct {
	RoleID uuid.UUID
	// GroupID is nil when the role applies to all groups.
	GroupID *uuid.UUID
}

// PermissionGrant gives a user one permission directly, for one group or
// for all groups. Direct permissions only ever add access.
type PermissionGrant struct {
	Permission Permission
	// GroupID is nil when the permission applies to all groups.
	GroupID *uuid.UUID
}

// Grants is everything given to one user.
type Grants struct {
	Roles       []RoleGrant
	Permissions []PermissionGrant
}

// UserGrants returns the roles and direct permissions given to a user.
func (s *Service) UserGrants(ctx context.Context, userID uuid.UUID) (Grants, error) {
	return userGrants(ctx, s.queries, userID)
}

// SetUserGrants replaces everything given to a user with grants. The caller
// must have checked that the user exists.
//
// It returns ErrUnknownPermission, ErrUnknownRole or ErrUnknownGroup when a
// grant names something that does not exist, and ErrTooManyGrants when the
// list is longer than Kaze allows.
func (s *Service) SetUserGrants(ctx context.Context, userID uuid.UUID, grants Grants) (Grants, error) {
	if len(grants.Roles)+len(grants.Permissions) > maxGrants {
		return Grants{}, ErrTooManyGrants
	}

	for _, grant := range grants.Permissions {
		if !Valid(string(grant.Permission)) {
			return Grants{}, ErrUnknownPermission
		}
	}

	var saved Grants

	err := store.InTx(ctx, s.pool, func(q *store.Queries) error {
		// Two replacements for the same user wait for each other here.
		// Without the lock each could delete before the other inserts, and
		// the user would end up with both sets together.
		if _, err := q.GetUserForUpdate(ctx, userID); err != nil {
			if store.IsNotFound(err) {
				return ErrUserNotFound
			}

			return fmt.Errorf("locking user %s: %w", userID, err)
		}

		if err := checkGrantTargets(ctx, q, grants); err != nil {
			return err
		}

		if err := q.DeleteRoleAssignmentsForUser(ctx, userID); err != nil {
			return fmt.Errorf("clearing role assignments: %w", err)
		}

		if err := q.DeleteUserPermissionsForUser(ctx, userID); err != nil {
			return fmt.Errorf("clearing direct permissions: %w", err)
		}

		if err := insertGrants(ctx, q, userID, grants); err != nil {
			return err
		}

		var err error

		saved, err = userGrants(ctx, q, userID)

		return err
	})
	if err != nil {
		return Grants{}, err
	}

	return saved, nil
}

// checkGrantTargets makes sure every role and group named in grants exists.
func checkGrantTargets(ctx context.Context, q *store.Queries, grants Grants) error {
	roleIDs := make([]uuid.UUID, 0, len(grants.Roles))
	groupIDs := make([]uuid.UUID, 0, len(grants.Roles)+len(grants.Permissions))

	for _, grant := range grants.Roles {
		roleIDs = append(roleIDs, grant.RoleID)

		if grant.GroupID != nil {
			groupIDs = append(groupIDs, *grant.GroupID)
		}
	}

	for _, grant := range grants.Permissions {
		if grant.GroupID != nil {
			groupIDs = append(groupIDs, *grant.GroupID)
		}
	}

	roleIDs = uniqueIDs(roleIDs)
	groupIDs = uniqueIDs(groupIDs)

	foundRoles, err := q.CountRolesByIDs(ctx, roleIDs)
	if err != nil {
		return fmt.Errorf("checking roles: %w", err)
	}

	if int(foundRoles) != len(roleIDs) {
		return ErrUnknownRole
	}

	foundGroups, err := q.CountGroupsByIDs(ctx, groupIDs)
	if err != nil {
		return fmt.Errorf("checking groups: %w", err)
	}

	if int(foundGroups) != len(groupIDs) {
		return ErrUnknownGroup
	}

	return nil
}

func insertGrants(ctx context.Context, q *store.Queries, userID uuid.UUID, grants Grants) error {
	for _, grant := range grants.Roles {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generating role assignment id: %w", err)
		}

		err = q.InsertRoleAssignment(ctx, store.InsertRoleAssignmentParams{
			ID:      id,
			UserID:  userID,
			RoleID:  grant.RoleID,
			GroupID: grant.GroupID,
		})
		if err != nil {
			return fmt.Errorf("inserting role assignment: %w", err)
		}
	}

	for _, grant := range grants.Permissions {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generating permission grant id: %w", err)
		}

		err = q.InsertUserPermission(ctx, store.InsertUserPermissionParams{
			ID:         id,
			UserID:     userID,
			Permission: string(grant.Permission),
			GroupID:    grant.GroupID,
		})
		if err != nil {
			return fmt.Errorf("inserting direct permission: %w", err)
		}
	}

	return nil
}

func userGrants(ctx context.Context, q *store.Queries, userID uuid.UUID) (Grants, error) {
	roles, err := q.ListRoleAssignmentsForUser(ctx, userID)
	if err != nil {
		return Grants{}, fmt.Errorf("listing role assignments: %w", err)
	}

	permissions, err := q.ListUserPermissions(ctx, userID)
	if err != nil {
		return Grants{}, fmt.Errorf("listing direct permissions: %w", err)
	}

	grants := Grants{
		Roles:       make([]RoleGrant, 0, len(roles)),
		Permissions: make([]PermissionGrant, 0, len(permissions)),
	}

	for _, row := range roles {
		grants.Roles = append(grants.Roles, RoleGrant{RoleID: row.RoleID, GroupID: row.GroupID})
	}

	for _, row := range permissions {
		grants.Permissions = append(grants.Permissions, PermissionGrant{
			Permission: Permission(row.Permission),
			GroupID:    row.GroupID,
		})
	}

	return grants, nil
}

// uniqueIDs returns ids sorted and without repeats.
func uniqueIDs(ids []uuid.UUID) []uuid.UUID {
	slices.SortFunc(ids, func(a, b uuid.UUID) int {
		return slices.Compare(a[:], b[:])
	})

	return slices.Compact(ids)
}
