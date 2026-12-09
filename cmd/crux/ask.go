package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"crux/internal/client"
	"crux/internal/orchestrator"
)

func newAsk() *cobra.Command {
	var asJSON, noStream bool
	cmd := &cobra.Command{
		Use:   `ask "<message>"`,
		Short: "Send a message to an agent and print the reply",
		Long: `Send a message to an agent and stream the reply to stdout.

A message that starts with @agent:<name> is routed to that agent; otherwise it goes
to the default agent. A mention anywhere else is only a reference. Always quote the
message: in PowerShell an unquoted @name is splatting syntax.`,
		Example: `  crux ask "hello"
  crux ask "@agent:coder fix this"
  crux ask "hi, could you check with @agent:coder?"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			if asJSON || noStream {
				return askOnce(cmd, c, args[0], asJSON)
			}
			return askStream(cmd, c, args[0])
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON (implies --no-stream)")
	cmd.Flags().BoolVar(&noStream, "no-stream", false, "wait for the full reply instead of streaming it")
	return cmd
}

func askStream(cmd *cobra.Command, c *client.Client, message string) error {
	out, errw := cmd.OutOrStdout(), cmd.ErrOrStderr()
	wrote := false
	var notice, fallbackNote string
	err := c.AskStream(cmd.Context(), message, func(ev orchestrator.Event) {
		switch ev.Kind {
		case orchestrator.EventQueued:
			fmt.Fprintf(errw, "waiting in line (%d ahead)\n", ev.Ahead)
		case orchestrator.EventMeta:
			fmt.Fprintf(errw, "→ %s\n", ev.Agent)
		case orchestrator.EventDelegate:
			fmt.Fprintf(errw, "→ asked %s: %s\n", ev.Agent, ev.Text)
		case orchestrator.EventApproval:
			fmt.Fprintf(errw, "waiting for your approval to hand a task to %s: crux runs approve %s (or reject)\n", ev.Agent, ev.RunID)
		case orchestrator.EventToken:
			fmt.Fprint(out, ev.Token)
			wrote = true
		case orchestrator.EventNotice:
			notice = ev.Text
		case orchestrator.EventDone:
			if ev.Fallback {
				fallbackNote = ev.Model
			}
		}
	})
	if wrote {
		fmt.Fprintln(out)
	}
	if fallbackNote != "" {
		fmt.Fprintf(errw, "note: answered by fallback model %s\n", fallbackNote)
	}
	if err != nil {
		return err
	}
	if notice != "" {
		return errors.New(notice)
	}
	return nil
}

func askOnce(cmd *cobra.Command, c *client.Client, message string, asJSON bool) error {
	res, err := c.AskOnce(cmd.Context(), message)
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Result != nil {
		res = apiErr.Result // keep the result so --json still shows what happened
	}
	if res != nil {
		if asJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			_ = enc.Encode(res)
		} else if err == nil {
			fmt.Fprintln(cmd.OutOrStdout(), res.Content)
		}
	}
	return err
}
