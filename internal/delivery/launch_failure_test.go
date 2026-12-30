package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/launch"
	"dumb-factory/internal/testcmd"
)

func TestIssueWorkerReportsFailuresBeforeAgentLaunch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		breakSetup func(*testing.T, *drainEnv)
		cause      string
		starts     int
	}{
		{"missing workflow skill", func(_ *testing.T, d *drainEnv) { d.w.cfg.WorkflowSkill = "missing.md" }, "read skill file", 0},
		{"worktree preparation", func(t *testing.T, d *drainEnv) {
			if err := os.RemoveAll(filepath.Join(d.repo, ".git")); err != nil {
				t.Fatal(err)
			}
		}, "git", 0},
		{"missing coder binary", func(_ *testing.T, d *drainEnv) {
			d.w.cfg.Coder.Binary = filepath.Join(d.bin, "missing-coder")
		}, "could not be started", 0},
		{"failed coder result", func(*testing.T, *drainEnv) {}, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDrainEnv(t, "failed", false)
			testcmd.Write(filepath.Join(d.bin, "release"), "")
			tc.breakSetup(t, d)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			starts := 0
			ctx, attempt := launch.Track(ctx, func() { starts++ })
			if got := d.w.run(ctx, 1, *d.issue()); got != ResultFailed {
				t.Fatalf("result = %v, want failed", got)
			}
			err := attempt.FailureBeforeStart()
			if starts != tc.starts || (err == nil) != (tc.cause == "") || err != nil && !strings.Contains(err.Error(), tc.cause) {
				t.Fatalf("starts = %d, failure before start = %v, want %d and %q\n%s", starts, err, tc.starts, tc.cause, logText(d.logs))
			}
		})
	}
}
