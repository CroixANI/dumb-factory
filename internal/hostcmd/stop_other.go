//go:build !unix

package hostcmd

import "os"

func processStopCause(stopErr error, _ *os.ProcessState) error { return stopErr }
