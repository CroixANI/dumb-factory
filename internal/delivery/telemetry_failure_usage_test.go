package delivery

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

func TestTelemetryKeepsUsageOfFailedAgentRuns(t *testing.T) {
	requireProcessTier(t)
	rejected := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}`, time.Now().Add(time.Hour).Unix())
	for _, tc := range []struct {
		name, output, status string
		reported             bool
	}{
		{"quota", rejected + "\n" + limitEnvelope, stepStatusQuota, true},
		{"nothing reported", `{"type":"system","subtype":"init","session_id":"s1"}` + "\n", stepStatusError, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			binary := testcmd.Install(t, filepath.Join(dir, "claude"), "failed-agent", tc.output)
			logs := filepath.Join(dir, "logs")
			env := startTeleEnv(t, 1, nil)
			issue := github.Issue{Number: 12}
			tr := env.tele.beginIssue(1, &issue)
			ctx := withTrace(context.Background(), tr)

			coder := &runner.SubprocessCoder{Provider: "claude", Binary: binary, LogDir: logs, Logger: discardLogger(), SuppressStderr: true}
			if res, err := tracedCoderRun(ctx, coder, roleImplementation, "claude", "p", dir); err == nil || res == nil || res.Status == "success" {
				t.Fatalf("coder result = %+v, error = %v", res, err)
			}
			reviewer := &runner.SubprocessReviewer{Provider: "claude", Binary: binary, LogDir: logs, Logger: discardLogger(), SuppressStderr: true}
			if res, err := tracedReviewerRun(withRound(ctx, 1), reviewer, "claude", "p", dir); err == nil || res == nil || res.ValidateVerdict() == nil {
				t.Fatalf("reviewer result = %+v, error = %v", res, err)
			}
			tr.finishIssue(ResultFailed)

			run := runForIssue(t, env.runs(), 12)
			if len(run.Steps) != 2 {
				t.Fatalf("steps = %+v", run.Steps)
			}
			for _, s := range run.Steps {
				if s.Status != tc.status || s.LogFile == "" {
					t.Errorf("step %s lost its log %q", stepSummary(s), s.LogFile)
				}
				if !tc.reported {
					if s.CostUSD != nil || s.NumTurns != nil || s.InputTokens != nil || s.OutputTokens != nil ||
						s.CacheReadTokens != nil || s.CacheWriteTokens != nil || s.ReasoningTokens != nil {
						t.Errorf("step %s = %+v, want unknown metrics", stepSummary(s), s)
					}
					continue
				}
				if s.CostUSD == nil || *s.CostUSD != 0.25 || s.NumTurns == nil || *s.NumTurns != 1 ||
					s.InputTokens == nil || *s.InputTokens != 40 || s.OutputTokens == nil || *s.OutputTokens != 6 {
					t.Errorf("step %s kept cost %v, turns %v, tokens %v/%v", stepSummary(s), s.CostUSD, s.NumTurns, s.InputTokens, s.OutputTokens)
				}
			}
			cost := env.tele.w.Snapshot().Aggregates.Usage.CostUSD
			if tc.reported != cost.Known() || tc.reported && *cost.Total != 0.5 {
				t.Errorf("cost = %+v", cost)
			}
		})
	}
}
