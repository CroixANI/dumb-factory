package delivery

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/launch"
	"dumb-factory/internal/testcmd"
)

func TestLaunchErrorLevel(t *testing.T) {
	for _, tc := range []struct {
		name           string
		once, launched bool
		err            error
		level          string
		want           Result
	}{
		{"continuous before launch", false, false, os.ErrNotExist, "WARN", ResultFailed},
		{"continuous after launch", false, true, os.ErrNotExist, "ERROR", ResultFailed},
		{"once before launch", true, false, os.ErrNotExist, "ERROR", ResultFailed},
		{"canceled before launch", false, false, context.Canceled, "INFO", ResultCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &syncBuffer{}
			logger := slog.New(slog.NewTextHandler(logs, nil))
			w := &issueWorker{gate: newProviderGate(nil, nil, tc.once, "claude", logger)}
			ctx, _ := launch.Track(context.Background(), nil)
			if tc.launched {
				launch.Started(ctx)
			}
			got := w.launchError(ctx, logger, "worker setup failed", tc.err)
			if out := logText(logs); got != tc.want || strings.Count(out, "level=") != 1 || !strings.Contains(out, "level="+tc.level) || !strings.Contains(out, "worker setup failed") {
				t.Fatalf("result = %v, want %v and one %s record:\n%s", got, tc.want, tc.level, out)
			}
		})
	}
}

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
			if out := logText(d.logs); strings.Contains(out, "level=ERROR") {
				t.Fatalf("continuous early failure logged an error:\n%s", out)
			}
		})
	}
}
