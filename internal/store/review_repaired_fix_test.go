package store

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func repairedFixRecords() (push, review ReviewRecord) {
	base, tip := strings.Repeat("c", 40), strings.Repeat("d", 40)
	push = baseRecord(116)
	push.Phase, push.Verdict, push.FixSHA = ReviewPhasePush, requestChanges(), testSHA2
	push.Coverage = ReviewCoverageIntentsV1
	push.Effects = []ReviewEffect{
		{Key: "repair:" + base + ":" + testSHA1, Kind: ReviewEffectPush, State: ReviewEffectConfirmed,
			Round: 1, HeadSHA: base, Target: testSHA1},
		{Key: "review", Kind: ReviewEffectComment, State: ReviewEffectConfirmed,
			Round: 1, HeadSHA: testSHA1, CommentID: "IC_1"},
		{Key: "push:" + testSHA1 + ":" + testSHA2, Kind: ReviewEffectPush, State: ReviewEffectConfirmed,
			Round: 1, HeadSHA: testSHA1, Target: testSHA2},
		{Key: "repair:" + testSHA2 + ":" + tip, Kind: ReviewEffectPush, State: ReviewEffectPending,
			Round: 1, HeadSHA: testSHA2, Target: tip},
	}

	review = baseRecord(push.PR)
	review.Round, review.HeadSHA, review.Coverage = 2, tip, push.Coverage
	effects := slices.Clone(push.Effects)
	effects[len(effects)-1].State = ReviewEffectConfirmed
	review.PreviousRepairedFix = &ReviewPreviousRepairedFix{
		ReviewedSHA: push.HeadSHA, FixSHA: push.FixSHA,
		ReviewBodySHA256: strings.Repeat("a", 64), Effects: effects,
	}
	return push, review
}

func TestReviewPreviousRepairedFixTransition(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	push, review := repairedFixRecords()
	if _, err := records.Save(review); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("create with carried proof = %v, want invalid record", err)
	}
	if _, err := records.Load(review.PR); !errors.Is(err, ErrReviewRecordMissing) {
		t.Fatalf("refused creation left a record: %v", err)
	}
	push = mustSave(t, records, push)
	review.Revision = push.Revision
	refuse := func(t *testing.T, before, candidate ReviewRecord) {
		t.Helper()
		if _, err := records.Save(candidate); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("Save = %v, want invalid record", err)
		}
		if got, err := records.Load(before.PR); err != nil || !reflect.DeepEqual(got, before) {
			t.Fatalf("refused save left %+v, %v, want %+v", got, err, before)
		}
	}
	for name, change := range map[string]func(*ReviewRecord){
		"skip a round": func(r *ReviewRecord) {
			r.Round++
			for i := range r.PreviousRepairedFix.Effects {
				r.PreviousRepairedFix.Effects[i].Round++
			}
		},
		"replace a prior comment": func(r *ReviewRecord) { r.PreviousRepairedFix.Effects[1].CommentID = "IC_other" },
		"drop a prior repair":     func(r *ReviewRecord) { r.PreviousRepairedFix.Effects = r.PreviousRepairedFix.Effects[1:] },
		"start with a verdict":    func(r *ReviewRecord) { r.Phase, r.Verdict = ReviewPhaseVerdict, approval() },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := cloneReviewRecord(review)
			change(&candidate)
			refuse(t, push, candidate)
		})
	}

	saved := mustSave(t, records, review)
	review.PreviousRepairedFix.ReviewBodySHA256 = strings.Repeat("b", 64)
	review.PreviousRepairedFix.Effects[1].CommentID = "IC_mutated_input"
	if saved.PreviousRepairedFix.ReviewBodySHA256 != strings.Repeat("a", 64) ||
		saved.PreviousRepairedFix.Effects[1].CommentID != "IC_1" {
		t.Fatalf("Save aliases its input proof: %+v", saved.PreviousRepairedFix)
	}

	for name, change := range map[string]func(*ReviewRecord){
		"discard proof":  func(r *ReviewRecord) { r.PreviousRepairedFix = nil },
		"replace digest": func(r *ReviewRecord) { r.PreviousRepairedFix.ReviewBodySHA256 = strings.Repeat("b", 64) },
		"reorder effects": func(r *ReviewRecord) {
			e := r.PreviousRepairedFix.Effects
			e[0], e[1] = e[1], e[0]
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := cloneReviewRecord(saved)
			change(&candidate)
			refuse(t, saved, candidate)
		})
	}
	verdict := cloneReviewRecord(saved)
	verdict.Phase, verdict.Verdict = ReviewPhaseVerdict, approval()
	verdict = mustSave(t, records, verdict)
	if got, err := records.Load(verdict.PR); err != nil || !reflect.DeepEqual(got, verdict) ||
		!reflect.DeepEqual(got.PreviousRepairedFix, saved.PreviousRepairedFix) {
		t.Fatalf("Load = %+v, %v, want next verdict with the original proof", got, err)
	}
}

func TestReviewPreviousRepairedFixRejectsMalformedProof(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	push, review := repairedFixRecords()
	review.Revision = mustSave(t, records, push).Revision
	review = mustSave(t, records, review)
	for name, change := range map[string]func(*ReviewRecord){
		"no prior round": func(r *ReviewRecord) {
			r.Round = 1
			for i := range r.PreviousRepairedFix.Effects {
				r.PreviousRepairedFix.Effects[i].Round = 0
			}
		},
		"effect from current round": func(r *ReviewRecord) { r.PreviousRepairedFix.Effects[0].Round = r.Round },
		"bound hold": func(r *ReviewRecord) {
			r.ResumeHandoff = &ReviewResumeHandoff{
				EscalationCommentID: "IC_2", LabelEventID: "LE_1",
				LandedFix: &ReviewResumeLandedFix{
					ReviewedSHA: testSHA1, FixSHA: r.HeadSHA, ReviewCommentID: "IC_1",
					ReviewBodySHA256: strings.Repeat("a", 64), EscalationReason: "fix failed",
				},
			}
		},
		"escalation": func(r *ReviewRecord) {
			r.Escalation = &ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: "review failed"}
		},
		"pending repair": func(r *ReviewRecord) { r.PreviousRepairedFix.Effects[3].State = ReviewEffectPending },
		"fix instead of final repair": func(r *ReviewRecord) {
			r.HeadSHA = r.PreviousRepairedFix.FixSHA
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := cloneReviewRecord(review)
			change(&candidate)
			if err := validateReviewRecord(candidate, records.Repository()); err == nil {
				t.Fatal("malformed proof passed record validation")
			}
		})
	}
}
