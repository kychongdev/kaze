package main

import (
	"github.com/spf13/cobra"
)

// buildInfo says which build this binary is.
type buildInfo struct {
	version string
	commit  string
	date    string
}

// newRootCommand builds the whole command tree. It is a function, not a
// package variable, so every test gets a fresh tree with no leftover flag
// values.
func newRootCommand(info buildInfo) *cobra.Command {
	root := &cobra.Command{
		Use:   "kaze",
		Short: "Manage servers and their Docker from one dashboard",
		Long: `Kaze manages servers and their Docker from one dashboard.

Settings come from KAZE_* environment variables. To start from nothing:

  kaze genkey                 make a value for KAZE_SECRET_KEY
  kaze migrate                create the database tables
  kaze user create ...        make the first superadmin
  kaze server                 run the dashboard and API

To add a server:

  kaze token create ...       on the Kaze machine: make an enrollment token
  kaze agent enroll ...       on the new server: join with that token
  kaze agent install          on the new server: run the agent as a service`,
		Version: info.version,
		// A command that only groups others must still be runnable, or
		// cobra skips the argument check and `kaze typo` prints help and
		// exits 0 as if nothing was wrong.
		Args: cobra.NoArgs,
		RunE: showHelp,
		// Errors are printed once, by main. Usage is not printed on every
		// failure: most failures are not a mistyped command.
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.AddCommand(
		newServerCommand(info),
		newMigrateCommand(),
		newUserCommand(),
		newTokenCommand(),
		newAgentCommand(info),
		newGenkeyCommand(),
		newVersionCommand(info),
	)

	return root
}

// showHelp is the action of commands that only group other commands.
func showHelp(cmd *cobra.Command, _ []string) error {
	return cmd.Help()
}
