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

func startProcessTree(cmd *exec.Cmd) (kill func(), err error) {
	job, _, callErr := createJobObject.Call(0, 0)
	if job == 0 {
		return nil, fmt.Errorf("create job object: %w", callErr)
	}
	closeJob := func() { _ = syscall.CloseHandle(syscall.Handle(job)) }
	if err := cmd.Start(); err != nil {
		closeJob()
		return nil, err
	}
	if err := assignToJob(job, cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		closeJob()
		return nil, err
	}
	return func() {
		_, _, _ = terminateJobObject.Call(job, 1)
		closeJob()
	}, nil
}

func assignToJob(job uintptr, pid int) error {
	process, err := syscall.OpenProcess(processSetQuota|syscall.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process for job object: %w", err)
	}
	defer func() { _ = syscall.CloseHandle(process) }()
	if ok, _, callErr := assignProcessToJobObject.Call(job, uintptr(process)); ok == 0 {
		return fmt.Errorf("assign process to job object: %w", callErr)
	}
	return nil
}
