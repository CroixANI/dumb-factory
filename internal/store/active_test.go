package store

import (
	"strings"
	"testing"
	"time"
)

func activeWhere(h *cycleHarness, id, what string, cond func(RunSummary) bool) RunSummary {
	h.t.Helper()
	var got RunSummary
	waitFor(h.t, h.w, what, func(s *Snapshot) bool {
		for _, r := range s.Active {
			if r.RunID == id && cond(r) {
				got = r
				return true
			}
		}
		return false
	})
	return got
}

func activeCycle(t *testing.T, s *Snapshot, id string) CycleOutcome {
	t.Helper()
	for _, c := range s.Tasks.Active {
		if c.CycleID == id {
			return c
		}
	}
	t.Fatalf("cycle %s missing from active tasks %+v", id, s.Tasks.Active)
	return CycleOutcome{}
}

func runningStep(stageID string, attempt, round, slot int, provider, model string, started time.Time) *Step {
	return &Step{Slot: slot, BlueprintID: BlueprintIssue, StageID: stageID, WorkerID: "reviewer", Attempt: attempt, Round: round,
		Role: stageID, Provider: provider, Model: model, StartedAt: &started, Status: StepStatusRunning}
}

func tokens(st *Step) int64 {
	if st == nil || st.InputTokens == nil {
		return -1
	}
	return *st.InputTokens
}

func TestActiveSecondRoundPublishesAtStartAndCompletesOnce(t *testing.T) {
	h := newCycleHarness(t)
	r := issueRun(7)
	r.Slot, r.IssueTitle = 1, "  Publish active "+strings.Repeat("é", MaxIssueTitleBytes)
	r = h.begin(r)
	done := func(stageID string, attempt, round int, status string, input int64) Step {
		s := identityStep(stageID, attempt, round, status)
		s.InputTokens = ptr(input)
		return s
	}
	r.Steps = []Step{
		done("implementation", 1, 0, "success", 10),
		done("review", 1, 1, StepStatusChangesRequested, 20),
		done("fix", 1, 1, "success", 30),
	}
	r.Stage = StageReviewing
	r.ActiveStep = runningStep("review", 2, 2, 1, "claude", "opus", h.clock())
	h.update(r)

	got := activeWhere(h, r.RunID, "round two published", func(s RunSummary) bool { return s.ActiveStep != nil })
	a := got.ActiveStep
	if a.Round != 2 || a.Attempt != 2 || a.Slot != 1 || a.Provider != "claude" || a.Model != "opus" || !a.Running() || !a.UsagePending() {
		t.Fatalf("active step = %+v", a)
	}
	if a.ExecutionID != r.RunID+"/review/2" || a.OccurrenceID != got.CycleID+"/review/round-2" || a.RetryCause != "" {
		t.Fatalf("active identity = %q %q %q", a.ExecutionID, a.OccurrenceID, a.RetryCause)
	}
	if got.CycleID == "" || got.BlueprintID != BlueprintIssue || got.Stage != StageReviewing || got.StartedAt.IsZero() {
		t.Fatalf("active run metadata = %+v", got)
	}
	if len(got.IssueTitle) > MaxIssueTitleBytes || !strings.HasPrefix(got.IssueTitle, "Publish active é") {
		t.Fatalf("issue title not bounded: %d bytes %q", len(got.IssueTitle), got.IssueTitle[:20])
	}
	snap := h.w.Snapshot()
	c := activeCycle(t, snap, got.CycleID)
	if c.Executions != 4 || c.Occurrences != 4 || c.Usage.Steps != 3 || *c.Usage.InputTokens.Total != 60 || c.Usage.InputTokens.Eligible != 3 {
		t.Fatalf("pending execution counted wrong: executions %d occurrences %d usage %+v", c.Executions, c.Occurrences, c.Usage)
	}

	r.ActiveStep = runningStep("review", 2, 2, 1, "claude", "opus-2", h.clock())
	r.ActiveStep.InputTokens = ptr[int64](100)
	h.update(r)
	got = activeWhere(h, r.RunID, "interim usage", func(s RunSummary) bool { return tokens(s.ActiveStep) == 100 })
	if got.ActiveStep.Model != "opus-2" || got.ActiveStep.UsagePending() || !got.ActiveStep.Running() {
		t.Fatalf("interim active step = %+v", got.ActiveStep)
	}

	r.ActiveStep = runningStep("review", 2, 2, 1, "claude", "", h.clock())
	r.ProgressNote = "reading files"
	h.update(r)
	got = activeWhere(h, r.RunID, "progress update", func(s RunSummary) bool { return s.ProgressNote == "reading files" })
	if tokens(got.ActiveStep) != 100 || got.ActiveStep.Model != "opus-2" {
		t.Fatalf("observed interim values lost: %+v", got.ActiveStep)
	}

	final := done("review", 2, 2, "approve", 250)
	final.Model = "opus-2"
	r.Steps = append(r.Steps, final)
	r.ActiveStep = nil
	h.update(r)
	got = activeWhere(h, r.RunID, "completion", func(s RunSummary) bool { return len(s.Steps) == 4 })
	if got.ActiveStep != nil || tokens(&got.Steps[3]) != 250 || got.Steps[3].ExecutionID != r.RunID+"/review/2" {
		t.Fatalf("completion = active %+v last %+v", got.ActiveStep, got.Steps[3])
	}

	r.ActiveStep = runningStep("review", 2, 2, 1, "claude", "opus-2", h.clock())
	r.ProgressNote = "stale"
	h.update(r)
	got = activeWhere(h, r.RunID, "stale active echo", func(s RunSummary) bool { return s.ProgressNote == "stale" })
	if got.ActiveStep != nil || len(got.Steps) != 4 {
		t.Fatalf("completed execution resurrected: %+v", got.ActiveStep)
	}
	c = activeCycle(t, h.w.Snapshot(), got.CycleID)
	if c.Executions != 4 || c.Usage.Steps != 4 || *c.Usage.InputTokens.Total != 310 {
		t.Fatalf("completion counted %d executions, usage %+v", c.Executions, c.Usage)
	}
}

func TestActiveStepInterruptedByRestartResumesOnAnotherSlot(t *testing.T) {
	h := newCycleHarness(t)
	first := issueRun(9)
	first.Slot = 1
	first = h.begin(first)
	first.Stage = StageCoding
	first.ActiveStep = runningStep("implementation", 1, 0, 1, "claude", "opus", h.clock())
	first.ActiveStep.InputTokens = ptr[int64](40)
	h.update(first)
	activeWhere(h, first.RunID, "first execution", func(s RunSummary) bool { return tokens(s.ActiveStep) == 40 })

	got := h.read(first.RunID)
	if got.Status != StatusInterrupted || got.ActiveStep != nil || len(got.Steps) != 1 || got.FailureCause != RetryCauseInterruption {
		t.Fatalf("recovered run = %+v", got)
	}
	st := got.Steps[0]
	if st.Status != StepStatusInterrupted || tokens(&st) != 40 || st.FinishedAt == nil || st.FinishedAt.Before(*st.StartedAt) ||
		st.ExecutionID != first.RunID+"/implementation/1" || st.Slot != 1 || st.Model != "opus" {
		t.Fatalf("interrupted execution = %+v", st)
	}

	second := issueRun(9)
	second.Slot = 2
	second = h.begin(second)
	second.Stage = StageCoding
	second.ActiveStep = runningStep("implementation", 1, 0, 2, "codex", "gpt", h.clock())
	h.update(second)
	resumed := activeWhere(h, second.RunID, "resumed execution", func(s RunSummary) bool { return s.ActiveStep != nil })
	if resumed.CycleID != got.CycleID || resumed.RunSequence != 2 || resumed.RetryCause != RetryCauseInterruption {
		t.Fatalf("resumed run cycle = %q #%d cause %q, want %q", resumed.CycleID, resumed.RunSequence, resumed.RetryCause, got.CycleID)
	}
	if resumed.ActiveStep.Slot != 2 || resumed.ActiveStep.Provider != "codex" || resumed.ActiveStep.ExecutionID != second.RunID+"/implementation/1" {
		t.Fatalf("resumed active step = %+v", resumed.ActiveStep)
	}
	c := activeCycle(t, h.w.Snapshot(), got.CycleID)
	if c.Executions != 2 || c.Runs.Interrupted != 1 || c.Runs.Running != 1 || *c.Usage.InputTokens.Total != 40 || c.Usage.InputTokens.Eligible != 1 {
		t.Fatalf("cycle after resume = executions %d runs %+v usage %+v", c.Executions, c.Runs, c.Usage)
	}
}

func TestInterruptedStartKeepsUsageUnknown(t *testing.T) {
	h := newCycleHarness(t)
	r := h.begin(issueRun(11))
	r.ActiveStep = runningStep("implementation", 1, 0, 0, "claude", "", h.clock())
	h.update(r)
	activeWhere(h, r.RunID, "started execution", func(s RunSummary) bool { return s.ActiveStep != nil })

	got := h.read(r.RunID)
	if len(got.Steps) != 1 || got.Steps[0].Status != StepStatusInterrupted || got.Steps[0].InputTokens != nil || got.Steps[0].CostUSD != nil {
		t.Fatalf("interrupted start = %+v", got.Steps)
	}
	outcomes := ReduceCycles([]RunSummary{got}, nil, h.clock())
	if len(outcomes) != 1 || outcomes[0].Usage.InputTokens.Known() || outcomes[0].Usage.InputTokens.Eligible != 1 || outcomes[0].Executions != 1 {
		t.Fatalf("interrupted start usage = %+v", outcomes)
	}
}

func TestActiveStepSurvivesOmissionAndClosesWithRun(t *testing.T) {
	h := newCycleHarness(t)
	r := h.begin(issueRun(12))
	r.ActiveStep = runningStep("implementation", 1, 0, 0, "claude", "opus", h.clock())
	r.ActiveStep.OutputTokens = ptr[int64](5)
	h.update(r)
	activeWhere(h, r.RunID, "started execution", func(s RunSummary) bool { return s.ActiveStep != nil })

	r.ActiveStep = nil
	r.PRURL = cyclePR1
	h.update(r)
	got := activeWhere(h, r.RunID, "omitted active step", func(s RunSummary) bool { return s.PRURL == cyclePR1 })
	if got.ActiveStep == nil || got.ActiveStep.ExecutionID != r.RunID+"/implementation/1" {
		t.Fatalf("unfinished execution dropped: %+v", got.ActiveStep)
	}

	h.finish(r, StatusFailed, StageFailed, "failed")
	saved := h.read(r.RunID)
	if saved.ActiveStep != nil || len(saved.Steps) != 1 || saved.Steps[0].Status != StepStatusInterrupted || saved.Steps[0].OutputTokens == nil {
		t.Fatalf("finished run kept an open execution: %+v %+v", saved.ActiveStep, saved.Steps)
	}
	if saved.FinishedAt == nil || !saved.Steps[0].FinishedAt.Equal(*saved.FinishedAt) {
		t.Fatalf("closed execution end = %v, run end %v", saved.Steps[0].FinishedAt, saved.FinishedAt)
	}
}

func TestActiveStepSnapshotsAreImmutableAndAdvanceAttempts(t *testing.T) {
	h := newCycleHarness(t)
	r := h.begin(issueRun(13))
	r.ActiveStep = runningStep("review", 1, 1, 0, "claude", "opus", h.clock())
	r.ActiveStep.InputTokens = ptr[int64](7)
	h.update(r)
	got := activeWhere(h, r.RunID, "active step", func(s RunSummary) bool { return s.ActiveStep != nil })
	*got.ActiveStep.InputTokens = 999
	got.ActiveStep.Model = "mutated"
	r.ActiveStep = nil
	r.ProgressNote = "next"
	h.update(r)
	again := activeWhere(h, r.RunID, "fresh copy", func(s RunSummary) bool { return s.ProgressNote == "next" })
	if tokens(again.ActiveStep) != 7 || again.ActiveStep.Model != "opus" {
		t.Fatalf("snapshot shared active step: %+v", again.ActiveStep)
	}
	if n := again.NextAttempt("review"); n != 2 {
		t.Fatalf("NextAttempt with active review = %d, want 2", n)
	}
}
