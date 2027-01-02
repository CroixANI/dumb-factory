package hostcmd

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"
)

const (
	processSetQuota                     = 0x0100
	processSuspendResume                = 0x0800
	createSuspended                     = 0x00000004
	jobObjectBasicAccountingInformation = 1
)

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	createJobObject           = kernel32.NewProc("CreateJobObjectW")
	assignProcessToJobObject  = kernel32.NewProc("AssignProcessToJobObject")
	terminateJobObject        = kernel32.NewProc("TerminateJobObject")
	queryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
	ntResumeProcess           = syscall.NewLazyDLL("ntdll.dll").NewProc("NtResumeProcess")

	errClosedJob = errors.New("closed job object")
)

type jobAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

func isolateProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

func startSuspended(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createSuspended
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
	process, err := syscall.OpenProcess(processSetQuota|syscall.PROCESS_TERMINATE|processSuspendResume, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process for job object: %w", err)
	}
	defer func() { _ = syscall.CloseHandle(process) }()
	if ok, _, callErr := assignProcessToJobObject.Call(j.handle, uintptr(process)); ok == 0 {
		return fmt.Errorf("assign process to job object: %w", callErr)
	}
	if status, _, _ := ntResumeProcess.Call(uintptr(process)); status != 0 {
		return fmt.Errorf("resume process: NTSTATUS %#x", status)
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

func (t *ProcessTree) terminateDescendants() error {
	if t.job.handle == 0 {
		return errClosedJob
	}
	if ok, _, callErr := terminateJobObject.Call(t.job.handle, 1); ok == 0 {
		return fmt.Errorf("terminate job object: %w", callErr)
	}
	return nil
}

func (t *ProcessTree) survivors() (bool, error) {
	if t.job.handle == 0 {
		return false, errClosedJob
	}
	var info jobAccounting
	ok, _, callErr := queryInformationJobObject.Call(t.job.handle, jobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info), 0)
	if ok == 0 {
		return false, fmt.Errorf("query job object: %w", callErr)
	}
	return info.ActiveProcesses != 0, nil
}
