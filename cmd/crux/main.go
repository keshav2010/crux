// Command crux is both the CLI and the daemon (see docs/CLI.md).
// The CLI is a thin client of the daemon's HTTP API and contains no business logic.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/spf13/cobra"

	"crux/internal/client"
	"crux/internal/config"
)

var version = "0.0.0-dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := newRoot().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "crux:", err)
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "crux",
		Short:         "A local-first AI engine: talk to your agents, not to conversations",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newInit(), newAsk(), newAgent(), newProviders(), newModels(), newEmbeddings(), newMemory(), newRuns(), newUI(), newDoctor(), newDebug(), newDaemon(), &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Run:   func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), version) },
	})
	return root
}

// connect loads paths and returns a client, starting the daemon on demand.
func connect(autostart bool) (*client.Client, config.Paths, error) {
	p, err := config.Load()
	if err != nil {
		return nil, p, err
	}
	c, err := client.Connect(p, autostart)
	return c, p, err
}
