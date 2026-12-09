package main

import (
	"fmt"
	"os/exec"
	"runtime"

	"github.com/spf13/cobra"

	"crux/internal/config"
)

func newUI() *cobra.Command {
	var noOpen bool
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Open the web UI in your browser",
		Long: `Open the minimal web UI served by the local daemon. The link carries your local API
token in the URL fragment (which browsers never send to a server), so the page can sign in.
Do not share the link.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, p, err := connect(true)
			if err != nil {
				return err
			}
			token, err := config.EnsureToken(p)
			if err != nil {
				return err
			}
			addr := config.Addr()
			if d, err := config.ReadDaemonInfo(p); err == nil && d.Addr != "" {
				addr = d.Addr
			}
			url := fmt.Sprintf("http://%s/#token=%s", addr, token)
			if noOpen {
				fmt.Fprintln(cmd.OutOrStdout(), url)
				return nil
			}
			if err := openBrowser(url); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "could not open a browser (%v); open this link yourself:\n", err)
				fmt.Fprintln(cmd.OutOrStdout(), url)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Opened http://%s in your browser.\n", addr)
			return nil
		},
	}
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "print the link instead of opening a browser")
	return cmd
}

func openBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}
