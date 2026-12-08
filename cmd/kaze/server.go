package main

import (
	"github.com/spf13/cobra"

	"github.com/kychongdev/kaze/internal/app"
	"github.com/kychongdev/kaze/internal/config"
)

func newServerCommand(info buildInfo) *cobra.Command {
	return &cobra.Command{
		Use:   "server",
		Short: "Run the dashboard and API",
		Long: `Run the dashboard and API until the process is told to stop.

On start it applies pending database migrations (unless
KAZE_AUTO_MIGRATE=false). On Ctrl+C or SIGTERM it stops taking new requests
and lets running ones finish.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}

			logger := app.NewLogger(cmd.ErrOrStderr(), cfg.Log)

			application, err := app.New(cmd.Context(), cfg, logger)
			if err != nil {
				return err
			}
			defer application.Close()

			return application.Serve(cmd.Context(), info.version)
		},
	}
}
