//go:build !unix

package hostcmd

import (
	"os"
	"os/exec"
)

func processStopCause(stopErr error, _ *os.ProcessState) error { return stopErr }

func isolateProcessGroup(*exec.Cmd) {}
