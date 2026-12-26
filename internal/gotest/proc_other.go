//go:build !unix

package gotest

import "os/exec"

// shortcut: without process groups only the go command is stopped, not a test
// binary it started, use a job object on Windows when someone runs this there.
func ownGroup(*exec.Cmd) {}

func killGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }
