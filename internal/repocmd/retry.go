package repocmd

import (
	"errors"
	"strings"
	"syscall"
)

func (res Result) TransientFailure() bool {
	if res.Outcome != Failed || len(res.Changed) != 0 || res.OmittedBytes != 0 {
		return false
	}
	if res.startFailed {
		return errors.Is(res.Cause, syscall.EAGAIN) || errors.Is(res.Cause, syscall.ETXTBSY)
	}
	if res.Cause != nil || res.ExitCode != 3 || len(res.Args) < 2 || res.Args[1] != "run" {
		return false
	}
	program := res.Args[0]
	name := strings.ToLower(program[strings.LastIndexAny(program, `/\`)+1:])
	if strings.TrimSuffix(name, ".exe") != "golangci-lint" {
		return false
	}
	const lock = "Error: parallel golangci-lint is running"
	const termination = "The command is terminated due to an error: parallel golangci-lint is running"
	output := strings.ReplaceAll(strings.TrimSpace(res.Output), "\r\n", "\n")
	return output == lock || output == lock+"\n"+termination
}
