package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/kychongdev/kaze/internal/secret"
)

func newGenkeyCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "genkey",
		Short: "Print a new random value for KAZE_SECRET_KEY",
		Long: `Print a new random value for KAZE_SECRET_KEY.

The key encrypts the TOTP secrets in the database. Keep it safe and keep it
the same: with a different key nobody can pass the TOTP step any more, and
every user needs a new setup link (kaze user reset).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			key, err := secret.NewKey()
			if err != nil {
				return fmt.Errorf("generating key: %w", err)
			}

			if _, err := fmt.Fprintln(cmd.OutOrStdout(), key); err != nil {
				return fmt.Errorf("writing output: %w", err)
			}

			return nil
		},
	}
}
