//go:build !windows && !darwin

// Package autostart makes the daemon start when the user logs in. Windows and macOS are supported so far.
package autostart

import "errors"

var errUnsupported = errors.New("autostart is only supported on Windows and macOS so far")

func Install(string) error             { return errUnsupported }
func Uninstall() error                 { return errUnsupported }
func Installed() (bool, string, error) { return false, "", errUnsupported }
