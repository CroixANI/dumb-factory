package delivery

import (
	"context"
	_ "embed"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

//go:embed testdata/claude-rate-limit.json
var claudeRateLimitEvent string

func TestTelemetryRecordsClaudeLimitsDuringTheRun(t *testing.T) {
	requireProcessTier(t)
	const result = `{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"summary":"s","verdict":"approve","comments":[]}}`
	for _, role := range []string{workerCoder, workerReviewer} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			binary := testcmd.Install(t, filepath.Join(dir, "claude"), "held-agent", claudeRateLimitEvent, result)
			logs := &syncBuffer{}
			logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			env := startTeleEnv(t, 1, nil)
			tr := env.tele.beginIssue(1, &github.Issue{Number: 12})
			ctx, cancel := context.WithTimeout(withTrace(context.Background(), tr), 30*time.Second)
			defer cancel()

			done := make(chan error, 1)
			go func() {
				var err error
				if role == workerCoder {
					coder := &runner.SubprocessCoder{Provider: "claude", Binary: binary, Logger: logger, SuppressStderr: true}
					_, err = tracedCoderRun(ctx, coder, roleImplementation, "claude", "p", dir)
				} else {
					reviewer := &runner.SubprocessReviewer{Provider: "claude", Binary: binary, Logger: logger, SuppressStderr: true}
					_, err = tracedReviewerRun(withRound(ctx, 1), reviewer, "claude", "p", dir)
				}
				done <- err
			}()
			var limits []store.ProviderLimits
			for len(limits) == 0 {
				select {
				case err := <-done:
					t.Fatalf("the run ended before its limits were published: %v", err)
				case <-time.After(5 * time.Millisecond):
					limits = env.w.Snapshot().ProviderLimits
				}
			}
			testcmd.Write(filepath.Join(dir, "release"), "")
			if err := <-done; err != nil {
				t.Fatal(err)
			}

			if len(limits) != 1 || limits[0].Provider != "claude" || limits[0].Group != "" || limits[0].Source != runner.LimitSourceClaudeStream || len(limits[0].Windows) != 2 {
				t.Fatalf("limits = %+v", limits)
			}
			for i, want := range []struct {
				kind    string
				used    float64
				seconds int64
			}{{store.LimitWindow5h, 15, store.LimitWindow5hSeconds}, {store.LimitWindowWeekly, 7, store.LimitWindowWeeklySeconds}} {
				w := limits[0].Windows[i]
				if w.Kind != want.kind || w.UsedPercent == nil || *w.UsedPercent != want.used || w.DurationSeconds != want.seconds || w.ResetsAt == nil || w.ResetsAt.Unix() != 1997440400 {
					t.Errorf("window = %+v, want %+v", w, want)
				}
			}
			stored, err := os.ReadFile(env.store().LimitsPath())
			if err != nil {
				t.Fatal(err)
			}
			for name, text := range map[string]string{"limits.json": string(stored), "log": logText(logs) + logText(env.logs)} {
				for _, raw := range []string{"org_level_disabled", "utilization", "surpassedThreshold"} {
					if strings.Contains(text, raw) {
						t.Errorf("%s contains provider output %q: %s", name, raw, text)
					}
				}
			}
		})
	}
}

func TestTelemetryIgnoresOtherLimitWindows(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	used := 50.0
	env.tele.recordLimits(runner.LimitReading{Provider: "claude", ObservedAt: time.Now(), Windows: []runner.LimitWindow{{Length: 15 * time.Minute, UsedPercent: &used}}})
	env.close(5 * time.Second)
	if got := env.w.Snapshot().ProviderLimits; len(got) != 0 {
		t.Errorf("limits = %+v, want none for a 15-minute window", got)
	}
}
