package store

import (
	"encoding/json"
	"testing"
	"time"
)

func railRound(round int, head, verdict string, start, end int) ReviewRound {
	r := ReviewRound{PRURL: railPR, Round: round, HeadSHA: head, Outcome: ReviewRoundPending, Verdict: verdict, StartedAt: railAt(start), UpdatedAt: railAt(end),
		Review: ReviewRoundExecutions{Executions: 1, Measured: 1, DurationMS: 1000, CostUSD: ptr(0.5)}}
	switch verdict {
	case ReviewVerdictApprove:
		r.Outcome = ReviewRoundApproved
	case ReviewVerdictRequestChanges:
		r.Outcome, r.Findings = ReviewRoundChangesRequested, 1
	}
	if verdict != "" {
		r.VerdictAt = ptr(railAt(end))
	}
	return r
}

func railResumeRun(id string, seq, minute int, rounds ...ReviewRound) RunSummary {
	r := railIssueRun(id, seq)
	r.Kind, r.PRURL, r.StartedAt, r.ReviewRounds = KindResume, railPR, railAt(minute), rounds
	railFinish(&r, StatusInterrupted, minute+9)
	return r
}

func railInterruptedRun(rounds ...ReviewRound) RunSummary {
	r := railIssueRun("run-1", 1)
	r.PRURL, r.ReviewRounds = railPR, rounds
	railFinish(&r, StatusInterrupted, 9)
	return r
}

func TestResumedRunsContinueTheSameReviewRound(t *testing.T) {
	c := reduceOne(t,
		railInterruptedRun(railRound(1, railHead, "", 1, 5)),
		railResumeRun("run-2", 2, 10, railRound(1, railHead, "", 11, 12)),
		railResumeRun("run-3", 3, 20, railRound(1, railHead, ReviewVerdictApprove, 21, 25)),
	)
	if len(c.ReviewRounds) != 1 {
		t.Fatalf("rounds = %+v", c.ReviewRounds)
	}
	got := c.ReviewRounds[0]
	if got.RunID != "run-1" || got.Outcome != ReviewRoundApproved || !got.StartedAt.Equal(railAt(1)) || got.VerdictAt == nil || !got.VerdictAt.Equal(railAt(25)) {
		t.Errorf("round = %+v", got)
	}
	if got.Review.Executions != 3 || got.Review.Measured != 3 || got.Review.DurationMS != 3000 || got.Review.CostUSD == nil || *got.Review.CostUSD != 1.5 {
		t.Errorf("executions = %+v", got.Review)
	}
	if groups := GroupReviewRounds(c); groups.Total != 1 || groups.FirstVerdict != ReviewVerdictApprove {
		t.Errorf("groups = %+v", groups)
	}
}

func TestResumeOfACarriedVerdictKeepsItsTimeAndCount(t *testing.T) {
	carried := railRound(1, railHead, ReviewVerdictRequestChanges, 11, 12)
	carried.VerdictAt, carried.Review, carried.FixSHA = nil, ReviewRoundExecutions{}, railNext
	c := reduceOne(t,
		railInterruptedRun(railRound(1, railHead, ReviewVerdictRequestChanges, 1, 5)),
		railResumeRun("run-2", 2, 10, carried, railRound(2, railNext, ReviewVerdictApprove, 13, 15)),
	)
	if len(c.ReviewRounds) != 2 || GroupReviewRounds(c).Total != 2 || c.Steps.ChangeRequests != 1 {
		t.Fatalf("change requests = %d, rounds = %+v", c.Steps.ChangeRequests, c.ReviewRounds)
	}
	first, second := c.ReviewRounds[0], c.ReviewRounds[1]
	if first.VerdictAt == nil || !first.VerdictAt.Equal(railAt(5)) || first.FixSHA != railNext || first.Review.Executions != 1 {
		t.Errorf("first round = %+v", first)
	}
	if second.RunID != "run-2" || second.Outcome != ReviewRoundApproved || second.HeadSHA != railNext {
		t.Errorf("second round = %+v", second)
	}
}

func TestResumeOnANewHeadOpensAnotherRecord(t *testing.T) {
	c := reduceOne(t,
		railInterruptedRun(railRound(1, railHead, ReviewVerdictRequestChanges, 1, 5)),
		railResumeRun("run-2", 2, 10, railRound(1, railNext, ReviewVerdictApprove, 11, 15)),
	)
	if len(c.ReviewRounds) != 2 || c.ReviewRounds[0].Outcome != ReviewRoundChangesRequested || c.ReviewRounds[1].Outcome != ReviewRoundApproved {
		t.Fatalf("rounds = %+v", c.ReviewRounds)
	}
}

func TestMergedRoundsDoNotChangeTheRuns(t *testing.T) {
	runs := []RunSummary{
		railInterruptedRun(railRound(1, railHead, "", 1, 5)),
		railResumeRun("run-2", 2, 10, railRound(1, railHead, ReviewVerdictApprove, 11, 15)),
	}
	for i := 0; i < 2; i++ {
		c := reduceOne(t, runs...)
		*c.ReviewRounds[0].Review.CostUSD, *c.ReviewRounds[0].VerdictAt = 9, time.Time{}
	}
	if first, second := runs[0].ReviewRounds[0], runs[1].ReviewRounds[0]; *first.Review.CostUSD != 0.5 || first.Verdict != "" ||
		*second.Review.CostUSD != 0.5 || !second.VerdictAt.Equal(railAt(15)) {
		t.Errorf("runs changed: %+v, %+v", first, second)
	}
}

func TestChangeRequestsOfRunsWithoutRecordsStayCounted(t *testing.T) {
	old := railInterruptedRun()
	old.Steps = []Step{railStep(reviewStageID, 1, 1, 2, 5, StepStatusChangesRequested)}
	approval := railRound(2, railNext, ReviewVerdictApprove, 11, 15)
	if c := reduceOne(t, old, railResumeRun("run-2", 2, 10, approval)); c.Steps.ChangeRequests != 1 {
		t.Errorf("change requests of the unrecorded round = %d", c.Steps.ChangeRequests)
	}
	carried := railRound(1, railHead, ReviewVerdictRequestChanges, 10, 11)
	if c := reduceOne(t, old, railResumeRun("run-2", 2, 10, carried, approval)); c.Steps.ChangeRequests != 1 {
		t.Errorf("change requests of the carried round = %d", c.Steps.ChangeRequests)
	}
	discarded := railResumeRun("run-2", 2, 10, railRound(1, railHead, "", 10, 11))
	discarded.Steps = []Step{railStep(reviewStageID, 1, 1, 11, 15, StepStatusChangesRequested)}
	if c := reduceOne(t, railInterruptedRun(), discarded); c.Steps.ChangeRequests != 0 {
		t.Errorf("change requests of the discarded review = %d", c.Steps.ChangeRequests)
	}
}

func TestFirstVerdictIsUnknownWhenRecordsStartAtALaterRound(t *testing.T) {
	c := reduceOne(t, railInterruptedRun(), railResumeRun("run-2", 2, 10, railRound(2, railNext, ReviewVerdictApprove, 11, 15)))
	if groups := GroupReviewRounds(c); groups.Total != 1 || groups.FirstVerdict != "" {
		t.Errorf("groups = %+v", groups)
	}
}

func TestResumedRunOfAnOlderVersionStaysReadable(t *testing.T) {
	var old RunSummary
	if err := json.Unmarshal([]byte(resumedLegacySummaryJSON), &old); err != nil {
		t.Fatal(err)
	}
	if old.Kind != KindResume || old.ReviewRounds != nil {
		t.Fatalf("run = %+v", old)
	}
	c := reduceOne(t, railInterruptedRun(railRound(1, railHead, "", 1, 5)), old)
	groups := GroupReviewRounds(c)
	if len(c.ReviewRounds) != 1 || c.ReviewRounds[0].Outcome != ReviewRoundPending || c.ReviewRounds[0].VerdictAt != nil || groups.Total != 1 || groups.FirstVerdict != "" {
		t.Errorf("rounds = %+v, groups = %+v", c.ReviewRounds, groups)
	}
}
