package main

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"crux/internal/autostart"
	"crux/internal/config"
	"crux/internal/daemon"
)

func newDaemon() *cobra.Command {
	cmd := &cobra.Command{Use: "daemon", Short: "Control the background daemon"}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "run",
			Short: "Run the daemon in the foreground (used by `daemon start`)",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				p, err := config.Load()
				if err != nil {
					return err
				}
				slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
				return daemon.Run(cmd.Context(), p, version)
			},
		},
		&cobra.Command{
			Use:   "start",
			Short: "Start the daemon in the background if it is not running",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				_, p, err := connect(true)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "daemon running (%s)\n", addr(p))
				return nil
			},
		},
		&cobra.Command{
			Use:   "stop",
			Short: "Stop the daemon",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				c, _, err := connect(false)
				if err != nil {
					fmt.Fprintln(cmd.OutOrStdout(), "daemon is not running")
					return nil
				}
				if err := c.Shutdown(cmd.Context()); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "daemon stopping")
				return nil
			},
		},
		&cobra.Command{
			Use:   "install",
			Short: "Start the daemon automatically when you log in (Windows, macOS)",
			Long: `Registers this executable to start the daemon at logon (a LaunchAgent on macOS), for your user only (no administrator
rights). Run it from the final location of crux: moving the program afterwards breaks it, and
you would run install again. Undo it with 'crux daemon uninstall'.`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				exe, err := os.Executable()
				if err != nil {
					return err
				}
				if err := autostart.Install(exe); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "The daemon will start at login using %s\n", exe)
				return nil
			},
		},
		&cobra.Command{
			Use:   "uninstall",
			Short: "Stop starting the daemon at login",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				if err := autostart.Uninstall(); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "The daemon will no longer start at login.")
				return nil
			},
		},
		&cobra.Command{
			Use:   "status",
			Short: "Show whether the daemon is running",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				_, p, err := connect(false)
				if err != nil {
					return fmt.Errorf("daemon is not running")
				}
				fmt.Fprintf(cmd.OutOrStdout(), "daemon running (%s)\n", addr(p))
				if on, c, err := autostart.Installed(); err == nil {
					if on {
						fmt.Fprintf(cmd.OutOrStdout(), "autostart: on (%s)\n", c)
					} else {
						fmt.Fprintln(cmd.OutOrStdout(), "autostart: off (enable with `crux daemon install`)")
					}
				}
				return nil
			},
		},
	)
	return cmd
}

func addr(p config.Paths) string {
	if d, err := config.ReadDaemonInfo(p); err == nil {
		return fmt.Sprintf("%s, pid %d", d.Addr, d.PID)
	}
	return config.Addr()
}
