//go:build unix

package hostcmd

import (
	"context"
	"os/exec"
	"testing"
)

func TestProcessStopCausePreservesOtherSignal(t *testing.T) {
	cmd := exec.Command("sh", "-c", "kill -TERM $$")
	if err := cmd.Run(); err == nil {
		t.Fatal("expected signal termination")
	}
	if got := processStopCause(context.Canceled, cmd.ProcessState); got != nil {
		t.Fatalf("unrelated signal classified as cancellation: %v", got)
	}
}
