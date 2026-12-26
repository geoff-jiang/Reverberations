//go:build unix

// Package proc starts commands that can be stopped together with everything
// they started, and that a Ctrl-C in the terminal does not reach.
package proc

import (
	"os/exec"
	"syscall"
)

// OwnGroup puts the command in a process group of its own: go test starts the
// test binary, and that may start more, and all of them must be stopped together.
func OwnGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// KillGroup stops a started command and everything in its group.
func KillGroup(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
