package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/kychongdev/kaze/internal/app"
)

const (
	flagGroup       = "group"
	flagServerName  = "server-name"
	flagKazeHost    = "kaze-host"
	flagCreateGroup = "create-group"
)

func newTokenCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "token",
		Short: "Create enrollment tokens for new servers from the command line",
		Args:  cobra.NoArgs,
		RunE:  showHelp,
	}

	command.AddCommand(newTokenCreateCommand())

	return command
}

func newTokenCreateCommand() *cobra.Command {
	var params app.EnrollmentParams

	command := &cobra.Command{
		Use:   "create",
		Short: "Create a one-time token that adds a server to a group",
		Long: `Create a one-time token that adds a server to a group, and print the
commands to run on that server.

Run this on the machine Kaze runs on. It is how the first server is added,
such as Kaze's own host. Later tokens are normally made in the dashboard.`,
		Example: `  kaze token create --group production --server-name web-1
  kaze token create --group kaze --create-group --server-name kaze-host --kaze-host`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withApp(cmd, func(ctx context.Context, application *app.App) error {
				invite, err := application.CreateEnrollmentToken(ctx, params)
				if err != nil {
					return err
				}

				return printEnrollment(cmd.OutOrStdout(), invite)
			})
		},
	}

	flags := command.Flags()
	flags.StringVar(&params.Group, flagGroup, "", "name of the server group the server joins (required)")
	flags.StringVar(&params.ServerName, flagServerName, "", "name the server gets in Kaze (required)")
	flags.BoolVar(&params.IsKazeHost, flagKazeHost, false, "this is the server Kaze itself runs on")
	flags.BoolVar(&params.ShouldCreateGroup, flagCreateGroup, false, "create the group when it does not exist")

	requireFlags(command, flagGroup, flagServerName)

	return command
}

// printEnrollment writes the token and what to do with it. The token is the
// result of the command, so it goes to stdout; whoever holds it can add a
// server to the group until it is used or expires.
func printEnrollment(w io.Writer, invite app.EnrollmentInvite) error {
	_, err := fmt.Fprintf(
		w,
		"Enrollment token for server %q in group %q (works once, until %s):\n%s\n\n"+
			"On the server, as root:\n"+
			"  kaze agent enroll --server %s --token %s\n"+
			"  kaze agent install\n",
		invite.ServerName,
		invite.Group,
		invite.ExpiresAt.Local().Format(time.RFC1123),
		invite.Token,
		invite.ServerURL,
		invite.Token,
	)
	if err != nil {
		return fmt.Errorf("writing output: %w", err)
	}

	return nil
}
