package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/kychongdev/kaze/internal/app"
	"github.com/kychongdev/kaze/internal/config"
)

const (
	flagEmail      = "email"
	flagName       = "name"
	flagSuperadmin = "superadmin"
)

func newUserCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "user",
		Short: "Create users and reset their login from the command line",
		Args:  cobra.NoArgs,
		RunE:  showHelp,
	}

	command.AddCommand(
		newUserCreateCommand(),
		newUserResetCommand(),
	)

	return command
}

func newUserCreateCommand() *cobra.Command {
	var params app.CreateUserParams

	command := &cobra.Command{
		Use:   "create",
		Short: "Create a user and print their one-time setup link",
		Long: `Create a user and print their one-time setup link.

This is how the first superadmin is made. The user opens the link, chooses a
password and scans the TOTP code; after that they can log in. Later users
are normally created in the dashboard.`,
		Example: `  kaze user create --email admin@example.com --name "Ada Admin" --superadmin`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withApp(cmd, func(ctx context.Context, application *app.App) error {
				invite, err := application.CreateUser(ctx, params)
				if err != nil {
					return err
				}

				return printInvite(cmd.OutOrStdout(), "Created", invite)
			})
		},
	}

	flags := command.Flags()
	flags.StringVar(&params.Email, flagEmail, "", "email address the user logs in with (required)")
	flags.StringVar(&params.Name, flagName, "", "name shown in the dashboard (required)")
	flags.BoolVar(&params.IsSuperadmin, flagSuperadmin, false, "give the user full access, including managing users")

	requireFlags(command, flagEmail, flagName)

	return command
}

func newUserResetCommand() *cobra.Command {
	var email string

	command := &cobra.Command{
		Use:   "reset",
		Short: "Print a new setup link for an existing user",
		Long: `Print a new one-time setup link for an existing user.

Opening the link lets the user choose a new password and enrol TOTP again.
Use it when someone, such as the only superadmin, lost their phone or
password. Nothing changes for the user until they finish the link.`,
		Example: `  kaze user reset --email admin@example.com`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withApp(cmd, func(ctx context.Context, application *app.App) error {
				invite, err := application.ResetUser(ctx, email)
				if err != nil {
					return err
				}

				return printInvite(cmd.OutOrStdout(), "New setup link for", invite)
			})
		},
	}

	command.Flags().StringVar(&email, flagEmail, "", "email address of the user (required)")

	requireFlags(command, flagEmail)

	return command
}

// withApp loads the settings, builds the app, runs fn and cleans up.
func withApp(cmd *cobra.Command, fn func(ctx context.Context, application *app.App) error) error {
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

	return fn(cmd.Context(), application)
}

// requireFlags marks flags as required. A failure means the flag name is
// wrong in this file, which is a bug, so it panics instead of returning.
func requireFlags(command *cobra.Command, names ...string) {
	for _, name := range names {
		if err := command.MarkFlagRequired(name); err != nil {
			panic(err)
		}
	}
}

// printInvite writes the setup link. The link is the result of the command,
// so it goes to stdout; whoever holds it can take over the account until it
// is used or expires.
func printInvite(w io.Writer, verb string, invite app.SetupInvite) error {
	_, err := fmt.Fprintf(
		w,
		"%s %s\n\nSetup link (works once, until %s):\n%s\n",
		verb,
		invite.Email,
		invite.ExpiresAt.Local().Format(time.RFC1123),
		invite.URL,
	)
	if err != nil {
		return fmt.Errorf("writing output: %w", err)
	}

	return nil
}
