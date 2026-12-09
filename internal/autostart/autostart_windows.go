//go:build windows

// Package autostart makes the daemon start when the user logs in. It is opt-in
// (`crux daemon install`) and fully reversible (`crux daemon uninstall`).
package autostart

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows/registry"
)

// runKey is the per-user list of programs started at logon. It needs no administrator rights.
// It is a variable so tests can point it at a throwaway key.
var runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

const valueName = "Crux"

// command is what Windows runs at logon. `daemon start` launches the daemon detached and exits.
func command(exe string) string { return fmt.Sprintf(`"%s" daemon start`, exe) }

// Install registers exe to start the daemon at logon.
func Install(exe string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open the startup list: %w", err)
	}
	defer k.Close()
	return k.SetStringValue(valueName, command(exe))
}

// Uninstall removes the entry. It is not an error if there is none.
func Uninstall() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(valueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

// Installed reports whether autostart is set up, and the command that will run.
func Installed() (bool, string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	defer k.Close()
	v, _, err := k.GetStringValue(valueName)
	if errors.Is(err, registry.ErrNotExist) {
		return false, "", nil
	}
	return err == nil, v, err
}
