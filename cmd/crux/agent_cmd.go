package main

import (
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"crux/internal/agent"
	"crux/internal/api"
	"crux/internal/client"
)

func newInit() *cobra.Command {
	var name, persona string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create the default agent (first-time setup)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, p, err := connect(true)
			if err != nil {
				return err
			}
			a, err := c.Init(cmd.Context(), name, persona)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Created default agent %q bound to %s.\n", a.Name, a.Model)
			fmt.Fprintf(w, "Data is in %s.\n", p.Home)
			fmt.Fprintln(w, "It uses a built-in stub model for now. For a real model:")
			fmt.Fprintln(w, "  crux providers add ollama && crux models add ollama llama3.2:3b --bind "+a.Name)
			fmt.Fprintln(w, "  crux providers add anthropic && crux models add anthropic <model> --bind "+a.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "main", "name of the default agent")
	cmd.Flags().StringVar(&persona, "persona", "", "persona (system prompt) of the default agent")
	return cmd
}

// bindingFlags are shared by `agent create` and `agent edit`.
type bindingFlags struct {
	model, persona, onOutage, onRemoval string
	fallbacks, allowRemote              []string
	clearFallbacks                      bool
	delegate                            bool
	canAsk                              []string
}

func (f *bindingFlags) register(cmd *cobra.Command, forEdit bool) {
	fl := cmd.Flags()
	fl.StringVar(&f.model, "model", "", "model ID to bind, e.g. ollama/llama3.2:3b")
	fl.StringVar(&f.persona, "persona", "", "persona (system prompt)")
	fl.StringArrayVar(&f.fallbacks, "fallback", nil, "fallback model, in order of preference (repeatable)")
	fl.StringArrayVar(&f.allowRemote, "allow-remote", nil, "allow this remote fallback model to receive your messages (repeatable)")
	fl.StringVar(&f.onOutage, "on-outage", "", "retry | retry_then_alternative | failover_until_recovered")
	fl.StringVar(&f.onRemoval, "on-removal", "", "fail | promote_fallback")
	fl.BoolVar(&f.delegate, "delegate", false, "let this agent hand tasks to other agents (--delegate=false turns it off)")
	fl.StringArrayVar(&f.canAsk, "can-ask", nil, "an agent it may ask without your approval (repeatable; others need approval first)")
	if forEdit {
		fl.BoolVar(&f.clearFallbacks, "clear-fallbacks", false, "remove all fallbacks")
	}
}

// fallbackList builds the fallback list from the flags, marking the allowed remote ones.
func (f *bindingFlags) fallbackList() ([]agent.Fallback, error) {
	allowed := map[string]bool{}
	for _, m := range f.allowRemote {
		allowed[m] = true
	}
	var out []agent.Fallback
	for _, m := range f.fallbacks {
		out = append(out, agent.Fallback{Model: m, AllowRemote: allowed[m]})
		delete(allowed, m)
	}
	for m := range allowed {
		return nil, fmt.Errorf("--allow-remote %s: that model is not listed with --fallback", m)
	}
	return out, nil
}

func newAgent() *cobra.Command {
	cmd := &cobra.Command{Use: "agent", Short: "Create, inspect and edit agents"}

	var cf bindingFlags
	create := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an agent bound to a model",
		Example: `  crux agent create coder --model ollama/llama3.2:3b --persona "You write Go."
  crux agent create coder --model ollama/llama3.2:3b --fallback anthropic/claude-sonnet-4-5 --allow-remote anthropic/claude-sonnet-4-5 --on-outage retry_then_alternative`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fb, err := cf.fallbackList()
			if err != nil {
				return err
			}
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			na := client.NewAgent{
				Name: args[0], Persona: cf.persona, Model: cf.model, Fallbacks: fb, OnOutage: cf.onOutage, OnRemoval: cf.onRemoval,
			}
			if cmd.Flags().Changed("delegate") || len(cf.canAsk) > 0 {
				if len(cf.canAsk) > 0 && !cf.delegate {
					return errors.New("--can-ask needs --delegate")
				}
				na.Delegation = &agent.Delegation{Enabled: cf.delegate, Allow: cf.canAsk}
			}
			a, err := c.CreateAgent(cmd.Context(), na)
			if err != nil {
				return err
			}
			printAgent(cmd, c, a)
			return nil
		},
	}
	cf.register(create, false)

	var ef bindingFlags
	edit := &cobra.Command{
		Use:     "edit <name>",
		Short:   "Change an agent's model, persona, fallbacks or policies",
		Example: "  crux agent edit main --model ollama/llama3.2:3b",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fl := cmd.Flags()
			var ch client.AgentChanges
			changed := false
			if fl.Changed("model") {
				ch.Model, changed = &ef.model, true
			}
			if fl.Changed("persona") {
				ch.Persona, changed = &ef.persona, true
			}
			if fl.Changed("on-outage") {
				ch.OnOutage, changed = &ef.onOutage, true
			}
			if fl.Changed("on-removal") {
				ch.OnRemoval, changed = &ef.onRemoval, true
			}
			if fl.Changed("fallback") || fl.Changed("allow-remote") || ef.clearFallbacks {
				fb, err := ef.fallbackList()
				if err != nil {
					return err
				}
				if fb == nil {
					fb = []agent.Fallback{}
				}
				ch.Fallbacks, changed = &fb, true
			}
			delegationChanged := fl.Changed("delegate") || fl.Changed("can-ask")
			if !changed && !delegationChanged {
				return errors.New("nothing to change: see `crux agent edit --help`")
			}
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			if delegationChanged {
				// Keep whichever half was not given: the current setting.
				cur, err := c.Agent(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				d := cur.Delegation
				if fl.Changed("delegate") {
					d.Enabled = ef.delegate
				}
				if fl.Changed("can-ask") {
					d.Allow = ef.canAsk
				}
				if len(d.Allow) > 0 && !d.Enabled {
					return errors.New("--can-ask needs delegation to be on: add --delegate")
				}
				ch.Delegation = &d
			}
			a, err := c.EditAgent(cmd.Context(), args[0], ch)
			if err != nil {
				return err
			}
			printAgent(cmd, c, a)
			return nil
		},
	}
	ef.register(edit, true)

	var yes bool
	del := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete an agent and its messages (the default agent cannot be deleted)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes && !confirm(cmd, "Delete agent "+args[0]+" and all its messages?") {
				return errors.New("cancelled")
			}
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			if err := c.DeleteAgent(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted agent %q\n", args[0])
			return nil
		},
	}
	del.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")

	cmd.AddCommand(create, edit, del,
		&cobra.Command{
			Use:   "list",
			Short: "List agents with their model and state",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				agents, err := c.Agents(cmd.Context())
				if err != nil {
					return err
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tMODEL\tSTATE\tDEFAULT")
				for _, a := range agents {
					def := ""
					if a.IsDefault {
						def = "yes"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.Name, a.Model, a.State, def)
				}
				return tw.Flush()
			},
		},
		&cobra.Command{
			Use:   "show <name>",
			Short: "Show one agent",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, _, err := connect(true)
				if err != nil {
					return err
				}
				a, err := c.Agent(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				printAgent(cmd, c, a)
				return nil
			},
		},
	)
	return cmd
}

func printAgent(cmd *cobra.Command, c *client.Client, a api.AgentView) {
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "name:       %s\n", a.Name)
	fmt.Fprintf(w, "id:         %s\n", a.ID)
	fmt.Fprintf(w, "default:    %t\n", a.IsDefault)
	fmt.Fprintf(w, "state:      %s\n", a.State)
	fmt.Fprintf(w, "model:      %s\n", a.Model)
	var fb []string
	for _, f := range a.Fallbacks {
		s := f.Model
		if f.AllowRemote {
			s += " (remote allowed)"
		}
		fb = append(fb, s)
	}
	fmt.Fprintf(w, "fallbacks:  %s\n", strings.Join(fb, ", "))
	fmt.Fprintf(w, "on_outage:  %s\n", a.OnOutage)
	fmt.Fprintf(w, "on_removal: %s\n", a.OnRemoval)
	fmt.Fprintf(w, "delegation: %s\n", delegationSummary(cmd, c, a))
	fmt.Fprintf(w, "persona:    %s\n", a.Persona)
	for _, warn := range a.Warnings {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warn)
	}
}

// delegationSummary says whether an agent may hand tasks to others and to whom.
func delegationSummary(cmd *cobra.Command, c *client.Client, a api.AgentView) string {
	if !a.Delegation.Enabled {
		return "off"
	}
	names := map[string]string{}
	if all, err := c.Agents(cmd.Context()); err == nil {
		for _, x := range all {
			names[x.ID] = x.Name
		}
	}
	var allowed []string
	for _, id := range a.Delegation.Allow {
		if n := names[id]; n != "" {
			allowed = append(allowed, n)
		}
	}
	if len(allowed) == 0 {
		return "on (asks you before every task it hands over)"
	}
	return "on, may ask without approval: " + strings.Join(allowed, ", ")
}
