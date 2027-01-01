package store

import (
	"testing"
	"time"
)

func runningReview(attempt int, at time.Time) *Step {
	return &Step{StageID: "review", WorkerID: "reviewer", Attempt: attempt, Provider: "codex", StartedAt: &at, Status: StepStatusRunning}
}

func TestStepProgressStaysWithItsAttempt(t *testing.T) {
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{})
	r, err := w.Begin(RunSummary{Stage: StageReviewing, Slot: 1})
	if err != nil {
		t.Fatal(err)
	}
	r.ActiveStep = runningReview(1, time.Now().UTC())
	w.Update(r, nil)
	w.StepProgress(r.RunID, "review", 1, "commandExecution started", 1)
	waitFor(t, w, "first attempt progress", func(s *Snapshot) bool {
		return len(s.Active) == 1 && s.Active[0].ProgressNote == "commandExecution started"
	})

	first := *r.ActiveStep
	finished := time.Now().UTC()
	first.FinishedAt, first.Status = &finished, StepStatusError
	r.Steps, r.ActiveStep = []Step{first}, runningReview(2, finished)
	w.Update(r, nil)
	w.StepProgress(r.RunID, "review", 1, "late note", 1)
	r.PRURL = "https://github.com/o/r/pull/1"
	w.Update(r, nil)
	snap := waitFor(t, w, "retry", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].PRURL != "" })
	if got := snap.Active[0]; got.ProgressNote != "" || got.CurrentTurn != 0 || got.ActiveStep == nil || got.ActiveStep.Attempt != 2 {
		t.Fatalf("retry = note %q turn %d active %+v, want no progress", got.ProgressNote, got.CurrentTurn, got.ActiveStep)
	}

	w.StepProgress(r.RunID, "review", 2, "fileChange started", 1)
	waitFor(t, w, "retry progress", func(s *Snapshot) bool {
		return len(s.Active) == 1 && s.Active[0].ProgressNote == "fileChange started"
	})
	r.PRURL = "https://github.com/o/r/pull/2"
	w.Update(r, nil)
	snap = waitFor(t, w, "same attempt update", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].PRURL == r.PRURL })
	if got := snap.Active[0].ProgressNote; got != "fileChange started" {
		t.Errorf("note after an update of the same attempt = %q", got)
	}
}

func TestCodexActiveUsageIsNotCarriedOver(t *testing.T) {
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{})
	r, err := w.Begin(RunSummary{Stage: StageReviewing, Slot: 1})
	if err != nil {
		t.Fatal(err)
	}
	input, output := int64(100), int64(5)
	r.ActiveStep = runningReview(1, time.Now().UTC())
	r.ActiveStep.InputTokens, r.ActiveStep.OutputTokens = &input, &output
	r.ActiveStep.Codex = &CodexAttempt{AttemptID: "attempt-1"}
	w.Update(r, nil)
	waitFor(t, w, "interim usage", func(s *Snapshot) bool {
		return len(s.Active) == 1 && s.Active[0].ActiveStep != nil && s.Active[0].ActiveStep.InputTokens != nil
	})

	later := int64(9)
	r.ActiveStep.InputTokens, r.ActiveStep.OutputTokens = nil, &later
	w.Update(r, nil)
	snap := waitFor(t, w, "regressed usage", func(s *Snapshot) bool {
		return len(s.Active) == 1 && s.Active[0].ActiveStep != nil && *s.Active[0].ActiveStep.OutputTokens == 9
	})
	if a := snap.Active[0].ActiveStep; a.InputTokens != nil {
		t.Errorf("active input = %d, want unknown after a regression", *a.InputTokens)
	}
}
