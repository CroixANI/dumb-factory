package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPollIntervalOverflowCLI(t *testing.T) {
	const oversized = "9223372037"
	for _, tc := range []struct {
		name  string
		args  []string
		setup bool
		want  string
	}{
		{"startup", []string{"--once"}, false, "poll_interval"},
		{"resume", []string{"resume", "--pr=42"}, false, "poll_interval"},
		{"setup", []string{"--once"}, true, "invalid poll interval"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "", tc.args...)
			if tc.setup {
				cmd.Stdin = strings.NewReader("o/r\nclaude\nskill.md\n\n" + oversized + "\n\n")
			} else {
				writeFixture(t, dir, "config.json", `{"repo":"o/r","poll_interval":`+oversized+`}`)
			}
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure || !strings.Contains(string(out), tc.want) {
				t.Fatalf("exit = %v, want failure mentioning %q\n%s", err, tc.want, out)
			}
			if tc.setup {
				assertResumeCLIAbsent(t, filepath.Join(dir, "config.json"))
			}
			assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory"))
		})
	}
}
