package access

import (
	"context"
	"fmt"

	"github.com/kychongdev/kaze/internal/store"
)

// starterRolesKey marks, in app_state, that the starter roles were created.
const starterRolesKey = "starter_roles_seeded"

// SeedStarterRoles creates the Admin, Operator and Viewer roles the first
// time the server starts. It runs once for the life of the database: roles
// that are edited or deleted afterwards are not brought back.
func (s *Service) SeedStarterRoles(ctx context.Context) error {
	return store.InTx(ctx, s.pool, func(q *store.Queries) error {
		claimed, err := q.ClaimAppState(ctx, store.ClaimAppStateParams{Key: starterRolesKey, Value: "1"})
		if err != nil {
			return fmt.Errorf("claiming starter role seeding: %w", err)
		}

		if claimed == 0 {
			return nil
		}

		for _, starter := range StarterRoles() {
			permissions, err := checkPermissions(starter.Permissions)
			if err != nil {
				return err
			}

			_, err = insertRole(ctx, q, insertRoleParams{
				name:        starter.Name,
				description: starter.Description,
				permissions: permissions,
				isStarter:   true,
			})
			if err != nil {
				return fmt.Errorf("creating starter role: %w", err)
			}
		}

		return nil
	})
}
