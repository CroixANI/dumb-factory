//go:build unix

package hostcmd

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestProcessStopCausePreservesOtherSignal(t *testing.T) {
	if os.Getenv("HOSTCMD_SIGNAL_SELF") == "1" {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		t.Fatal("signal did not terminate process")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessStopCausePreservesOtherSignal$")
	cmd.Env = append(os.Environ(), "HOSTCMD_SIGNAL_SELF=1")
	if err := cmd.Run(); err == nil {
		t.Fatal("expected signal termination")
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
		t.Fatalf("expected SIGTERM, got %v", cmd.ProcessState)
	}
	if got := processStopCause(context.Canceled, cmd.ProcessState); got != nil {
		t.Fatalf("unrelated signal classified as cancellation: %v", got)
	}
}
