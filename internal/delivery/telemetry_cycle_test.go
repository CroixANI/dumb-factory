package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const cycleTestPR = "https://github.com/o/r/pull/41"

func runByID(t *testing.T, runs []store.RunSummary, id string) store.RunSummary {
	t.Helper()
	for _, r := range runs {
		if r.RunID == id {
			return r
		}
	}
	t.Fatalf("no run %s in %d runs", id, len(runs))
	return store.RunSummary{}
}

func TestArchiveTraceRecordsMilestoneChangesAndCycle(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	ms := github.MilestoneInfo{Number: 4, Title: "release/4"}
	merged := env.tele.BeginArchive(ms, []string{"beta", "alpha"})
	tr := traceFrom(merged.Context(context.Background()))
	tr.archiveChanges([]string{"gamma", "alpha"})
	tr.archiveChanges(nil)
	merged.Published(github.ArchivePR{URL: cycleTestPR, Branch: github.ArchiveBranchName(4), MilestoneNumber: 4})
	merged.Finish(PRMerged, nil)

	remaining := env.tele.BeginArchive(ms, []string{"delta"})
	remaining.Finish("", errors.New("archive coder failed"))

	reused := env.tele.BeginArchive(github.MilestoneInfo{Title: "release/6"}, nil)
	reused.Published(github.ArchivePR{URL: "https://github.com/o/r/pull/42", Branch: github.ArchiveBranchName(6), MilestoneNumber: 6})
	reused.Finish(PRClosed, nil)

	runs := env.runs()
	first := runByID(t, runs, merged.tr.sum.RunID)
	if first.MilestoneNumber != 4 || !slices.Equal(first.ArchiveChanges, []string{"alpha", "gamma"}) || first.ArchiveChange != "gamma,alpha" {
		t.Errorf("archive identity = #%d %v %q, want milestone 4 with the revalidated set", first.MilestoneNumber, first.ArchiveChanges, first.ArchiveChange)
	}
	if first.CycleID == "" || first.RunSequence != 1 || first.Summary != store.SummaryArchiveMerged {
		t.Errorf("archive cycle = %q #%d summary %q", first.CycleID, first.RunSequence, first.Summary)
	}
	second := runByID(t, runs, remaining.tr.sum.RunID)
	if second.CycleID == "" || second.CycleID == first.CycleID || second.Status != store.StatusFailed {
		t.Errorf("remaining work cycle = %q (%s), want a new cycle after %q", second.CycleID, second.Status, first.CycleID)
	}
	if third := runByID(t, runs, reused.tr.sum.RunID); third.MilestoneNumber != 6 || third.CycleID == "" || len(third.ArchiveChanges) != 0 {
		t.Errorf("reused PR run = #%d %q %v, want milestone 6 from the PR and no invented changes", third.MilestoneNumber, third.CycleID, third.ArchiveChanges)
	}
}

func TestArchiveQuotaRecheckUpdatesTracedChanges(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
	coder := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		if n == 1 {
			return nil, quotaErr(time.Now().Add(30 * time.Millisecond))
		}
		return success()
	}}
	loop := archiveLoop(gate, coder, t.TempDir(), func(context.Context) (ArchiveResumePlan, error) {
		return ArchiveResumePlan{Changes: []string{"late", "a"}}, nil
	})
	tr := env.tele.BeginArchive(github.MilestoneInfo{Number: 8, Title: "release/8"}, []string{"a"})
	if _, err := loop.run(tr.Context(context.Background()), []string{"a"}); err != nil {
		t.Fatal(err)
	}
	tr.Finish("", errors.New("stopped after the coder"))
	run := runByID(t, env.runs(), tr.tr.sum.RunID)
	if !slices.Equal(run.ArchiveChanges, []string{"a", "late"}) || run.MilestoneNumber != 8 || run.CycleID == "" {
		t.Errorf("run = %v #%d %q, want the rechecked set on the same milestone cycle", run.ArchiveChanges, run.MilestoneNumber, run.CycleID)
	}
	if len(run.Steps) != 2 || run.Steps[0].OccurrenceID == "" || run.Steps[0].OccurrenceID != run.Steps[1].OccurrenceID {
		t.Errorf("archive steps = %+v, want two executions of one occurrence", run.Steps)
	}
}

func TestIssueTraceRestoresCycleAcrossRecoveryAndReopening(t *testing.T) {
	root := t.TempDir()
	env := startTeleEnvAt(t, root, 1, nil)
	issue := &github.Issue{Number: 3}
	first := env.tele.beginIssue(1, issue)
	first.published(cycleTestPR, "feat/issue-3")
	step := first.startStep(stepReview, "claude", "", 1, nil)
	first.finishStep(step, stepOutcome{status: stepStatusError})
	firstID := first.sum.RunID
	env.close(5 * time.Second)

	env = startTeleEnvAt(t, root, 1, nil)
	recovered := env.tele.beginRecovered(github.PRIssueClaim{IssueNumber: 3, PRURL: cycleTestPR, HeadRef: "feat/issue-3"})
	step = recovered.startStep(stepReview, "claude", "", 1, nil)
	recovered.finishStep(step, stepOutcome{status: "approved"})
	recovered.finishIssue(ResultMerged)
	reopened := env.tele.beginIssue(1, issue)
	reopened.finishIssue(ResultFailed)

	runs := env.runs()
	a, b, c := runByID(t, runs, firstID), runByID(t, runs, recovered.sum.RunID), runByID(t, runs, reopened.sum.RunID)
	if a.Status != store.StatusInterrupted || a.CycleID == "" || b.CycleID != a.CycleID || b.RunSequence != 2 {
		t.Errorf("recovered cycle = %q #%d after %q (%s)", b.CycleID, b.RunSequence, a.CycleID, a.Status)
	}
	if c.CycleID == "" || c.CycleID == a.CycleID || c.RunSequence != 1 {
		t.Errorf("reopened cycle = %q #%d, want a new cycle after merge", c.CycleID, c.RunSequence)
	}
	reviewA, reviewB := a.Steps[0], b.Steps[len(b.Steps)-2]
	if reviewA.StageID != stageIDReview || reviewB.StageID != stageIDReview {
		t.Fatalf("steps = %+v and %+v", a.Steps, b.Steps)
	}
	if reviewA.OccurrenceID != reviewB.OccurrenceID || !strings.HasPrefix(reviewA.OccurrenceID, a.CycleID+"/") || reviewA.ExecutionID == reviewB.ExecutionID {
		t.Errorf("review identities = %+v and %+v, want one occurrence across two executions", reviewA, reviewB)
	}
}
