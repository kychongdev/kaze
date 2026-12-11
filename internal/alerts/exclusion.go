package alerts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/kychongdev/kaze/internal/containerwatch"
	"github.com/kychongdev/kaze/internal/store"
)

// Exclusion is a container, or the containers of a Compose project, that
// container rules leave alone. Every container is watched unless one of
// these names it.
type Exclusion struct {
	ServerID uuid.UUID
	// Exactly one of ContainerName and Project is set.
	ContainerName *string
	Project       *string
	CreatedAt     time.Time
}

// ExclusionTarget names what to switch: one container, or one project, on
// a server.
type ExclusionTarget struct {
	ServerID      uuid.UUID
	ContainerName *string
	Project       *string
}

func (t ExclusionTarget) check() (ExclusionTarget, error) {
	t.ContainerName = trimmedOrNil(t.ContainerName)
	t.Project = trimmedOrNil(t.Project)

	if (t.ContainerName == nil) == (t.Project == nil) {
		return t, invalid("Name one container or one project.")
	}

	for _, name := range []*string{t.ContainerName, t.Project} {
		if name != nil && (len(*name) > maxContainerName || strings.ContainsAny(*name, "/\x00")) {
			return t, invalid(fmt.Sprintf("A container or project name has 1 to %d characters and no slash.", maxContainerName))
		}
	}

	return t, nil
}

// ListExclusions returns what container rules leave alone on a server.
func (s *Service) ListExclusions(ctx context.Context, serverID uuid.UUID) ([]Exclusion, error) {
	rows, err := s.queries.ListAlertExclusionsOfServer(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("listing alert exclusions: %w", err)
	}

	exclusions := make([]Exclusion, 0, len(rows))
	for _, row := range rows {
		exclusions = append(exclusions, toExclusion(row))
	}

	return exclusions, nil
}

// SetWatched switches a container, or a project, on or off for container
// rules. Switching off ends the alerts open about it without a
// notification, at the next check. It reports whether anything changed.
func (s *Service) SetWatched(ctx context.Context, target ExclusionTarget, isWatched bool, userID *uuid.UUID) (bool, error) {
	target, err := target.check()
	if err != nil {
		return false, err
	}

	if isWatched {
		_, err := s.queries.DeleteAlertExclusion(ctx, store.DeleteAlertExclusionParams{
			ServerID:      target.ServerID,
			ContainerName: target.ContainerName,
			Project:       target.Project,
		})

		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("deleting alert exclusion: %w", err)
		}

		return true, nil
	}

	_, err = s.queries.CreateAlertExclusion(ctx, store.CreateAlertExclusionParams{
		ID:            uuid.Must(uuid.NewV7()),
		ServerID:      target.ServerID,
		ContainerName: target.ContainerName,
		Project:       target.Project,
		CreatedBy:     userID,
	})

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// It was switched off already.
		return false, nil
	case err != nil:
		return false, scopeErrorOr(err, "creating alert exclusion")
	}

	return true, nil
}

// excluded is one row of what container rules leave alone.
type excluded struct {
	serverID uuid.UUID
	name     string
	project  string
}

// offSet is everything container rules leave alone.
type offSet map[excluded]bool

// covers reports whether container rules leave a container alone.
func (o offSet) covers(serverID uuid.UUID, item containerwatch.Container) bool {
	return o[excluded{serverID: serverID, name: item.Name}] ||
		(item.Project != "" && o[excluded{serverID: serverID, project: item.Project}])
}

func (s *Service) switchedOff(ctx context.Context) (offSet, error) {
	rows, err := s.queries.ListAlertExclusions(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing alert exclusions: %w", err)
	}

	off := offSet{}
	for _, row := range rows {
		off[excluded{serverID: row.ServerID, name: valueOf(row.ContainerName), project: valueOf(row.Project)}] = true
	}

	return off, nil
}

// ContainerCount is how many containers a container rule covers now.
type ContainerCount struct {
	// Containers are the running containers it covers, leaving out those
	// switched off.
	Containers int
	// ServersUnknown are the servers whose containers Kaze has not listed
	// yet. Their containers are not counted.
	ServersUnknown int
}

// CountContainers counts the running containers of these servers that a
// container rule naming this container or project, or neither, covers.
func (s *Service) CountContainers(ctx context.Context, serverIDs []uuid.UUID, containerName, project *string) (ContainerCount, error) {
	var count ContainerCount

	if s.containers == nil {
		count.ServersUnknown = len(serverIDs)

		return count, nil
	}

	off, err := s.switchedOff(ctx)
	if err != nil {
		return count, err
	}

	for _, serverID := range serverIDs {
		items, _, isKnown := s.containers.Containers(serverID)
		if !isKnown {
			count.ServersUnknown++

			continue
		}

		for _, item := range items {
			switch {
			case !item.IsRunning || item.IsRemoved || off.covers(serverID, item):
			case containerName != nil && *containerName != item.Name:
			case project != nil && *project != item.Project:
			default:
				count.Containers++
			}
		}
	}

	return count, nil
}

func toExclusion(row store.AlertExclusion) Exclusion {
	return Exclusion{
		ServerID:      row.ServerID,
		ContainerName: row.ContainerName,
		Project:       row.Project,
		CreatedAt:     row.CreatedAt,
	}
}
