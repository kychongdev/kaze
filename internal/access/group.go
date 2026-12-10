package access

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

// Group is a server group: the unit that roles and permissions are given
// for. Servers join groups from phase 3 on.
type Group struct {
	ID          uuid.UUID
	Name        string
	Description string
}

// GroupUpdate lists the changes to make to a group. A nil field is left as
// it is.
type GroupUpdate struct {
	Name        *string
	Description *string
}

// ListGroups returns the groups inside scope, ordered by name.
func (s *Service) ListGroups(ctx context.Context, scope Scope) ([]Group, error) {
	rows, err := s.queries.ListGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing groups: %w", err)
	}

	groups := make([]Group, 0, len(rows))

	for _, row := range rows {
		if scope.Contains(row.ID) {
			groups = append(groups, toGroup(row))
		}
	}

	return groups, nil
}

// GetGroup returns one group. It returns ErrGroupNotFound when the ID is
// unknown.
func (s *Service) GetGroup(ctx context.Context, id uuid.UUID) (Group, error) {
	row, err := s.queries.GetGroup(ctx, id)
	if err != nil {
		return Group{}, groupWriteError(err, "getting group")
	}

	return toGroup(row), nil
}

// CreateGroup adds a server group.
//
// It returns ErrInvalidName or ErrInvalidDescription for bad text and
// ErrNameTaken when another group has the name.
func (s *Service) CreateGroup(ctx context.Context, name, description string) (Group, error) {
	name, err := normalizeName(name)
	if err != nil {
		return Group{}, err
	}

	description, err = normalizeDescription(description)
	if err != nil {
		return Group{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Group{}, fmt.Errorf("generating group id: %w", err)
	}

	row, err := s.queries.CreateGroup(ctx, store.CreateGroupParams{ID: id, Name: name, Description: description})
	if err != nil {
		return Group{}, groupWriteError(err, "inserting group")
	}

	return toGroup(row), nil
}

// UpdateGroup changes a group's name or description.
//
// It returns ErrGroupNotFound when the ID is unknown, and the same input
// errors as CreateGroup.
func (s *Service) UpdateGroup(ctx context.Context, id uuid.UUID, update GroupUpdate) (Group, error) {
	name, description, err := normalizeText(update.Name, update.Description)
	if err != nil {
		return Group{}, err
	}

	row, err := s.queries.UpdateGroup(ctx, store.UpdateGroupParams{ID: id, Name: name, Description: description})
	if err != nil {
		return Group{}, groupWriteError(err, "updating group")
	}

	return toGroup(row), nil
}

// DeleteGroup removes a group together with every grant and registry login
// made for it. It returns ErrGroupNotFound when the ID is unknown and
// ErrGroupInUse when the group still has servers, uptime checks or backup
// destinations.
func (s *Service) DeleteGroup(ctx context.Context, id uuid.UUID) error {
	deleted, err := s.queries.DeleteGroup(ctx, id)
	if store.IsForeignKeyViolation(err) {
		return ErrGroupInUse
	}

	if err != nil {
		return fmt.Errorf("deleting group: %w", err)
	}

	if deleted == 0 {
		return ErrGroupNotFound
	}

	return nil
}

// groupWriteError turns database errors about groups into the package's errors.
func groupWriteError(err error, doing string) error {
	switch {
	case store.IsNotFound(err):
		return ErrGroupNotFound
	case store.IsUniqueViolation(err):
		return ErrNameTaken
	default:
		return fmt.Errorf("%s: %w", doing, err)
	}
}

func toGroup(row store.ServerGroup) Group {
	return Group{ID: row.ID, Name: row.Name, Description: row.Description}
}
