package main

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRepositoryIdentityDiagnostics(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux state paths")
	}
	for _, tc := range []struct {
		repo, startup, resume string
	}{
		{"owner", "invalid repo format; expected owner/repo", "acquire repository lock for owner: invalid repository name"},
		{"/r", "invalid repo format; expected owner/repo", "acquire repository lock for /r: invalid repository owner"},
		{"o/r/x", "invalid repository name", "acquire repository lock for o/r/x: invalid repository name"},
		{"-o/r", "invalid repository owner", "acquire repository lock for -o/r: invalid repository owner"},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "config.json", fmt.Sprintf(`{"repo":%q,"coder":"claude"}`, tc.repo))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for _, mode := range []struct {
				args []string
				want string
			}{
				{[]string{"--once"}, tc.startup},
				{[]string{"resume", "--pr=1"}, tc.resume},
			} {
				cmd := onceCLICommand(ctx, dir, "", mode.args...)
				out, err := cmd.CombinedOutput()
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure || !strings.Contains(string(out), mode.want) {
					t.Errorf("%v: exit = %v, output = %s, want %q", mode.args, err, out, mode.want)
				}
				assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory"))
			}
		})
	}
}
