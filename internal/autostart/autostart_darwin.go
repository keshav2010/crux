//go:build darwin

// Package autostart makes the daemon start when the user logs in. It is opt-in
// (`crux daemon install`) and fully reversible (`crux daemon uninstall`).
//
// On macOS this is a per-user LaunchAgent in ~/Library/LaunchAgents: no administrator rights.
package autostart

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// agentsDir is where the user's LaunchAgents live. It is a variable so tests can use a
// throwaway directory.
var agentsDir = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents"), nil
}

// launchctl runs the launchctl tool. It is a variable so tests do not touch the real launchd.
var launchctl = func(args ...string) error { return exec.Command("launchctl", args...).Run() }

func plistPath() (string, error) {
	dir, err := agentsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, label+".plist"), nil
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// Install registers exe to start the daemon at login, and starts it now as launchd would.
func Install(exe string) error {
	path, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	// Replace a loaded older copy first; ignore the error when none is loaded.
	_ = launchctl("bootout", domain()+"/"+label)
	if err := os.WriteFile(path, []byte(plist(exe)), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// Loading is best effort: the file alone makes it start at the next login.
	_ = launchctl("bootstrap", domain(), path)
	return nil
}

// Uninstall removes the LaunchAgent. It is not an error if there is none.
func Uninstall() error {
	path, err := plistPath()
	if err != nil {
		return err
	}
	_ = launchctl("bootout", domain()+"/"+label)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Installed reports whether autostart is set up, and the command that will run.
func Installed() (bool, string, error) {
	path, err := plistPath()
	if err != nil {
		return false, "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, fmt.Sprintf(`"%s" daemon start`, plistProgram(data)), nil
}
