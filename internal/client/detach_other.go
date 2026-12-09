//go:build !windows

package client

import (
	"os/exec"
	"syscall"
)

// detach makes the child outlive the CLI.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
