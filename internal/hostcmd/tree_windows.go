package hostcmd

import (
	"fmt"
	"os/exec"
	"syscall"
)

const processSetQuota = 0x0100

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	createJobObject          = kernel32.NewProc("CreateJobObjectW")
	assignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	terminateJobObject       = kernel32.NewProc("TerminateJobObject")
)

func isolateProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

type processJob struct{ handle uintptr }

func newProcessJob() (processJob, error) {
	job, _, callErr := createJobObject.Call(0, 0)
	if job == 0 {
		return processJob{}, fmt.Errorf("create job object: %w", callErr)
	}
	return processJob{handle: job}, nil
}

func (j processJob) assign(pid int) error {
	process, err := syscall.OpenProcess(processSetQuota|syscall.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process for job object: %w", err)
	}
	defer func() { _ = syscall.CloseHandle(process) }()
	if ok, _, callErr := assignProcessToJobObject.Call(j.handle, uintptr(process)); ok == 0 {
		return fmt.Errorf("assign process to job object: %w", callErr)
	}
	return nil
}

func (j processJob) close() {
	if j.handle != 0 {
		_ = syscall.CloseHandle(syscall.Handle(j.handle))
	}
}

func (t *ProcessTree) terminate() error {
	err := t.cmd.Process.Kill()
	if t.job.handle != 0 {
		_, _, _ = terminateJobObject.Call(t.job.handle, 1)
	}
	return err
}
