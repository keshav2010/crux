package main

import (
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

func newMemory() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "memory",
		Short: "See, add, edit and delete what an agent has learned about you",
		Long: `Agents learn facts about you from your conversations. Each agent only knows what it
learned itself. Everything it learned is listed here, and you can change or delete any of it.`,
	}
	var agentRef string

	list := &cobra.Command{
		Use: "list", Short: "List the facts an agent knows", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			facts, err := c.Facts(cmd.Context(), agentRef)
			if err != nil {
				return err
			}
			if len(facts) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "Nothing learned yet.")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSOURCE\tFACT")
			for _, f := range facts {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", f.ID, f.Source, f.Content)
			}
			return tw.Flush()
		},
	}

	add := &cobra.Command{
		Use: `add "<fact>"`, Short: "Tell an agent something to remember", Args: cobra.ExactArgs(1),
		Example: `  crux memory add "I am allergic to peanuts"
  crux memory add "I prefer metric units" --agent coder`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			f, err := c.AddFact(cmd.Context(), agentRef, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Remembered (%s): %s\n", f.ID, f.Content)
			return nil
		},
	}

	show := &cobra.Command{
		Use: "show <id>", Short: "Show one fact", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			f, err := c.Fact(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "id:         %s\nfact:       %s\nsource:     %s\nconfidence: %.2f\nscope:      %s\nupdated:    %s\n",
				f.ID, f.Content, f.Source, f.Confidence, f.Scope, f.UpdatedAt.Local().Format("2006-01-02 15:04"))
			if f.SourceMessageID != "" {
				fmt.Fprintf(w, "learned from message %s\n", f.SourceMessageID)
			}
			return nil
		},
	}

	edit := &cobra.Command{
		Use: `edit <id> "<new text>"`, Short: "Change a fact", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			f, err := c.EditFact(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Updated (%s): %s\n", f.ID, f.Content)
			return nil
		},
	}

	var yes bool
	del := &cobra.Command{
		Use: "delete <id>", Short: "Forget a fact", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			if !yes {
				f, err := c.Fact(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				if !confirm(cmd, "Forget \""+f.Content+"\"?") {
					return errors.New("cancelled")
				}
			}
			if err := c.DeleteFact(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Forgotten.")
			return nil
		},
	}
	del.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")

	for _, c := range []*cobra.Command{list, add} {
		c.Flags().StringVar(&agentRef, "agent", "", "agent whose knowledge to use (default: the default agent)")
	}
	cmd.AddCommand(list, add, show, edit, del)
	return cmd
}
