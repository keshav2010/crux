package main

import (
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"crux/internal/api"
	"crux/internal/client"
	"crux/internal/run"
)

func newRuns() *cobra.Command {
	var agentRef string
	var all bool
	var limit int
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "See what agents are working on; cancel, approve or reject tasks",
		Long: `A run is one task given to one agent: a message you sent, or a task another agent handed
over. An agent does one run at a time and the rest wait in line. By default this lists the runs
that have not finished; --all adds finished ones.

An agent that is allowed to delegate may ask another agent for help. If the other agent is not on
its allowed list, the task waits here, "awaiting_approval", until you approve or reject it.`,
		Example: `  crux runs
  crux runs --agent coder
  crux runs cancel run_ab12cd34
  crux runs approve run_ab12cd34 --always`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			q := runQuery(agentRef, all, limit)
			rs, err := c.Runs(cmd.Context(), q)
			if err != nil {
				return err
			}
			if len(rs) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No runs.")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tAGENT\tSTATUS\tFROM\tAGE\tTASK")
			for _, r := range rs {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Agent, r.Status, runFrom(r), age(r.CreatedAt), clip(r.Task, 60))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&agentRef, "agent", "", "only this agent's runs")
	cmd.Flags().BoolVar(&all, "all", false, "include finished runs")
	cmd.Flags().IntVar(&limit, "limit", 0, "show at most this many (default 200, or 30 with --all)")

	show := &cobra.Command{
		Use: "show <id>", Short: "Show one run", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			r, err := c.Run(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "id:        %s\n", r.ID)
			fmt.Fprintf(w, "agent:     %s\n", r.Agent)
			fmt.Fprintf(w, "status:    %s\n", r.Status)
			fmt.Fprintf(w, "from:      %s\n", runFrom(r.RunView))
			fmt.Fprintf(w, "depth:     %d\n", r.Depth)
			if r.ParentRunID != "" {
				fmt.Fprintf(w, "waited on by: %s\n", r.ParentRunID)
			}
			if len(r.Children) > 0 {
				fmt.Fprintf(w, "waiting on:   %s\n", strings.Join(r.Children, ", "))
			}
			if r.Error != "" {
				fmt.Fprintf(w, "error:     %s\n", r.Error)
			}
			fmt.Fprintf(w, "created:   %s\n", r.CreatedAt.Local().Format(time.RFC3339))
			fmt.Fprintf(w, "task:      %s\n", r.Task)
			return nil
		},
	}

	cancel := &cobra.Command{
		Use: "cancel <id>", Short: "Stop a run (a queued one is removed; a working one stops and keeps its partial reply)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			if err := c.CancelRun(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Cancelling %s (and anything it started).\n", args[0])
			return nil
		},
	}

	var always bool
	approve := &cobra.Command{
		Use: "approve <id> [--always]", Short: "Let an agent hand a task to an agent it may not ask on its own", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			if err := c.ApproveRun(cmd.Context(), args[0], always); err != nil {
				return err
			}
			msg := "Approved."
			if always {
				msg = "Approved, and the agent may ask this agent again without asking you."
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		},
	}
	approve.Flags().BoolVar(&always, "always", false, "also allow the asking agent to ask this agent from now on")

	reject := &cobra.Command{
		Use: "reject <id>", Short: "Refuse a task an agent wants to hand to another agent", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			if err := c.RejectRun(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Rejected. The asking agent has been told.")
			return nil
		},
	}

	cmd.AddCommand(show, cancel, approve, reject)
	return cmd
}

// runQuery turns the flags of `crux runs` into a query.
func runQuery(agentRef string, all bool, limit int) client.RunQuery {
	q := client.RunQuery{Agent: agentRef, Limit: limit}
	if !all {
		q.Statuses = []string{string(run.AwaitingApproval), string(run.Queued), string(run.Running), string(run.Waiting)}
	} else if limit == 0 {
		q.Limit = 30
	}
	return q
}

// runFrom says who asked for a run.
func runFrom(r api.RunView) string {
	if r.Requester == run.RequesterUser {
		return "you"
	}
	if r.RequesterName != "" {
		return "agent " + r.RequesterName
	}
	return "an agent"
}

func age(t time.Time) string {
	d := time.Since(t).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
