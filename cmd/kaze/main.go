// Command kaze is the Kaze server, its admin tools and the agent that runs
// on managed servers, in one binary.
//
// Run `kaze --help` for the list of commands. Settings come from KAZE_*
// environment variables; see .env.example.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// Build details. They are filled in at build time with
// -ldflags "-X main.version=...", see the Makefile.
//
//nolint:gochecknoglobals // -ldflags -X can only set package-level string variables
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func main() {
	os.Exit(run())
}

// run is main without os.Exit, so deferred calls run before the process
// ends.
func run() int {
	// Ctrl+C and `docker stop` (SIGTERM) cancel the context. The running
	// command sees that and shuts down cleanly.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := newRootCommand(buildInfo{
		version: version,
		commit:  commit,
		date:    date,
	})

	if err := root.ExecuteContext(ctx); err != nil {
		// This is the one place a command's error is reported.
		fmt.Fprintln(os.Stderr, "kaze:", err)

		return 1
	}

	return 0
}
