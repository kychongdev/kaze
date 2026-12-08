package fleet

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
)

// EnrollmentToken lets one agent join Kaze, once. Token is shown to the
// person who asked for it and is never stored; Kaze keeps only its hash.
type EnrollmentToken struct {
	Token      string
	GroupID    uuid.UUID
	ServerName string
	// ServerID is set when the token is for a server that already exists
	// and needs a new credential.
	ServerID  *uuid.UUID
	ExpiresAt time.Time
}

// TokenParams describes the server an enrollment token is for.
type TokenParams struct {
	GroupID    uuid.UUID
	ServerName string
	// IsKazeHost marks the server Kaze itself runs on.
	IsKazeHost bool
	// CreatedBy is the user who asked for the token; nil on the command line.
	CreatedBy *uuid.UUID
}

// EnrollParams is what an agent sends to join.
type EnrollParams struct {
	Token        string
	Hostname     string
	OS           string
	Arch         string
	Kernel       string
	AgentVersion string
}

// Enrollment is the outcome of an agent joining. Credential is given to the
// agent and is never stored; Kaze keeps only its hash.
type Enrollment struct {
	Server     Server
	Credential string
	// IsNew is false when an existing server got a new credential.
	IsNew bool
}

// NewEnrollmentToken creates a token that adds a server with the given name
// to a group. The token works once, for one hour.
//
// It returns ErrInvalidName for a bad name, ErrNameTaken when a server
// already has the name and ErrUnknownGroup when the group does not exist.
func (s *Service) NewEnrollmentToken(ctx context.Context, params TokenParams) (EnrollmentToken, error) {
	name, err := normalizeName(params.ServerName)
	if err != nil {
		return EnrollmentToken{}, err
	}

	// A name that is taken now would only fail later, on the server, where
	// it is much harder to see why.
	if _, err := s.queries.GetServerByName(ctx, name); err == nil {
		return EnrollmentToken{}, ErrNameTaken
	} else if !store.IsNotFound(err) {
		return EnrollmentToken{}, fmt.Errorf("checking server name: %w", err)
	}

	now := s.now()

	if err := s.queries.DeleteOldEnrollmentTokens(ctx, now.Add(-enrollmentKeep)); err != nil {
		return EnrollmentToken{}, fmt.Errorf("deleting old enrollment tokens: %w", err)
	}

	return createToken(ctx, s.queries, now, store.CreateEnrollmentTokenParams{
		GroupID:    params.GroupID,
		ServerName: name,
		IsKazeHost: params.IsKazeHost,
		CreatedBy:  params.CreatedBy,
	})
}

// RotateCredential takes away a server's agent credential at once and
// returns a token with which the server can enroll again. Until someone
// does that on the server, its agent cannot connect.
//
// It returns ErrServerNotFound when the ID is unknown.
func (s *Service) RotateCredential(ctx context.Context, serverID uuid.UUID, createdBy *uuid.UUID) (EnrollmentToken, error) {
	var token EnrollmentToken

	err := store.InTx(ctx, s.pool, func(q *store.Queries) error {
		server, err := q.GetServer(ctx, serverID)
		if err != nil {
			return serverWriteError(err, "getting server")
		}

		now := s.now()

		err = q.RevokeAgentCredential(ctx, store.RevokeAgentCredentialParams{ServerID: serverID, Now: &now})
		if err != nil {
			return fmt.Errorf("revoking agent credential: %w", err)
		}

		// Only the newest token for a server may work.
		err = q.CloseEnrollmentTokensForServer(ctx, store.CloseEnrollmentTokensForServerParams{
			ServerID: &serverID,
			Now:      &now,
		})
		if err != nil {
			return fmt.Errorf("closing older enrollment tokens: %w", err)
		}

		token, err = createToken(ctx, q, now, store.CreateEnrollmentTokenParams{
			GroupID:    server.GroupID,
			ServerName: server.Name,
			ServerID:   &serverID,
			IsKazeHost: server.IsKazeHost,
			CreatedBy:  createdBy,
		})

		return err
	})
	if err != nil {
		return EnrollmentToken{}, err
	}

	return token, nil
}

// createToken fills in the ID, the secret and the expiry of a token and
// stores it.
func createToken(
	ctx context.Context,
	q *store.Queries,
	now time.Time,
	params store.CreateEnrollmentTokenParams,
) (EnrollmentToken, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return EnrollmentToken{}, fmt.Errorf("generating enrollment token id: %w", err)
	}

	token, hash, err := secret.NewToken()
	if err != nil {
		return EnrollmentToken{}, fmt.Errorf("generating enrollment token: %w", err)
	}

	params.ID = id
	params.TokenHash = hash
	params.ExpiresAt = now.Add(enrollmentTTL)

	row, err := q.CreateEnrollmentToken(ctx, params)
	if err != nil {
		if store.IsForeignKeyViolation(err) {
			return EnrollmentToken{}, ErrUnknownGroup
		}

		return EnrollmentToken{}, fmt.Errorf("inserting enrollment token: %w", err)
	}

	return EnrollmentToken{
		Token:      token,
		GroupID:    row.GroupID,
		ServerName: row.ServerName,
		ServerID:   row.ServerID,
		ExpiresAt:  row.ExpiresAt,
	}, nil
}

// Enroll uses up an enrollment token. A token for a new server adds the
// server; a token for an existing one keeps it. Either way the server gets
// a fresh agent credential and any earlier one stops working.
//
// It returns ErrEnrollmentTokenInvalid when the token is unknown, used or
// expired, and ErrNameTaken when the server's name was taken in the
// meantime. A failed attempt does not use the token up.
func (s *Service) Enroll(ctx context.Context, params EnrollParams) (Enrollment, error) {
	var enrollment Enrollment

	err := store.InTx(ctx, s.pool, func(q *store.Queries) error {
		now := s.now()

		token, err := q.GetOpenEnrollmentTokenForUpdate(ctx, store.GetOpenEnrollmentTokenForUpdateParams{
			TokenHash: secret.HashToken(params.Token),
			Now:       now,
		})
		if store.IsNotFound(err) {
			return ErrEnrollmentTokenInvalid
		}

		if err != nil {
			return fmt.Errorf("getting enrollment token: %w", err)
		}

		err = q.MarkEnrollmentTokenUsed(ctx, store.MarkEnrollmentTokenUsedParams{ID: token.ID, Now: &now})
		if err != nil {
			return fmt.Errorf("marking enrollment token used: %w", err)
		}

		server, err := enrollServer(ctx, q, token, params)
		if err != nil {
			return err
		}

		credential, hash, err := secret.NewToken()
		if err != nil {
			return fmt.Errorf("generating agent credential: %w", err)
		}

		err = q.UpsertAgentCredential(ctx, store.UpsertAgentCredentialParams{ServerID: server.ID, TokenHash: hash})
		if err != nil {
			return fmt.Errorf("storing agent credential: %w", err)
		}

		enrollment = Enrollment{Server: toServer(server), Credential: credential, IsNew: token.ServerID == nil}

		return nil
	})
	if err != nil {
		return Enrollment{}, err
	}

	return enrollment, nil
}

// enrollServer returns the server a token is for, creating it when the
// token is for a new one.
func enrollServer(
	ctx context.Context,
	q *store.Queries,
	token store.EnrollmentToken,
	params EnrollParams,
) (store.Server, error) {
	if token.ServerID != nil {
		server, err := q.GetServer(ctx, *token.ServerID)
		if err != nil {
			return store.Server{}, serverWriteError(err, "getting server")
		}

		return server, nil
	}

	id, err := uuid.NewV7()
	if err != nil {
		return store.Server{}, fmt.Errorf("generating server id: %w", err)
	}

	server, err := q.CreateServer(ctx, store.CreateServerParams{
		ID:           id,
		GroupID:      token.GroupID,
		Name:         token.ServerName,
		Hostname:     params.Hostname,
		Os:           params.OS,
		Arch:         params.Arch,
		Kernel:       params.Kernel,
		AgentVersion: params.AgentVersion,
		IsKazeHost:   token.IsKazeHost,
	})
	if err != nil {
		return store.Server{}, serverWriteError(err, "inserting server")
	}

	return server, nil
}

// AuthenticateAgent returns the server an agent credential belongs to. It
// returns ErrAgentCredentialInvalid when the credential is unknown or was
// revoked.
func (s *Service) AuthenticateAgent(ctx context.Context, credential string) (Server, error) {
	// Credentials carry 256 bits of randomness, so looking up their hash
	// gives nothing away that could be guessed step by step.
	row, err := s.queries.GetServerByAgentCredential(ctx, secret.HashToken(credential))
	if store.IsNotFound(err) {
		return Server{}, ErrAgentCredentialInvalid
	}

	if err != nil {
		return Server{}, fmt.Errorf("getting server by agent credential: %w", err)
	}

	return toServer(row), nil
}

// RecordAgentConnected stores the version of the agent that just connected
// and marks the server as seen now.
func (s *Service) RecordAgentConnected(ctx context.Context, id uuid.UUID, agentVersion string) error {
	err := s.queries.RecordAgentConnected(ctx, store.RecordAgentConnectedParams{ID: id, AgentVersion: agentVersion})
	if err != nil {
		return fmt.Errorf("recording agent connection: %w", err)
	}

	return nil
}

// TouchServer marks a server as seen now. It is called when its agent
// disconnects, so "last seen" is the moment it went away.
func (s *Service) TouchServer(ctx context.Context, id uuid.UUID) error {
	if err := s.queries.TouchServer(ctx, id); err != nil {
		return fmt.Errorf("recording last seen: %w", err)
	}

	return nil
}
