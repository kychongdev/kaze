//go:build integration

// Package testdb gives integration tests a real PostgreSQL to run against.
//
// One container is started per test binary. Each test then gets its own
// database, copied from a template that already has the schema, so tests
// can run in parallel and never see each other's rows.
package testdb

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
)

const (
	// image is the PostgreSQL version Kaze targets.
	image        = "postgres:19"
	templateName = "kaze_template"
	adminName    = "postgres"
	username     = "kaze"
	poolSize     = 4
)

// Server is a running PostgreSQL container.
type Server struct {
	container *postgres.PostgresContainer
	base      *url.URL
	// create serialises CREATE DATABASE: two copies of the same template
	// at the same moment can fail.
	create sync.Mutex
	next   atomic.Int64
}

// Start runs a PostgreSQL container and prepares the template database.
// Call it from TestMain and Stop it when the tests are done.
func Start(ctx context.Context) (*Server, error) {
	// A new random password for every run: nothing to leak, nothing to reuse.
	password, _, err := secret.NewToken()
	if err != nil {
		return nil, fmt.Errorf("generating database password: %w", err)
	}

	container, err := postgres.Run(
		ctx,
		image,
		postgres.WithDatabase(templateName),
		postgres.WithUsername(username),
		postgres.WithPassword(password),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("starting postgres container: %w", err),
			testcontainers.TerminateContainer(container),
		)
	}

	server := &Server{container: container}

	if err := server.prepare(ctx); err != nil {
		return nil, errors.Join(err, server.Stop())
	}

	return server, nil
}

// Stop removes the container and everything in it.
func (s *Server) Stop() error {
	if err := testcontainers.TerminateContainer(s.container); err != nil {
		return fmt.Errorf("stopping postgres container: %w", err)
	}

	return nil
}

// prepare applies the migrations to the template database.
func (s *Server) prepare(ctx context.Context) error {
	raw, err := s.container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return fmt.Errorf("reading connection string: %w", err)
	}

	if s.base, err = url.Parse(raw); err != nil {
		return fmt.Errorf("parsing connection string: %w", err)
	}

	pool, err := store.Open(ctx, s.urlFor(templateName), poolSize)
	if err != nil {
		return fmt.Errorf("opening template database: %w", err)
	}
	// The pool must be closed before the template is copied: PostgreSQL
	// refuses to copy a database that has connections.
	defer pool.Close()

	if _, err := store.Migrate(ctx, pool); err != nil {
		return fmt.Errorf("migrating template database: %w", err)
	}

	return nil
}

func (s *Server) urlFor(database string) string {
	target := *s.base
	target.Path = "/" + database

	return target.String()
}

// NewDatabase creates a migrated database for one test and returns its
// connection string.
func (s *Server) NewDatabase(t *testing.T) string {
	t.Helper()

	return s.createDatabase(t, " TEMPLATE "+pgx.Identifier{templateName}.Sanitize())
}

// NewEmptyDatabase creates a database with no tables, for tests of the
// migrations themselves.
func (s *Server) NewEmptyDatabase(t *testing.T) string {
	t.Helper()

	return s.createDatabase(t, "")
}

// NewPool creates a migrated database for one test and returns a pool
// connected to it. The pool is closed when the test ends.
func (s *Server) NewPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	pool, err := store.Open(t.Context(), s.NewDatabase(t), poolSize)
	if err != nil {
		t.Fatalf("opening test database: %v", err)
	}

	t.Cleanup(pool.Close)

	return pool
}

func (s *Server) createDatabase(t *testing.T, options string) string {
	t.Helper()

	name := fmt.Sprintf("kaze_test_%d", s.next.Add(1))

	s.create.Lock()
	defer s.create.Unlock()

	conn, err := pgx.Connect(t.Context(), s.urlFor(adminName))
	if err != nil {
		t.Fatalf("connecting to postgres: %v", err)
	}

	defer func() {
		if err := conn.Close(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("closing admin connection: %v", err)
		}
	}()

	// The name is built from a counter, never from input.
	statement := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize() + options
	if _, err := conn.Exec(t.Context(), statement); err != nil {
		t.Fatalf("creating test database: %v", err)
	}

	return s.urlFor(name)
}
