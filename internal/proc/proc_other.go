//go:build !unix

// Package proc is described in proc_unix.go.
package proc

import "os/exec"

// shortcut: without process groups only the go command is stopped, not a test
// binary it started, use a job object on Windows when someone runs this there.
func OwnGroup(*exec.Cmd) {}

func KillGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }

func WaitGroup(*exec.Cmd) {}
