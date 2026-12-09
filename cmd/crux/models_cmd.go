package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"crux/internal/client"
	"crux/internal/provider"
	"crux/internal/providers"
)

func newProviders() *cobra.Command {
	cmd := &cobra.Command{Use: "providers", Short: "Manage model providers (Ollama, ...)"}

	var name, endpoint string
	var keyStdin bool
	add := &cobra.Command{
		Use:   "add <type>",
		Short: "Register a provider (ollama or anthropic)",
		Long: `Register a provider. Providers that need an API key (anthropic) ask for it
without echoing it, or read it from stdin with --key-stdin. The key is stored in the
operating system's keychain, never in a file.`,
		Example: `  crux providers add ollama
  crux providers add anthropic
  echo $KEY | crux providers add anthropic --key-stdin`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := ""
			if providers.NeedsKey(args[0]) {
				var err error
				if key, err = readSecret(cmd, "API key for "+args[0]+": ", keyStdin); err != nil {
					return err
				}
			}
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			p, err := c.AddProvider(cmd.Context(), name, args[0], endpoint, key)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Added provider %q (%s) at %s.\n", p.Name, p.Type, p.Endpoint)
			if p.Health != "healthy" {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", p.Error)
				if p.Type == "ollama" {
					fmt.Fprintln(cmd.ErrOrStderr(), "Install and start Ollama from https://ollama.com, then run: crux providers test "+p.Name)
				}
			}
			return nil
		},
	}
	add.Flags().StringVar(&name, "name", "", "provider name (default: the type)")
	add.Flags().BoolVar(&keyStdin, "key-stdin", false, "read the API key from stdin instead of prompting")
	add.Flags().StringVar(&endpoint, "endpoint", "", "provider endpoint (default depends on the type)")

	cmd.AddCommand(add,
		&cobra.Command{
			Use: "list", Short: "List providers and their health", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				ps, err := c.Providers(cmd.Context())
				if err != nil {
					return err
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tTYPE\tENDPOINT\tHEALTH")
				for _, p := range ps {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.Name, p.Type, p.Endpoint, p.Health)
				}
				return tw.Flush()
			},
		},
		&cobra.Command{
			Use: "show <name>", Short: "Show one provider", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				p, err := c.Provider(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				w := cmd.OutOrStdout()
				fmt.Fprintf(w, "name:     %s\ntype:     %s\nendpoint: %s\nhealth:   %s\n", p.Name, p.Type, p.Endpoint, p.Health)
				if p.Error != "" {
					fmt.Fprintf(w, "error:    %s\n", p.Error)
				}
				return nil
			},
		},
		&cobra.Command{
			Use: "test <name>", Short: "Check that a provider is reachable", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				p, err := c.TestProvider(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				if p.Health != "healthy" {
					return errors.New(p.Error)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s is healthy\n", p.Name)
				return nil
			},
		},
		&cobra.Command{
			Use: "remove <name>", Short: "Remove a provider (its models must be removed first)", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				if err := c.RemoveProvider(cmd.Context(), args[0]); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Removed provider %q\n", args[0])
				return nil
			},
		},
	)
	return cmd
}

func newModels() *cobra.Command {
	cmd := &cobra.Command{Use: "models", Short: "Manage models"}

	var bind string
	add := &cobra.Command{
		Use:   "add <provider> <model>",
		Short: "Install a model through its provider and register it",
		Example: `  crux models add ollama llama3.2:3b
  crux models add ollama llama3.2:3b --bind main`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			errw := cmd.ErrOrStderr()
			last := ""
			m, err := c.AddModel(cmd.Context(), args[0], args[1], func(p provider.Progress) {
				line := p.Status
				if p.Total > 0 {
					line = fmt.Sprintf("%s %3d%%", p.Status, p.Completed*100/p.Total)
				}
				if line != last {
					fmt.Fprintf(errw, "\r\x1b[K%s", line)
					last = line
				}
			})
			fmt.Fprint(errw, "\r\x1b[K")
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Registered %s (context window %d tokens)\n", m.ID, m.ContextWindow)
			if bind != "" {
				if _, err := c.EditAgent(cmd.Context(), bind, client.AgentChanges{Model: &m.ID}); err != nil {
					return fmt.Errorf("model registered, but binding agent %q failed: %w", bind, err)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Agent %q now uses %s\n", bind, m.ID)
			}
			return nil
		},
	}
	add.Flags().StringVar(&bind, "bind", "", "also bind this agent to the model")

	var yes, purge bool
	remove := &cobra.Command{
		Use:   "remove <model>",
		Short: "Remove a model from the registry (shows which agents are affected first)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			d, err := c.Model(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if len(d.Agents) == 0 {
				fmt.Fprintln(w, "No agents use this model.")
			} else {
				fmt.Fprintln(w, "Agents bound to this model:")
				for _, a := range d.Agents {
					fmt.Fprintf(w, "  %s: %s\n", a.Name, a.Outcome)
				}
			}
			if !yes && !confirm(cmd, "Remove "+d.ID+"?") {
				return errors.New("cancelled")
			}
			if err := c.RemoveModel(cmd.Context(), args[0], purge); err != nil {
				return err
			}
			fmt.Fprintf(w, "Removed %s\n", d.ID)
			return nil
		},
	}
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	remove.Flags().BoolVar(&purge, "purge", false, "also delete the model from the provider's own storage")

	cmd.AddCommand(add, remove,
		&cobra.Command{
			Use: "list", Short: "List registered models", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				ms, err := c.Models(cmd.Context())
				if err != nil {
					return err
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "MODEL\tCONTEXT\tVISION\tTOOLS\tHEALTH")
				for _, m := range ms {
					fmt.Fprintf(tw, "%s\t%d\t%t\t%t\t%s\n", m.ID, m.ContextWindow, m.Vision, m.Tools, m.Health)
				}
				return tw.Flush()
			},
		},
		&cobra.Command{
			Use: "show <model>", Short: "Show a model and the agents bound to it", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				d, err := c.Model(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				w := cmd.OutOrStdout()
				fmt.Fprintf(w, "id:       %s\nprovider: %s\ncontext:  %d tokens\nvision:   %t\ntools:    %t\nhealth:   %s\n",
					d.ID, d.Provider, d.ContextWindow, d.Vision, d.Tools, d.Health)
				names := make([]string, 0, len(d.Agents))
				for _, a := range d.Agents {
					names = append(names, a.Name)
				}
				fmt.Fprintf(w, "agents:   %s\n", strings.Join(names, ", "))
				return nil
			},
		},
		&cobra.Command{
			Use: "test <model>", Short: "Do a small round trip to check the model answers", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				ok, detail, err := c.TestModel(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("%s did not answer: %s", args[0], detail)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s answered\n", args[0])
				return nil
			},
		},
		&cobra.Command{
			Use: "suggest", Short: "Suggest local models that fit this machine", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				s, err := c.System(cmd.Context())
				if err != nil {
					return err
				}
				w := cmd.OutOrStdout()
				if s.RAMGB > 0 {
					fmt.Fprintf(w, "Detected %.0f GB of RAM (GPUs are not detected; treat this as rough guidance).\n", s.RAMGB)
				}
				for _, m := range s.Suggestions {
					fmt.Fprintf(w, "  crux models add ollama %s   # %s\n", m.Model, m.Note)
				}
				return nil
			},
		},
	)
	return cmd
}

// confirm asks a yes/no question on stderr and reads the answer from stdin.
func confirm(cmd *cobra.Command, question string) bool {
	fmt.Fprintf(cmd.ErrOrStderr(), "%s [y/N] ", question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// readSecret reads a secret from stdin (one line) or prompts for it without echo.
func readSecret(cmd *cobra.Command, prompt string, fromStdin bool) (string, error) {
	var secret string
	if fromStdin || !term.IsTerminal(int(os.Stdin.Fd())) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("no API key on stdin")
		}
		secret = strings.TrimSpace(line)
	} else {
		fmt.Fprint(cmd.ErrOrStderr(), prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(cmd.ErrOrStderr())
		if err != nil {
			return "", err
		}
		secret = strings.TrimSpace(string(b))
	}
	if secret == "" {
		return "", errors.New("the API key is empty")
	}
	return secret, nil
}
