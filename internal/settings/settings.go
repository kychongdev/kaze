// Package settings keeps the settings of the whole Kaze that superadmins
// change in the dashboard.
package settings

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/store"
)

// setupScriptKey is the app_state row that holds the setup script.
const setupScriptKey = "setup_script"

// MaxSetupScript is the longest setup script Kaze keeps, in bytes.
const MaxSetupScript = 64 << 10

// Service reads and changes the settings.
type Service struct {
	queries *store.Queries
}

// New returns a Service.
func New(pool *pgxpool.Pool) *Service {
	return &Service{queries: store.New(pool)}
}

// SetupScript returns the script "Install over SSH" can run before it
// installs the agent, or "" when there is none.
func (s *Service) SetupScript(ctx context.Context) (string, error) {
	script, err := s.queries.GetAppState(ctx, setupScriptKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("reading setup script: %w", err)
	}

	return script, nil
}

// SetSetupScript replaces the setup script. An empty script removes it.
func (s *Service) SetSetupScript(ctx context.Context, script string) error {
	if script == "" {
		if err := s.queries.DeleteAppState(ctx, setupScriptKey); err != nil {
			return fmt.Errorf("removing setup script: %w", err)
		}

		return nil
	}

	if err := s.queries.SetAppState(ctx, store.SetAppStateParams{Key: setupScriptKey, Value: script}); err != nil {
		return fmt.Errorf("saving setup script: %w", err)
	}

	return nil
}
