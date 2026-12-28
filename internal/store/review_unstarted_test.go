package store

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func unstartedRecord(pr int) ReviewRecord {
	rec := baseRecord(pr)
	rec.Coverage, rec.Interim, rec.UnstartedReview = ReviewCoverageIntentsV1, true, true
	return rec
}

func unstartedComment(head string) ReviewEffect {
	return ReviewEffect{Key: "df:v1:review:" + strings.Repeat("c", 64), Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: 1, HeadSHA: head}
}

func TestUnstartedReviewShape(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*ReviewRecord)
		ok     bool
	}{
		"covered round 1 review": {func(*ReviewRecord) {}, true},
		"later round":            {func(r *ReviewRecord) { r.Round = 2 }, false},
		"verdict phase":          {func(r *ReviewRecord) { r.Phase, r.Verdict = ReviewPhaseVerdict, approval() }, false},
		"effect": {func(r *ReviewRecord) {
			r.Effects = []ReviewEffect{unstartedComment(testSHA1)}
		}, false},
		"lapsed coverage": {func(r *ReviewRecord) { r.Coverage = ReviewCoverageLapsed }, false},
		"no coverage":     {func(r *ReviewRecord) { r.Coverage = ReviewCoverageNone }, false},
		"complete":        {func(r *ReviewRecord) { r.Interim = false }, false},
		"escalation": {func(r *ReviewRecord) {
			r.Escalation = &ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: "stopped"}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, recs := openRecords(t, t.TempDir(), "o", "r")
			rec := unstartedRecord(7)
			tc.mutate(&rec)
			saved, err := recs.Save(rec)
			if tc.ok != (err == nil) || err != nil && !errors.Is(err, ErrReviewRecordInvalid) {
				t.Fatalf("save = %+v, %v; want ok %v", saved, err, tc.ok)
			}
			if !tc.ok {
				return
			}
			loaded, err := recs.Load(7)
			if err != nil || !loaded.UnstartedReview || loaded.Revision != saved.Revision {
				t.Fatalf("load = %+v, %v", loaded, err)
			}
			data, err := os.ReadFile(recordFile(recs.lock, 7))
			if err != nil || !strings.Contains(string(data), `"unstarted_review": true`) {
				t.Fatalf("stored record = %s, %v", data, err)
			}
		})
	}
}

func TestUnstartedReviewOnlyAdvancesToItsVerdict(t *testing.T) {
	advance := func(r *ReviewRecord) {
		r.Phase, r.Verdict, r.UnstartedReview = ReviewPhaseVerdict, approval(), false
		r.Effects = []ReviewEffect{unstartedComment(r.HeadSHA)}
	}
	for name, tc := range map[string]struct {
		mutate func(*ReviewRecord)
		ok     bool
	}{
		"verdict with an absent comment": {advance, true},
		"unchanged":                      {func(*ReviewRecord) {}, true},
		"cleared in the review phase":    {func(r *ReviewRecord) { r.UnstartedReview = false }, false},
		"verdict without a comment": {func(r *ReviewRecord) {
			advance(r)
			r.Effects = nil
		}, false},
		"pending comment": {func(r *ReviewRecord) {
			advance(r)
			r.Effects[0].State = ReviewEffectPending
		}, false},
		"comment of another head": {func(r *ReviewRecord) {
			advance(r)
			r.Effects[0].HeadSHA = testSHA2
		}, false},
		"another head": {func(r *ReviewRecord) {
			advance(r)
			r.HeadSHA = testSHA2
			r.Effects[0].HeadSHA = testSHA2
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, recs := openRecords(t, t.TempDir(), "o", "r")
			rec := mustSave(t, recs, unstartedRecord(7))
			tc.mutate(&rec)
			if _, err := recs.Save(rec); tc.ok != (err == nil) || err != nil && !errors.Is(err, ErrReviewRecordInvalid) {
				t.Fatalf("save = %v, want ok %v", err, tc.ok)
			}
		})
	}
	t.Run("a started review cannot become unstarted", func(t *testing.T) {
		_, recs := openRecords(t, t.TempDir(), "o", "r")
		rec := baseRecord(7)
		rec.Coverage, rec.Interim = ReviewCoverageIntentsV1, true
		rec = mustSave(t, recs, rec)
		rec.UnstartedReview = true
		if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("save = %v, want an invalid transition", err)
		}
	})
}
