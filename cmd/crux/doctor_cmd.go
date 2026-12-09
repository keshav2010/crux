package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"crux/internal/provider"
)

func newEmbeddings() *cobra.Command {
	cmd := &cobra.Command{Use: "embeddings", Short: "Set up the embedding model used to organise conversations"}

	var providerName, model string
	setup := &cobra.Command{
		Use:   "setup",
		Short: "Install and activate an embedding model (default: nomic-embed-text through Ollama)",
		Long: `Conversations are organised into threads by comparing embeddings, so Crux needs a small
local embedding model. This pulls it through the provider and checks that it works.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			errw := cmd.ErrOrStderr()
			last := ""
			v, err := c.SetupEmbeddings(cmd.Context(), providerName, model, func(p provider.Progress) {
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
				if providerName == "ollama" && strings.Contains(err.Error(), "cannot reach") {
					return fmt.Errorf("%w\nInstall and start Ollama from https://ollama.com, then run `crux providers add ollama` and try again", err)
				}
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Embeddings now use %s/%s\n", v.Provider, v.Model)
			return nil
		},
	}
	setup.Flags().StringVar(&providerName, "provider", "ollama", "provider that serves the embedding model")
	setup.Flags().StringVar(&model, "model", "nomic-embed-text", "embedding model")

	status := &cobra.Command{
		Use:   "status",
		Short: "Show which embedding model is in use and whether it works",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			v, err := c.Embeddings(cmd.Context())
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if !v.Configured {
				fmt.Fprintln(w, "not configured: run `crux embeddings setup`")
				return errors.New("embeddings are not configured")
			}
			fmt.Fprintf(w, "model:   %s/%s\nhealthy: %t\n", v.Provider, v.Model, v.Healthy)
			if v.Builtin {
				fmt.Fprintln(w, "note:    this is the built-in lexical test embedder, not a semantic model; run `crux embeddings setup` for Ollama")
			}
			if v.Error != "" {
				fmt.Fprintf(w, "error:   %s\n", v.Error)
				return errors.New("embedding model is not working")
			}
			return nil
		},
	}
	cmd.AddCommand(setup, status)
	return cmd
}

func newDoctor() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check that Crux is set up and working",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := cmd.OutOrStdout()
			failed := 0
			check := func(ok bool, what, hint string) {
				mark := "ok  "
				if !ok {
					mark = "FAIL"
					failed++
				}
				fmt.Fprintf(w, "[%s] %s\n", mark, what)
				if !ok && hint != "" {
					fmt.Fprintf(w, "       %s\n", hint)
				}
			}
			c, p, err := connect(true)
			if err != nil {
				check(false, "daemon", err.Error())
				return errors.New("crux is not working")
			}
			check(true, "daemon running ("+addr(p)+")", "")

			agents, err := c.Agents(cmd.Context())
			check(err == nil && len(agents) > 0, "default agent exists", "run `crux init`")
			for _, a := range agents {
				check(a.State == "ready", fmt.Sprintf("agent %s is %s (model %s)", a.Name, a.State, a.Model),
					"see `crux agent show "+a.Name+"` and `crux models list`")
			}

			providers, err := c.Providers(cmd.Context())
			if err == nil {
				for _, pr := range providers {
					check(pr.Health == "healthy", fmt.Sprintf("provider %s (%s) is %s", pr.Name, pr.Type, pr.Health), pr.Error)
				}
			}

			emb, err := c.Embeddings(cmd.Context())
			switch {
			case err != nil || !emb.Configured:
				check(false, "embedding model configured", "run `crux embeddings setup`")
			case emb.Builtin:
				check(emb.Healthy, "embedding model is the built-in lexical test embedder", "for semantic threading run `crux embeddings setup`")
			default:
				check(emb.Healthy, fmt.Sprintf("embedding model %s/%s works", emb.Provider, emb.Model), emb.Error)
			}
			if failed > 0 {
				return fmt.Errorf("%d check(s) failed", failed)
			}
			return nil
		},
	}
}

// newDebug groups developer-only commands. They are hidden because users never manage
// conversations (see docs/CONVERSATIONS.md).
func newDebug() *cobra.Command {
	cmd := &cobra.Command{Use: "debug", Short: "Developer tools", Hidden: true}
	var limit int
	attach := &cobra.Command{
		Use:   "attach <agent>",
		Short: "Show the thread engine's recent decisions for an agent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := connect(true)
			if err != nil {
				return err
			}
			log, err := c.AttachLog(cmd.Context(), args[0], limit)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			for _, d := range log {
				deg := ""
				if d.Degraded {
					deg = " (degraded)"
				}
				fmt.Fprintf(w, "%s  %-8s thread=%s%s  %s\n", d.CreatedAt.Local().Format("2006-01-02 15:04:05"), d.Outcome, d.ThreadID, deg, d.Reason)
				if len(d.Parents) > 0 {
					fmt.Fprintf(w, "    parents: %s\n", strings.Join(d.Parents, ", "))
				}
				for _, cd := range d.Candidates {
					fmt.Fprintf(w, "    candidate %s  similarity=%.3f score=%.3f\n", cd.ThreadID, cd.Similarity, cd.Score)
				}
			}
			return nil
		},
	}
	attach.Flags().IntVar(&limit, "limit", 20, "number of decisions to show")
	cmd.AddCommand(attach)
	return cmd
}
