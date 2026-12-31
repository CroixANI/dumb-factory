package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const (
	roundHeadA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	roundHeadB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	roundPR    = "https://github.com/o/r/pull/9"
)

func roundRecord(verdict string, findings ...ReviewFinding) ReviewRecord {
	rec := ReviewRecord{Repository: "o/r", PR: 9, HeadSHA: roundHeadA, Round: 1, MaxRounds: 3, Phase: ReviewPhaseVerdict}
	if verdict != "" {
		rec.Verdict = &ReviewVerdict{Verdict: verdict, Provider: "codex", Model: "gpt-5", Summary: "private summary", Findings: findings}
	}
	return rec
}

func confirmedPush(head, fix string) ReviewEffect {
	return ReviewEffect{Key: "push:" + head + ":" + fix, Kind: ReviewEffectPush, State: ReviewEffectConfirmed, Round: 1, HeadSHA: head, Target: fix}
}

func TestProjectReviewRoundCountsSeveritiesAndFilesWithoutContent(t *testing.T) {
	rec := roundRecord(ReviewVerdictRequestChanges,
		ReviewFinding{File: "pkg/a.go", Line: 1, Severity: "blocker", Comment: "private one"},
		ReviewFinding{File: "./pkg/a.go", Line: 2, Severity: "Critical", Comment: "private two"},
		ReviewFinding{File: "pkg\\b.go", Line: 3, Severity: "major", Comment: "private three"},
		ReviewFinding{File: "pkg/b.go", Line: 4, Severity: "minor", Comment: "private four"},
		ReviewFinding{Severity: "suggestion", Comment: "private general"},
		ReviewFinding{File: "c.go", Severity: "urgent", Comment: "private five"},
		ReviewFinding{File: "c.go", Severity: " Nit ", Comment: "private six"},
	)
	rec.Verdict.Provider = "codex\x07"
	got, ok := ProjectReviewRound(rec, "")
	if !ok {
		t.Fatal("projection refused a valid record")
	}
	want := ReviewSeverities{Blocker: 1, Critical: 1, Major: 1, Minor: 1, Suggestion: 2, Other: 1}
	if got.Findings != 7 || got.Files != 3 || got.Severities != want {
		t.Errorf("totals: findings %d files %d severities %+v", got.Findings, got.Files, got.Severities)
	}
	if got.Outcome != ReviewRoundChangesRequested || got.Verdict != ReviewVerdictRequestChanges || got.Provider != "codex" ||
		got.Model != "gpt-5" || got.PRURL != roundPR || got.HeadSHA != roundHeadA || got.MaxRounds != 3 {
		t.Errorf("projection = %+v", got)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private", "a.go", "b.go", "c.go", "urgent"} {
		if strings.Contains(string(data), private) {
			t.Errorf("projection leaks %q: %s", private, data)
		}
	}
}

func TestProjectReviewRoundLinks(t *testing.T) {
	cases := []struct {
		name              string
		edit              func(*ReviewRecord)
		reviewURL         string
		wantFix, wantLink string
		wantPR            string
	}{
		{name: "confirmed fix and review comment", reviewURL: roundPR + "#issuecomment-42",
			edit: func(r *ReviewRecord) {
				r.Phase, r.FixSHA, r.Effects = ReviewPhasePush, roundHeadB, []ReviewEffect{confirmedPush(roundHeadA, roundHeadB)}
			},
			wantFix: roundHeadB, wantLink: roundPR + "#issuecomment-42", wantPR: roundPR},
		{name: "pending push", edit: func(r *ReviewRecord) {
			push := confirmedPush(roundHeadA, roundHeadB)
			push.State = ReviewEffectPending
			r.Phase, r.FixSHA, r.Effects = ReviewPhasePush, roundHeadB, []ReviewEffect{push}
		}, wantPR: roundPR},
		{name: "confirmed push for another head", edit: func(r *ReviewRecord) {
			r.Phase, r.FixSHA, r.Effects = ReviewPhasePush, roundHeadB, []ReviewEffect{confirmedPush(roundHeadB, roundHeadA)}
		}, wantPR: roundPR},
		{name: "mixed case link", reviewURL: "https://github.com/O/R/pull/9#issuecomment-7",
			wantLink: roundPR + "#issuecomment-7", wantPR: roundPR},
		{name: "another pull request", reviewURL: "https://github.com/o/r/pull/90#issuecomment-7", wantPR: roundPR},
		{name: "node identifier", reviewURL: roundPR + "#issuecomment-IC_kwDO", wantPR: roundPR},
		{name: "query suffix", reviewURL: roundPR + "#issuecomment-7?x=1", wantPR: roundPR},
		{name: "another host", reviewURL: "https://example.com/o/r/pull/9#issuecomment-7", wantPR: roundPR},
		{name: "invalid repository", reviewURL: "https://github.com/o/r/pull/9#issuecomment-7",
			edit: func(r *ReviewRecord) {
				r.Repository = "not a repository"
				r.FixSHA, r.Effects = roundHeadB, []ReviewEffect{confirmedPush(roundHeadA, roundHeadB)}
			},
			wantFix: roundHeadB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := roundRecord(ReviewVerdictRequestChanges)
			if tc.edit != nil {
				tc.edit(&rec)
			}
			got, ok := ProjectReviewRound(rec, tc.reviewURL)
			if !ok {
				t.Fatal("projection refused the record")
			}
			wantFixURL := ""
			if tc.wantFix != "" && tc.wantPR != "" {
				wantFixURL = tc.wantPR + "/commits/" + tc.wantFix
			}
			if got.PRURL != tc.wantPR || got.FixSHA != tc.wantFix || got.FixURL != wantFixURL || got.ReviewURL != tc.wantLink {
				t.Errorf("links: pr %q fix %q %q review %q", got.PRURL, got.FixSHA, got.FixURL, got.ReviewURL)
			}
		})
	}
}

func TestProjectReviewRoundOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		verdict string
		esc     ReviewEscalationKind
		want    string
	}{
		{"waiting for the reviewer", "", "", ReviewRoundPending},
		{"approval", ReviewVerdictApprove, "", ReviewRoundApproved},
		{"requested changes", ReviewVerdictRequestChanges, "", ReviewRoundChangesRequested},
		{"rounds exhausted", ReviewVerdictRequestChanges, ReviewEscalationHandoff, ReviewRoundChangesRequested},
		{"reviewer failure", "", ReviewEscalationTechnical, ReviewRoundFailed},
		{"head moved before a verdict", "", ReviewEscalationHandoff, ReviewRoundStopped},
		{"unknown verdict", "maybe", "", ReviewRoundPending},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := roundRecord(tc.verdict)
			if tc.esc != "" {
				rec.Escalation = &ReviewEscalation{Kind: tc.esc, Reason: "private reason"}
			}
			got, ok := ProjectReviewRound(rec, "")
			if !ok || got.Outcome != tc.want || got.Escalation != tc.esc {
				t.Errorf("outcome = %q escalation %q, want %q %q", got.Outcome, got.Escalation, tc.want, tc.esc)
			}
			if tc.verdict == "maybe" && (got.Verdict != "" || got.Provider != "") {
				t.Errorf("unknown verdict kept: %+v", got)
			}
		})
	}
	for _, rec := range []ReviewRecord{{Repository: "o/r", PR: 9, HeadSHA: roundHeadA}, {Repository: "o/r", PR: 9, Round: 1, HeadSHA: "abc"}} {
		if _, ok := ProjectReviewRound(rec, ""); ok {
			t.Errorf("projection accepted %+v", rec)
		}
	}
}

func TestRecordReviewRoundKeepsObservationsMonotonic(t *testing.T) {
	var r RunSummary
	at := t0
	observe := func(rec ReviewRecord) (ReviewRound, bool) {
		at = at.Add(time.Minute)
		o, ok := ProjectReviewRound(rec, "")
		if !ok {
			t.Fatal("projection refused the record")
		}
		o.UpdatedAt = at
		return r.RecordReviewRound(o)
	}
	start := roundRecord("")
	start.Phase = ReviewPhaseReview
	if _, ok := observe(start); !ok {
		t.Fatal("round start not recorded")
	}
	if _, ok := observe(start); ok {
		t.Error("an unchanged observation was recorded again")
	}
	verdict := roundRecord(ReviewVerdictRequestChanges, ReviewFinding{File: "a.go", Severity: "major", Comment: "x"})
	if _, ok := observe(verdict); !ok {
		t.Fatal("verdict not recorded")
	}
	fix := roundRecord(ReviewVerdictRequestChanges, ReviewFinding{File: "a.go", Severity: "major", Comment: "x"})
	fix.Phase, fix.FixSHA, fix.Effects = ReviewPhasePush, roundHeadB, []ReviewEffect{confirmedPush(roundHeadA, roundHeadB)}
	if _, ok := observe(fix); !ok {
		t.Fatal("fix not recorded")
	}
	lapsed := roundRecord("")
	got, ok := observe(lapsed)
	if ok {
		t.Errorf("an observation without new evidence changed the round: %+v", got)
	}
	if len(r.ReviewRounds) != 1 {
		t.Fatalf("rounds = %+v", r.ReviewRounds)
	}
	rr := r.ReviewRounds[0]
	if !rr.StartedAt.Equal(t0.Add(time.Minute)) || rr.VerdictAt == nil || !rr.VerdictAt.Equal(t0.Add(3*time.Minute)) ||
		!rr.UpdatedAt.Equal(t0.Add(4*time.Minute)) {
		t.Errorf("timing = start %v verdict %v updated %v", rr.StartedAt, rr.VerdictAt, rr.UpdatedAt)
	}
	if rr.Outcome != ReviewRoundChangesRequested || rr.Findings != 1 || rr.FixSHA != roundHeadB || rr.FixURL == "" {
		t.Errorf("round = %+v", rr)
	}

	next := roundRecord(ReviewVerdictApprove)
	next.HeadSHA = roundHeadB
	if _, ok := observe(next); !ok || len(r.ReviewRounds) != 2 || r.ReviewRounds[1].HeadSHA != roundHeadB {
		t.Fatalf("a changed head did not open a separate round: %+v", r.ReviewRounds)
	}
	if r.ReviewRounds[0].Outcome == ReviewRoundApproved {
		t.Error("approval carried across heads")
	}
	if _, ok := r.RecordReviewRound(ReviewRound{Round: 1, HeadSHA: roundHeadA}); ok {
		t.Error("an observation without a time was recorded")
	}
}

func TestRecordReviewRoundIsBounded(t *testing.T) {
	var r RunSummary
	for i := 0; i < MaxReviewRoundSummaries+5; i++ {
		r.RecordReviewRound(ReviewRound{PRURL: roundPR, Round: i + 1, HeadSHA: roundHeadA, UpdatedAt: t0.Add(time.Duration(i) * time.Second)})
	}
	if len(r.ReviewRounds) != MaxReviewRoundSummaries || r.ReviewRounds[0].Round != 6 {
		t.Errorf("kept %d rounds starting at %d", len(r.ReviewRounds), r.ReviewRounds[0].Round)
	}
}

func TestWriterReconcilesRoundExecutionsAcrossChangedHeads(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	r, err := w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 7, Slot: 1, BlueprintID: BlueprintIssue, Stage: StageReviewing, PRURL: roundPR})
	if err != nil {
		t.Fatal(err)
	}
	at := func(m int) *time.Time {
		v := t0.Add(time.Duration(m) * time.Minute)
		return &v
	}
	r.RecordReviewRound(ReviewRound{PRURL: roundPR, Round: 1, HeadSHA: roundHeadA, Verdict: ReviewVerdictApprove, UpdatedAt: *at(0)})
	r.RecordReviewRound(ReviewRound{PRURL: roundPR, Round: 1, HeadSHA: roundHeadB, UpdatedAt: *at(10)})
	r.Steps = []Step{
		{StageID: reviewStageID, Attempt: 1, Round: 1, StartedAt: at(1), DurationMS: 1000, Status: ReviewVerdictApprove, CostUSD: ptr(0.5)},
		{StageID: conflictStageForTest, Attempt: 1, StartedAt: at(5), Status: "success"},
		{StageID: reviewStageID, Attempt: 2, Round: 1, StartedAt: at(11), DurationMS: 2000, Status: StepStatusQuota, InputTokens: ptr(int64(40))},
		{StageID: reviewStageID, Attempt: 3, Round: 1, StartedAt: at(12), DurationMS: 3000, Status: StepStatusError},
		{StageID: reviewStageID, Attempt: 4, Round: 2, StartedAt: at(13), Status: ReviewVerdictApprove},
	}
	r.ActiveStep = &Step{StageID: reviewStageID, Attempt: 5, Round: 1, StartedAt: at(14), Status: StepStatusRunning}
	if !w.Update(r, nil) {
		t.Fatal("Update dropped")
	}
	snap := waitFor(t, w, "reconciled rounds", func(s *Snapshot) bool {
		return len(s.Active) == 1 && len(s.Active[0].ReviewRounds) == 2 && s.Active[0].ReviewRounds[1].Review.Executions > 0
	})
	rounds := snap.Active[0].ReviewRounds
	first, second := rounds[0].Review, rounds[1].Review
	if first.Executions != 1 || first.Measured != 1 || first.CostUSD == nil || *first.CostUSD != 0.5 || first.DurationMS != 1000 {
		t.Errorf("first head executions = %+v", first)
	}
	if second.Executions != 3 || second.Running != 1 || second.Failed != 1 || second.Measured != 1 || second.CostUSD != nil ||
		second.InputTokens == nil || *second.InputTokens != 40 || second.DurationMS != 5000 {
		t.Errorf("second head executions = %+v", second)
	}
	if rounds[0].Outcome != ReviewRoundApproved || rounds[1].Outcome != ReviewRoundPending {
		t.Errorf("outcomes = %q, %q", rounds[0].Outcome, rounds[1].Outcome)
	}

	*snap.Active[0].ReviewRounds[0].Review.CostUSD = 99
	snap.Active[0].ReviewRounds[0].Findings = 99
	r.ReviewRounds[0].Findings = 42
	w.Progress(r.RunID, "next", 1)
	next := waitFor(t, w, "progress", func(s *Snapshot) bool { return s != snap && len(s.Active) == 1 && s.Active[0].CurrentTurn == 1 })
	if got := next.Active[0].ReviewRounds[0]; *got.Review.CostUSD != 0.5 || got.Findings != 0 {
		t.Errorf("snapshot shares round state: %+v", got)
	}
	if got, _ := be.summary(r.RunID); len(got.ReviewRounds) != 2 || got.ReviewRounds[0].Findings != 0 {
		t.Errorf("stored rounds = %+v", got.ReviewRounds)
	}
}

const conflictStageForTest = "conflict_repair"

func TestProjectReviewRoundReportsASuggestionHandoffAsAnEscalation(t *testing.T) {
	rec := roundRecord(ReviewVerdictRequestChanges, ReviewFinding{File: "a.go", Severity: "suggestion", Comment: "x"})
	rec.SuggestionHandoff = &ReviewSuggestionHandoff{}
	got, ok := ProjectReviewRound(rec, "")
	if !ok || got.Escalation != ReviewEscalationHandoff || got.Outcome != ReviewRoundChangesRequested {
		t.Errorf("round = %+v", got)
	}
}

func TestRecordReviewRoundLeavesTheTimeOfACarriedVerdictUnknown(t *testing.T) {
	verdict := func(minute int) ReviewRound {
		return ReviewRound{PRURL: roundPR, Round: 1, HeadSHA: roundHeadA, Outcome: ReviewRoundApproved, Verdict: ReviewVerdictApprove, UpdatedAt: t0.Add(time.Duration(minute) * time.Minute)}
	}
	carried := RunSummary{Kind: KindResume}
	carried.RecordReviewRound(verdict(1))
	linked := verdict(2)
	linked.ReviewURL = roundPR + "#issuecomment-1"
	if got, ok := carried.RecordReviewRound(linked); !ok || got.VerdictAt != nil || got.ReviewURL == "" {
		t.Errorf("carried verdict = %+v", got)
	}
	reached := RunSummary{Kind: KindResume}
	pending := verdict(1)
	pending.Outcome, pending.Verdict = ReviewRoundPending, ""
	reached.RecordReviewRound(pending)
	if got, ok := reached.RecordReviewRound(verdict(2)); !ok || got.VerdictAt == nil || !got.VerdictAt.Equal(t0.Add(2*time.Minute)) {
		t.Errorf("reached verdict = %+v", got)
	}
}
