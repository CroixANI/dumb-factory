package delivery

import (
	"context"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func TestTelemetryRecordsIncludedTokenCategories(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	issue := github.Issue{Number: 11}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withTrace(context.Background(), tr)
	in, out, cached, reasoning := int64(100), int64(40), int64(60), int64(15)

	if _, err := tracedReviewerRun(withRound(ctx, 1), staticReviewer{res: &runner.ReviewResult{Verdict: runner.VerdictApprove,
		Metrics: runner.Metrics{InputTokens: &in, OutputTokens: &out, CacheReadTokens: &cached, ReasoningTokens: &reasoning}}}, "codex", "p", "d"); err != nil {
		t.Fatal(err)
	}
	tr.finishIssue(ResultMerged)

	run := runForIssue(t, env.runs(), 11)
	if len(run.Steps) != 1 {
		t.Fatalf("steps = %+v", run.Steps)
	}
	st := run.Steps[0]
	if *st.InputTokens != 100 || *st.OutputTokens != 40 || st.CacheReadTokens == nil || *st.CacheReadTokens != 60 ||
		st.ReasoningTokens == nil || *st.ReasoningTokens != 15 || st.CacheWriteTokens != nil {
		t.Errorf("step = %+v, want separate included counts and unknown cache writes", st)
	}

	u := env.tele.w.Snapshot().Aggregates.Usage
	if *u.InputTokens.Total != 100 || *u.OutputTokens.Total != 40 || *u.CacheReadTokens.Total != 60 || *u.ReasoningTokens.Total != 15 {
		t.Errorf("usage = %+v, want included categories kept apart from totals", u)
	}
	if u.CacheWriteTokens.Known() || u.CacheWriteTokens.Eligible != 1 {
		t.Errorf("cache writes = %+v, want unknown on one eligible step", u.CacheWriteTokens)
	}
}
