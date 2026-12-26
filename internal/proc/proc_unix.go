//go:build unix

// Package proc starts commands that can be stopped together with everything
// they started, and that a Ctrl-C in the terminal does not reach.
package proc

import (
	"os/exec"
	"syscall"
	"time"
)

// OwnGroup puts the command in a process group of its own: go test starts the
// test binary, and that may start more, and all of them must be stopped together.
func OwnGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// KillGroup stops a started command and everything in its group.
func KillGroup(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

// WaitGroup waits until everything in the group of a command that KillGroup
// stopped is gone, for two seconds at most. The command itself can be gone
// before what it started: a killed process still ends the write it is in.
func WaitGroup(cmd *exec.Cmd) {
	for range 400 {
		if syscall.Kill(-cmd.Process.Pid, 0) != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}
