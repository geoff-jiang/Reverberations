//go:build unix

package gotest

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the command in a process group of its own: go test starts the
// test binary, and that may start more, and all of them must be stopped together.
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// killGroup stops a started command and everything in its group.
func killGroup(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
