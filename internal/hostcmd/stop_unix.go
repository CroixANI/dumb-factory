//go:build unix

package hostcmd

import (
	"os"
	"os/exec"
	"syscall"
)

func processStopCause(stopErr error, state *os.ProcessState) error {
	if state != nil {
		if status, ok := state.Sys().(syscall.WaitStatus); ok && (!status.Signaled() || status.Signal() != syscall.SIGKILL) {
			return nil
		}
	}
	return stopErr
}

func isolateProcessGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func startProcessTree(cmd *exec.Cmd) (kill func(), err error) {
	isolateProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	group := -cmd.Process.Pid
	return func() { _ = syscall.Kill(group, syscall.SIGKILL) }, nil
}
