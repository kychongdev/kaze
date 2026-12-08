// Package store is the database layer: the connection pool, the migrations
// and the queries sqlc generates from internal/store/queries.
//
// Files ending in .sql.go, db.go and models.go are generated. Run `make
// generate` after changing a query or a migration; do not edit them by hand.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool limits. Kaze is one process talking to one database, so the pool stays
// small; MaxConns is the only value worth tuning and comes from the config.
const (
	poolMinConns          = 2
	poolMaxConnLifetime   = 30 * time.Minute
	poolMaxConnIdleTime   = 5 * time.Minute
	poolHealthCheckPeriod = time.Minute
	connectTimeout        = 10 * time.Second
)

// PostgreSQL error codes for failed constraints.
const (
	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
	// restrictViolation is what a foreign key declared ON DELETE RESTRICT
	// reports, instead of foreignKeyViolation.
	restrictViolation = "23001"
)

// Open connects to the database and checks that it answers. maxConns caps the
// number of connections the process may hold.
func Open(ctx context.Context, databaseURL string, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// The parse error can repeat the connection string, which holds the
		// password, so it is not wrapped.
		return nil, errors.New("store: database url is not valid")
	}

	cfg.MaxConns = maxConns
	cfg.MinConns = min(poolMinConns, maxConns)
	cfg.MaxConnLifetime = poolMaxConnLifetime
	cfg.MaxConnIdleTime = poolMaxConnIdleTime
	cfg.HealthCheckPeriod = poolHealthCheckPeriod
	cfg.ConnConfig.ConnectTimeout = connectTimeout

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("creating connection pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()

		return nil, fmt.Errorf("connecting to database: %w", err)
	}

	return pool, nil
}

// InTx runs fn inside a transaction. The transaction commits when fn returns
// nil and rolls back otherwise.
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(q *Queries) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}

	if err := fn(New(tx)); err != nil {
		// The rollback must run even when the request was cancelled.
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectTimeout)
		defer cancel()

		if rbErr := tx.Rollback(rollbackCtx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			return errors.Join(err, fmt.Errorf("rolling back transaction: %w", rbErr))
		}

		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing transaction: %w", err)
	}

	return nil
}

// IsNotFound reports whether err means a query matched no row.
func IsNotFound(err error) bool {
	return errors.Is(err, pgx.ErrNoRows)
}

// IsUniqueViolation reports whether err is a failed unique constraint.
func IsUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)

	return ok && pgErr.Code == uniqueViolation
}

// IsForeignKeyViolation reports whether err is a failed foreign key: a row
// that is still referenced was deleted, or a row points at one that is gone.
func IsForeignKeyViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)

	return ok && (pgErr.Code == foreignKeyViolation || pgErr.Code == restrictViolation)
}
