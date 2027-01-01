package repocmd

import (
	"fmt"
	"syscall"
	"testing"
)

func TestTransientFailure(t *testing.T) {
	const lock = "Error: parallel golangci-lint is running"
	const output = lock + "\r\nThe command is terminated due to an error: parallel golangci-lint is running\r\n"
	lint := []string{"golangci-lint", "run", "./..."}
	for _, tc := range []struct {
		name string
		res  Result
		want bool
	}{
		{"busy lint", Result{Outcome: Failed, Args: lint, ExitCode: 3, Output: lock}, true},
		{"windows path", Result{Outcome: Failed, Args: []string{`C:\tools\golangci-lint.EXE`, "run"}, ExitCode: 3, Output: output}, true},
		{"temporary start failure", Result{Outcome: Failed, startFailed: true, Cause: fmt.Errorf("start: %w", syscall.EAGAIN)}, true},
		{"busy executable", Result{Outcome: Failed, startFailed: true, Cause: syscall.ETXTBSY}, true},
		{"missing executable", Result{Outcome: Failed, startFailed: true, Cause: syscall.ENOENT}, false},
		{"status failed", Result{Outcome: Failed, Cause: syscall.EAGAIN, Args: lint, ExitCode: 3, Output: output}, false},
		{"other program", Result{Outcome: Failed, Args: []string{"go", "run"}, ExitCode: 3, Output: output}, false},
		{"other subcommand", Result{Outcome: Failed, Args: []string{"golangci-lint", "config"}, ExitCode: 3, Output: output}, false},
		{"other exit code", Result{Outcome: Failed, Args: lint, ExitCode: 1, Output: output}, false},
		{"mixed diagnostics", Result{Outcome: Failed, Args: lint, ExitCode: 3, Output: "lint error\n" + output}, false},
		{"truncated", Result{Outcome: Failed, Args: lint, ExitCode: 3, Output: output, OmittedBytes: 1}, false},
		{"changed files", Result{Outcome: Failed, Args: lint, ExitCode: 3, Output: output, Changed: []string{"main.go"}}, false},
		{"timed out", Result{Outcome: TimedOut, Args: lint, ExitCode: 3, Output: output}, false},
		{"canceled", Result{Outcome: Canceled, Args: lint, ExitCode: 3, Output: output}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.res.TransientFailure(); got != tc.want {
				t.Fatalf("TransientFailure() = %v, want %v", got, tc.want)
			}
		})
	}
}
