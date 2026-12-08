package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/kychongdev/kaze/internal/agent"
	"github.com/kychongdev/kaze/internal/app"
	"github.com/kychongdev/kaze/internal/config"
)

const (
	flagServer     = "server"
	flagToken      = "token"
	flagConfig     = "config"
	flagCAFile     = "ca-file"
	flagDockerHost = "docker-host"
	flagShellUser  = "shell-user"
	flagNoTerminal = "no-terminal"
	flagForce      = "force"
	flagUnit       = "unit"
	flagNoStart    = "no-start"
	flagDebug      = "debug"

	// envEnrollToken can carry the enrollment token instead of --token, so
	// that it does not show up in the process list or the shell history.
	envEnrollToken = "KAZE_ENROLL_TOKEN" // #nosec G101 -- the name of a variable, not a secret
)

func newAgentCommand(info buildInfo) *cobra.Command {
	command := &cobra.Command{
		Use:   "agent",
		Short: "Connect this server to Kaze",
		Long: `Connect this server to Kaze. These commands run on the server that is to be
managed, as root, not on the machine Kaze itself runs on.

  kaze agent enroll ...       join Kaze with a one-time token
  kaze agent install          run the agent as a systemd service

The agent dials out to Kaze and keeps that one connection open. The server
needs no open port.`,
		Args: cobra.NoArgs,
		RunE: showHelp,
	}

	command.AddCommand(
		newAgentEnrollCommand(info),
		newAgentInstallCommand(),
		newAgentRunCommand(info),
	)

	return command
}

func newAgentEnrollCommand(info buildInfo) *cobra.Command {
	params := agent.EnrollParams{Version: info.version}

	command := &cobra.Command{
		Use:   "enroll",
		Short: "Join Kaze with a one-time enrollment token",
		Long: `Join Kaze with a one-time enrollment token and write the agent's config file.

Get the token from Kaze: it names the server and its group, works once and
for one hour. The token can also be given in the KAZE_ENROLL_TOKEN
environment variable instead of --token.

After this, run "kaze agent install" to start the agent.`,
		Example: `  kaze agent enroll --server https://kaze.example.com --token <token>`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if params.Token == "" {
				params.Token = os.Getenv(envEnrollToken)
			}

			enrolled, err := agent.Enroll(cmd.Context(), params)
			if err != nil {
				return err
			}

			_, err = fmt.Fprintf(
				cmd.OutOrStdout(),
				"Enrolled as server %q (%s).\nConfig written to %s\n\nNext: kaze agent install\n",
				enrolled.ServerName,
				enrolled.ServerID,
				enrolled.ConfigPath,
			)
			if err != nil {
				return fmt.Errorf("writing output: %w", err)
			}

			return nil
		},
	}

	flags := command.Flags()
	flags.StringVar(&params.ServerURL, flagServer, "", "address of Kaze, such as https://kaze.example.com (required)")
	flags.StringVar(&params.Token, flagToken, "", "the enrollment token (or set "+envEnrollToken+")")
	flags.StringVar(&params.ConfigPath, flagConfig, agent.DefaultConfigPath, "where to write the agent's config file")
	flags.StringVar(&params.CAFile, flagCAFile, "", "certificate file to verify Kaze with, for a private certificate authority")
	flags.StringVar(&params.DockerHost, flagDockerHost, "", "where Docker listens (default "+agent.DefaultDockerHost+")")
	flags.StringVar(&params.ShellUser, flagShellUser, "", "account the host terminal runs as (default "+agent.DefaultShellUser+")")
	flags.BoolVar(&params.NoTerminal, flagNoTerminal, false, "turn the host terminal off on this server")
	flags.BoolVar(&params.Force, flagForce, false, "replace an existing config file, to enroll a server again")

	requireFlags(command, flagServer)

	return command
}

func newAgentInstallCommand() *cobra.Command {
	var (
		params  agent.InstallParams
		noStart bool
	)

	command := &cobra.Command{
		Use:   "install",
		Short: "Run the agent as a systemd service",
		Long: `Write a systemd unit for the agent, enable it and start it.

The server must be enrolled first. The service runs this very binary, so put
it where it should stay (such as /usr/local/bin/kaze) before installing.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			binaryPath, err := agent.ExecutablePath()
			if err != nil {
				return err
			}

			params.BinaryPath = binaryPath
			params.ShouldStart = !noStart

			if err := agent.Install(cmd.Context(), params); err != nil {
				return err
			}

			state := "enabled and started"
			if noStart {
				state = "written, not started"
			}

			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Service %s: %s\n", params.UnitPath, state); err != nil {
				return fmt.Errorf("writing output: %w", err)
			}

			return nil
		},
	}

	flags := command.Flags()
	flags.StringVar(&params.ConfigPath, flagConfig, agent.DefaultConfigPath, "the agent's config file")
	flags.StringVar(&params.UnitPath, flagUnit, agent.DefaultUnitPath, "where to write the systemd unit")
	flags.BoolVar(&noStart, flagNoStart, false, "only write the unit; do not enable or start the service")

	return command
}

func newAgentRunCommand(info buildInfo) *cobra.Command {
	var (
		configPath string
		isDebug    bool
	)

	command := &cobra.Command{
		Use:   "run",
		Short: "Run the agent in the foreground",
		Long: `Run the agent until the process is told to stop. This is what the systemd
service runs; use it by hand to see why an agent does not connect.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := agent.LoadConfig(configPath)
			if err != nil {
				return err
			}

			level := slog.LevelInfo
			if isDebug {
				level = slog.LevelDebug
			}

			logger := app.NewLogger(cmd.ErrOrStderr(), config.Log{Format: config.LogFormatJSON, Level: level})

			runner, err := agent.New(cfg, info.version, logger)
			if err != nil {
				return err
			}

			err = runner.Run(cmd.Context())
			if errors.Is(err, agent.ErrRestart) {
				return runner.Restart()
			}

			return err
		},
	}

	flags := command.Flags()
	flags.StringVar(&configPath, flagConfig, agent.DefaultConfigPath, "the agent's config file")
	flags.BoolVar(&isDebug, flagDebug, false, "log more, including the tunnel's own messages")

	return command
}
