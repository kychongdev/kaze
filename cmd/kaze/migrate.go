package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/kychongdev/kaze/internal/app"
	"github.com/kychongdev/kaze/internal/config"
)

func newMigrateCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "migrate",
		Short: "Apply pending database migrations",
		Long: `Apply pending database migrations and exit.

It needs only KAZE_DATABASE_URL. Running it twice is safe: the second run
finds nothing to do.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			database, err := config.LoadDatabase()
			if err != nil {
				return err
			}

			applied, err := app.Migrate(cmd.Context(), database)
			if err != nil {
				return err
			}

			message := "database is up to date"
			if applied > 0 {
				message = fmt.Sprintf("applied %d migration(s)", applied)
			}

			if _, err := fmt.Fprintln(cmd.OutOrStdout(), message); err != nil {
				return fmt.Errorf("writing output: %w", err)
			}

			return nil
		},
	}
}
