package store

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	reviewHeadA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	reviewHeadB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func completeReview(pr string, at int, head string, humans ...HumanReview) PRReviewObservation {
	return PRReviewObservation{
		PRURL: pr, HeadSHA: head, HumanReviews: humans, Automated: 1, Unverified: 2,
		Coverage: SourceCoverage{State: CoverageComplete, CheckedAt: relTime(at)},
	}
}

func reviewsAt(at int, prs ...PRReviewObservation) ReviewObservation {
	return ReviewObservation{Repository: "O/R", HumanLogins: []string{"Alice", "bob", "alice"}, ObservedAt: *relTime(at), PRs: prs}
}

func TestMergeReviewsKeepsLastCompleteObservationOnPartialRead(t *testing.T) {
	first := mergeReviewObservation(nil, reviewsAt(10,
		completeReview(cyclePR1+"/", 10, reviewHeadA, HumanReview{CommitID: strings.ToUpper(reviewHeadA), SubmittedAt: *relTime(5)})))
	if first.Repository != "o/r" || len(first.HumanLogins) != 2 || first.HumanLogins[0] != "alice" || first.HumanLogins[1] != "bob" {
		t.Fatalf("normalized observation = %+v", first)
	}
	partial := PRReviewObservation{PRURL: cyclePR1, Coverage: SourceCoverage{State: CoveragePartial, Reason: CoverageReasonIncomplete, CheckedAt: relTime(20)}}
	got := mergeReviewObservation(&first, reviewsAt(20, partial))
	p, ok := got.PR(cyclePR1)
	if !ok || p.PR != 1 || p.HeadSHA != reviewHeadA || p.Automated != 1 || p.Unverified != 2 {
		t.Fatalf("cached review lost: %+v, %v", p, ok)
	}
	if p.Coverage.State != CoveragePartial || p.Coverage.Reason != CoverageReasonIncomplete ||
		p.Coverage.CompleteAt == nil || !p.Coverage.CompleteAt.Equal(*relTime(10)) || !p.Coverage.CheckedAt.Equal(*relTime(20)) {
		t.Errorf("coverage = %+v", p.Coverage)
	}
	if at, ok := p.CurrentHumanReview(); !ok || !at.Equal(*relTime(5)) {
		t.Errorf("current human review = %v, %v", at, ok)
	}

	unknown := mergeReviewObservation(nil, reviewsAt(20, partial))
	if p, ok := unknown.PR(cyclePR1); !ok || len(p.HumanReviews) != 0 {
		t.Fatalf("partial first read = %+v, %v", p, ok)
	} else if _, ok := p.CurrentHumanReview(); ok {
		t.Error("a partial read without a complete observation produced a review time")
	}
}

func TestMergeReviewsKeepsEarliestSubmissionPerCommit(t *testing.T) {
	obs := mergeReviewObservation(nil, reviewsAt(10, completeReview(cyclePR1, 10, reviewHeadB,
		HumanReview{CommitID: reviewHeadA, SubmittedAt: *relTime(3)},
		HumanReview{CommitID: reviewHeadA, SubmittedAt: *relTime(1)},
		HumanReview{CommitID: reviewHeadB, SubmittedAt: *relTime(8)},
		HumanReview{CommitID: reviewHeadB, SubmittedAt: *relTime(6)},
		HumanReview{CommitID: "", SubmittedAt: *relTime(2)},
		HumanReview{CommitID: reviewHeadB})))
	p, _ := obs.PR(cyclePR1)
	if len(p.HumanReviews) != 2 {
		t.Fatalf("human reviews = %+v", p.HumanReviews)
	}
	if at, ok := p.HumanReviewAt(reviewHeadA); !ok || !at.Equal(*relTime(1)) {
		t.Errorf("old head review = %v, %v", at, ok)
	}
	if at, ok := p.CurrentHumanReview(); !ok || !at.Equal(*relTime(6)) {
		t.Errorf("current head review = %v, %v", at, ok)
	}
	if _, ok := p.HumanReviewAt(""); ok {
		t.Error("empty commit matched")
	}

	moved := mergeReviewObservation(&obs, reviewsAt(20, completeReview(cyclePR1, 20, "cccccccccccccccccccccccccccccccccccccccc",
		HumanReview{CommitID: reviewHeadA, SubmittedAt: *relTime(1)})))
	p, _ = moved.PR(cyclePR1)
	if _, ok := p.CurrentHumanReview(); ok {
		t.Error("a new head without a human submission inherited an old review")
	}
	if _, ok := p.HumanReviewAt(reviewHeadB); ok {
		t.Error("a complete read did not replace the cached submissions")
	}
}

func TestMergeReviewsDropsCacheWhenLoginsChange(t *testing.T) {
	first := mergeReviewObservation(nil, reviewsAt(10, completeReview(cyclePR1, 10, reviewHeadA,
		HumanReview{CommitID: reviewHeadA, SubmittedAt: *relTime(5)})))
	next := reviewsAt(20, completeReview(cyclePR2, 20, reviewHeadB))
	next.HumanLogins = []string{"carol"}
	got := mergeReviewObservation(&first, next)
	if _, ok := got.PR(cyclePR1); ok || len(got.PRs) != 1 || got.HumanLogins[0] != "carol" {
		t.Errorf("observation after allowlist change = %+v", got)
	}
}

func TestMergeReviewsBoundsAndValidates(t *testing.T) {
	var prs []PRReviewObservation
	for i := 1; i <= MaxReviewedPRs+5; i++ {
		prs = append(prs, completeReview("https://github.com/o/r/pull/"+strconv.Itoa(i), i, reviewHeadA))
	}
	prs = append(prs,
		completeReview("https://example.com/o/r/pull/1", 1, reviewHeadA),
		completeReview("https://github.com/o/r/issues/1", 1, reviewHeadA))
	bad := completeReview(cyclePR3, 1, reviewHeadA)
	bad.Automated, bad.Unverified = -1, -2
	prs = append(prs, bad)
	got := mergeReviewObservation(nil, reviewsAt(1, prs...))
	if len(got.PRs) != MaxReviewedPRs {
		t.Fatalf("bounded PRs = %d", len(got.PRs))
	}
	if _, ok := got.PR("https://github.com/o/r/pull/1"); ok {
		t.Error("oldest PR kept beyond the limit")
	}
	if p, ok := got.PR("https://github.com/o/r/pull/1005"); !ok || p.PR != 1005 {
		t.Errorf("newest PR = %+v, %v", p, ok)
	}
}

func TestReviewTargets(t *testing.T) {
	merged := t0.Add(2 * time.Hour)
	runs := map[string]*runState{
		"a": {sum: RunSummary{RunID: "a", Repository: "o/r", PRURL: cyclePR1 + "/"}},
		"b": {sum: RunSummary{RunID: "b", Repository: "O/R", PRURL: cyclePR1,
			Delivery: &DeliveryEvidence{Kind: DeliveryMerged, At: merged, PRURL: cyclePR1}}},
		"c": {sum: RunSummary{RunID: "c", PRURL: cyclePR2, DeliveryMilestones: []DeliveryMilestone{
			{Kind: MilestoneClosed, Time: t0, PRURL: cyclePR2},
			{Kind: MilestonePublished, Time: t0, PRURL: cyclePR3},
		}}},
		"d": {sum: RunSummary{RunID: "d", Repository: "x/y", PRURL: "https://github.com/x/y/pull/4"}},
		"e": {sum: RunSummary{RunID: "e", PRURL: "not a url"}},
	}
	got := reviewTargets(runs, "o/r")
	if len(got) != 3 {
		t.Fatalf("targets = %+v", got)
	}
	if got[0].PRURL != cyclePR1 || got[0].PR != 1 || got[0].ClosedAt == nil || !got[0].ClosedAt.Equal(merged) {
		t.Errorf("merged target = %+v", got[0])
	}
	if got[1].PRURL != cyclePR2 || got[1].ClosedAt == nil || !got[1].ClosedAt.Equal(t0) {
		t.Errorf("closed target = %+v", got[1])
	}
	if got[2].PRURL != cyclePR3 || got[2].ClosedAt != nil {
		t.Errorf("open target = %+v", got[2])
	}

	many := map[string]*runState{}
	for i := 1; i <= MaxReviewedPRs+3; i++ {
		id := strconv.Itoa(i)
		many[id] = &runState{sum: RunSummary{RunID: id, PRURL: "https://github.com/o/r/pull/" + id, UpdatedAt: t0.Add(time.Duration(i) * time.Minute)}}
	}
	bounded := reviewTargets(many, "o/r")
	if len(bounded) != MaxReviewedPRs {
		t.Fatalf("bounded targets = %d", len(bounded))
	}
	for _, tgt := range bounded {
		if tgt.PR <= 3 {
			t.Errorf("least recently active PR %d kept", tgt.PR)
		}
	}
}

func TestWriterCachesAndRestoresReviewObservations(t *testing.T) {
	s, _ := openTest(t)
	ws := &warnings{}
	w, err := NewWriter(s, Recovery{}, WriterOptions{Repository: "o/r", Now: fixedClock(), Warn: ws.add})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := w.ReviewObservation(); ok {
		t.Fatal("observation before any refresh")
	}
	if _, err := w.Begin(RunSummary{RunID: "20261218T020702Z-aaaaaaaa", Kind: KindIssue, IssueNumber: 1, PRURL: cyclePR1}); err != nil {
		t.Fatal(err)
	}
	if !w.RecordReviews(reviewsAt(10, completeReview(cyclePR1, 10, reviewHeadA,
		HumanReview{CommitID: reviewHeadA, SubmittedAt: *relTime(5)}))) {
		t.Fatal("RecordReviews rejected")
	}
	foreign := reviewsAt(11, completeReview(cyclePR2, 11, reviewHeadA))
	foreign.Repository = "other/repo"
	w.RecordReviews(foreign)
	closeWriter(t, w)
	got, ok := w.ReviewObservation()
	if !ok || len(got.PRs) != 1 || !got.ObservedAt.Equal(*relTime(10)) {
		t.Fatalf("cached observation = %+v, %v", got, ok)
	}
	if ws.matching("ignore review observations") != 1 {
		t.Errorf("warnings = %v", ws.list)
	}
	if targets := w.ReviewTargets(); len(targets) != 1 || targets[0].PRURL != cyclePR1 {
		t.Errorf("targets = %+v", targets)
	}
	got.PRs[0].HumanReviews[0].CommitID = "mutated"
	if again, _ := w.ReviewObservation(); again.PRs[0].HumanReviews[0].CommitID != reviewHeadA {
		t.Error("ReviewObservation returned shared state")
	}
	data, err := os.ReadFile(s.ReviewsPath())
	if err != nil || strings.Contains(string(data), "body") {
		t.Fatalf("reviews.json = %s, %v", data, err)
	}

	restored, err := NewWriter(s, Recovery{}, WriterOptions{Repository: "o/r", Now: fixedClock()})
	if err != nil {
		t.Fatal(err)
	}
	defer closeWriter(t, restored)
	back, ok := restored.ReviewObservation()
	if !ok || len(back.PRs) != 1 || back.HumanLogins[0] != "alice" {
		t.Fatalf("restored observation = %+v, %v", back, ok)
	}
	if at, ok := back.PRs[0].CurrentHumanReview(); !ok || !at.Equal(*relTime(5)) {
		t.Errorf("restored review time = %v, %v", at, ok)
	}
}

func TestWriterReviewCacheFailures(t *testing.T) {
	s, _ := openTest(t)
	if err := os.WriteFile(s.ReviewsPath(), []byte("{"), FilePerm); err != nil {
		t.Fatal(err)
	}
	ws := &warnings{}
	w, err := NewWriter(s, Recovery{}, WriterOptions{Now: fixedClock(), Warn: ws.add})
	if err != nil {
		t.Fatal(err)
	}
	closeWriter(t, w)
	if _, ok := w.ReviewObservation(); ok || ws.matching("review observations unreadable") != 1 {
		t.Errorf("unreadable cache: warnings %v", ws.list)
	}
	if err := os.WriteFile(s.ReviewsPath(), []byte(`{"schema_version": 2}`), FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadReviews(); err == nil || !strings.Contains(err.Error(), "unsupported schema version") {
		t.Errorf("ReadReviews future schema = %v", err)
	}

	be := newFakeBackend()
	be.failReviews = errors.New("disk full")
	fw, _ := newFakeWriter(t, be, WriterOptions{})
	fw.RecordReviews(reviewsAt(10, completeReview(cyclePR1, 10, reviewHeadA)))
	waitFor(t, fw, "storage error", func(s *Snapshot) bool { return s.Health.StorageErrors == 1 })
	if _, ok := fw.ReviewObservation(); !ok {
		t.Error("in-memory cache lost after storage failure")
	}
}
