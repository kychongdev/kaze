package fleet

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/store"
)

// Server is one machine Kaze manages.
type Server struct {
	ID      uuid.UUID
	GroupID uuid.UUID
	Name    string
	// The facts below are reported by the server itself and are empty until
	// it has been reached once.
	Hostname      string
	OS            string
	Arch          string
	Kernel        string
	AgentVersion  string
	DockerVersion string
	// IsKazeHost marks the server Kaze itself runs on.
	IsKazeHost bool
	// LastSeenAt is when the server last answered; nil if it never did.
	LastSeenAt *time.Time
	CreatedAt  time.Time
}

// RegisterParams describes a server to add.
type RegisterParams struct {
	GroupID    uuid.UUID
	Name       string
	IsKazeHost bool
}

// Facts is what a server reports about itself.
type Facts struct {
	Hostname      string
	OS            string
	Arch          string
	Kernel        string
	DockerVersion string
}

// RegisterServer adds a server to a group.
//
// It returns ErrInvalidName for a bad name, ErrNameTaken when another server
// has the name and ErrUnknownGroup when the group does not exist.
func (s *Service) RegisterServer(ctx context.Context, params RegisterParams) (Server, error) {
	name, err := normalizeName(params.Name)
	if err != nil {
		return Server{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Server{}, fmt.Errorf("generating server id: %w", err)
	}

	row, err := s.queries.CreateServer(ctx, store.CreateServerParams{
		ID:         id,
		GroupID:    params.GroupID,
		Name:       name,
		IsKazeHost: params.IsKazeHost,
	})
	if err != nil {
		return Server{}, serverWriteError(err, "inserting server")
	}

	return toServer(row), nil
}

// ListServers returns the servers whose group is inside scope, ordered by
// name.
func (s *Service) ListServers(ctx context.Context, scope access.Scope) ([]Server, error) {
	rows, err := s.queries.ListServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing servers: %w", err)
	}

	servers := make([]Server, 0, len(rows))

	for _, row := range rows {
		if scope.Contains(row.GroupID) {
			servers = append(servers, toServer(row))
		}
	}

	return servers, nil
}

// GetServer returns one server. It returns ErrServerNotFound when the ID is
// unknown.
func (s *Service) GetServer(ctx context.Context, id uuid.UUID) (Server, error) {
	row, err := s.queries.GetServer(ctx, id)
	if err != nil {
		return Server{}, serverWriteError(err, "getting server")
	}

	return toServer(row), nil
}

// ServerByName returns the server with the given name. It returns
// ErrServerNotFound when there is none.
func (s *Service) ServerByName(ctx context.Context, name string) (Server, error) {
	row, err := s.queries.GetServerByName(ctx, name)
	if err != nil {
		return Server{}, serverWriteError(err, "getting server by name")
	}

	return toServer(row), nil
}

// RenameServer changes a server's name.
//
// It returns ErrServerNotFound when the ID is unknown, ErrInvalidName for a
// bad name and ErrNameTaken when another server has it.
func (s *Service) RenameServer(ctx context.Context, id uuid.UUID, name string) (Server, error) {
	name, err := normalizeName(name)
	if err != nil {
		return Server{}, err
	}

	row, err := s.queries.UpdateServer(ctx, store.UpdateServerParams{ID: id, Name: &name})
	if err != nil {
		return Server{}, serverWriteError(err, "renaming server")
	}

	return toServer(row), nil
}

// RecordFacts stores what a server reported about itself and marks it as
// seen now.
func (s *Service) RecordFacts(ctx context.Context, id uuid.UUID, facts Facts) error {
	err := s.queries.UpdateServerFacts(ctx, store.UpdateServerFactsParams{
		ID:            id,
		Hostname:      facts.Hostname,
		Os:            facts.OS,
		Arch:          facts.Arch,
		Kernel:        facts.Kernel,
		DockerVersion: facts.DockerVersion,
	})
	if err != nil {
		return fmt.Errorf("recording server facts: %w", err)
	}

	return nil
}

// DeleteServer removes a server from Kaze, together with its agent
// credential. Nothing on the server itself is touched. It returns
// ErrServerNotFound when the ID is unknown.
func (s *Service) DeleteServer(ctx context.Context, id uuid.UUID) error {
	deleted, err := s.queries.DeleteServer(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting server: %w", err)
	}

	if deleted == 0 {
		return ErrServerNotFound
	}

	return nil
}

// serverWriteError turns database errors about servers into the package's
// errors.
func serverWriteError(err error, doing string) error {
	switch {
	case store.IsNotFound(err):
		return ErrServerNotFound
	case store.IsUniqueViolation(err):
		return ErrNameTaken
	case store.IsForeignKeyViolation(err):
		return ErrUnknownGroup
	default:
		return fmt.Errorf("%s: %w", doing, err)
	}
}

func toServer(row store.Server) Server {
	return Server{
		ID:            row.ID,
		GroupID:       row.GroupID,
		Name:          row.Name,
		Hostname:      row.Hostname,
		OS:            row.Os,
		Arch:          row.Arch,
		Kernel:        row.Kernel,
		AgentVersion:  row.AgentVersion,
		DockerVersion: row.DockerVersion,
		IsKazeHost:    row.IsKazeHost,
		LastSeenAt:    row.LastSeenAt,
		CreatedAt:     row.CreatedAt,
	}
}
