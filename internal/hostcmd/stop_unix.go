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

func isolateProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid, cmd.SysProcAttr.Pgid = true, 0
}

type processJob struct{}

func newProcessJob() (processJob, error) { return processJob{}, nil }

func (processJob) assign(int) error { return nil }

func (processJob) close() {}

func (t *ProcessTree) terminate() error {
	err := t.cmd.Process.Kill()
	_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
	return err
}
