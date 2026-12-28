//go:build unix

package testcmd

import (
	"os/exec"
	"syscall"
)

func newForegroundGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func interruptForegroundGroup() error { return syscall.Kill(0, syscall.SIGINT) }
