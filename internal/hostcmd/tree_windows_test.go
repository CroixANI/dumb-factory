package hostcmd

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestProcessTreeHoldsTheCommandUntilItJoinsTheJob(t *testing.T) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperEnv+"=echo")
	tree := NewProcessTree(cmd)
	ranEarly := false
	tree.beforeAttach = func() {
		handle, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
		if err != nil {
			t.Errorf("open the started process: %v", err)
			return
		}
		defer func() { _ = syscall.CloseHandle(handle) }()
		event, err := syscall.WaitForSingleObject(handle, 500)
		if err != nil {
			t.Errorf("wait for the started process: %v", err)
		}
		ranEarly = event == syscall.WAIT_OBJECT_0
	}
	if err := tree.Run(); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if ranEarly {
		t.Fatal("the command exited before it joined the job object")
	}
}
