// Package app is where Kaze is put together: it opens the database, builds
// each service by hand and hands them to the HTTP layer.
//
// It is the only package that knows about all the others. The commands in
// cmd/kaze call it and contain no logic of their own.
package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/config"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/identity"
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
)

// App holds the running services. Create one with New and release it with
// Close.
type App struct {
	cfg      config.Config
	logger   *slog.Logger
	pool     *pgxpool.Pool
	identity *identity.Service
	access   *access.Service
	audit    *audit.Log
	fleet    *fleet.Service
	sealer   *secret.Sealer
}

// New connects to the database and builds the services. It does not change
// the database: migrations run in Serve or through Migrate.
func New(ctx context.Context, cfg config.Config, logger *slog.Logger) (*App, error) {
	sealer, err := secret.NewSealer(cfg.SecretKey)
	if err != nil {
		return nil, fmt.Errorf("preparing secret key: %w", err)
	}

	pool, err := store.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns)
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}

	identityService, err := identity.New(pool, sealer, identity.WithSetupLinkTTL(cfg.SetupLinkTTL))
	if err != nil {
		pool.Close()

		return nil, fmt.Errorf("building identity service: %w", err)
	}

	auditLog, err := audit.New(pool, logger, audit.WithRetention(cfg.AuditRetention))
	if err != nil {
		pool.Close()

		return nil, fmt.Errorf("building audit log: %w", err)
	}

	return &App{
		cfg:      cfg,
		logger:   logger,
		pool:     pool,
		identity: identityService,
		access:   access.New(pool),
		audit:    auditLog,
		fleet:    fleet.New(pool, sealer),
		sealer:   sealer,
	}, nil
}

// Close releases the database connections. Call it once, when done.
func (a *App) Close() {
	a.pool.Close()
}

// Migrate applies the pending database migrations and reports how many ran.
// It needs only the database settings, so it works before the rest of the
// configuration exists.
func Migrate(ctx context.Context, database config.Database) (applied int, err error) {
	pool, err := store.Open(ctx, database.URL, database.MaxConns)
	if err != nil {
		return 0, fmt.Errorf("opening database: %w", err)
	}
	defer pool.Close()

	applied, err = store.Migrate(ctx, pool)
	if err != nil {
		return 0, fmt.Errorf("migrating database: %w", err)
	}

	return applied, nil
}

// NewLogger builds the process logger. Logs go to w (stderr in the
// commands), so a command's real output on stdout stays clean.
func NewLogger(w io.Writer, cfg config.Log) *slog.Logger {
	options := &slog.HandlerOptions{Level: cfg.Level}

	if cfg.Format == config.LogFormatText {
		return slog.New(slog.NewTextHandler(w, options))
	}

	return slog.New(slog.NewJSONHandler(w, options))
}
