package store

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestBoundRepairedReviewerStopIsImmutable(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	push, _ := repairedFixRecords()
	rec := baseRecord(push.PR)
	rec.Coverage = push.Coverage
	rec.Escalation = &ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: "the reviewer failed"}
	rec.Effects = append(slices.Clone(push.Effects[:1]), repairedStopEffects(rec)...)
	rec = mustSave(t, records, rec)
	rec.ResumeHandoff = &ReviewResumeHandoff{EscalationCommentID: "IC_stop", LabelEventID: "LE_stop"}
	rec = mustSave(t, records, rec)

	for name, edit := range map[string]func(*ReviewRecord){
		"replace label event": func(r *ReviewRecord) { r.ResumeHandoff.LabelEventID = "LE_other" },
		"unset binding":       func(r *ReviewRecord) { r.ResumeHandoff = nil },
		"move past head":      func(r *ReviewRecord) { r.HeadSHA = testSHA2 },
		"drop repair":         func(r *ReviewRecord) { r.Effects = r.Effects[1:] },
		"unsettled repair":    func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectPending },
		"reorder stop":        func(r *ReviewRecord) { r.Effects[1], r.Effects[2] = r.Effects[2], r.Effects[1] },
		"unsettled label":     func(r *ReviewRecord) { r.Effects[2].State = ReviewEffectPending },
	} {
		t.Run(name, func(t *testing.T) { refuseRepairedHandoffSave(t, records, rec, edit) })
	}

	rec.Phase, rec.Verdict = ReviewPhaseVerdict, requestChanges()
	rec = mustSave(t, records, rec)
	refuseRepairedHandoffSave(t, records, rec, func(r *ReviewRecord) { r.Verdict.Summary += "changed" })
	refuseRepairedHandoffSave(t, records, rec, func(r *ReviewRecord) { r.Phase, r.Verdict = ReviewPhaseReview, nil })
}

func TestBoundRepairedDeveloperStopRequiresExactLandedProof(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	push, _ := repairedFixRecords()
	rec := push
	rec.Phase, rec.FixSHA = ReviewPhaseFix, ""
	rec.Escalation = &ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: "the coder could not address review findings"}
	rec.Effects = append(slices.Clone(push.Effects[:2]), repairedStopEffects(rec)...)
	rec = mustSave(t, records, rec)
	rec.ResumeHandoff = &ReviewResumeHandoff{EscalationCommentID: "IC_stop", LabelEventID: "LE_stop"}
	rec = mustSave(t, records, rec)
	rec.Phase, rec.FixSHA = ReviewPhasePush, push.FixSHA
	fix := push.Effects[2]
	fix.State = ReviewEffectPending
	rec.Effects = append(rec.Effects, fix)
	rec = mustSave(t, records, rec)

	start := cloneReviewRecord(rec)
	start.HeadSHA, start.Round, start.Phase = rec.FixSHA, 2, ReviewPhaseReview
	start.Verdict, start.FixSHA, start.Effects, start.Escalation = nil, "", nil, nil
	digest := strings.Repeat("a", 64)
	start.ResumeHandoff.LandedFix = &ReviewResumeLandedFix{
		ReviewedSHA: rec.HeadSHA, FixSHA: start.HeadSHA, ReviewCommentID: "IC_1",
		ReviewBodySHA256: digest, EscalationReason: rec.Escalation.Reason,
	}
	start.PreviousRepairedFix = &ReviewPreviousRepairedFix{
		ReviewedSHA: rec.HeadSHA, FixSHA: start.HeadSHA, ReviewBodySHA256: digest, Effects: slices.Clone(push.Effects[:3]),
	}
	for name, edit := range map[string]func(*ReviewRecord){
		"discard chain": func(r *ReviewRecord) { r.PreviousRepairedFix = nil },
		"replace prior repair": func(r *ReviewRecord) {
			e := &r.PreviousRepairedFix.Effects[0]
			e.HeadSHA = strings.Repeat("f", 40)
			e.Key = "repair:" + e.HeadSHA + ":" + e.Target
		},
		"restore prior repair head as fix": func(r *ReviewRecord) {
			p := r.PreviousRepairedFix
			head := p.Effects[0].HeadSHA
			r.HeadSHA, p.FixSHA, r.ResumeHandoff.LandedFix.FixSHA = head, head, head
			p.Effects[2].Target, p.Effects[2].Key = head, "push:"+p.ReviewedSHA+":"+head
		},
		"smuggle an unsettled push": func(r *ReviewRecord) { r.PreviousRepairedFix.Effects[2].State = ReviewEffectPending },
		"disagree on digest":        func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.ReviewBodySHA256 = strings.Repeat("b", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			refuseRepairedHandoffSave(t, records, rec, func(r *ReviewRecord) {
				*r = cloneReviewRecord(start)
				edit(r)
			})
		})
	}
	start = mustSave(t, records, start)
	refuseRepairedHandoffSave(t, records, start, func(r *ReviewRecord) { r.PreviousRepairedFix = nil })
	refuseRepairedHandoffSave(t, records, start, func(r *ReviewRecord) {
		r.PreviousRepairedFix.ReviewBodySHA256 = strings.Repeat("c", 64)
		r.ResumeHandoff.LandedFix.ReviewBodySHA256 = r.PreviousRepairedFix.ReviewBodySHA256
	})
}

func repairedStopEffects(r ReviewRecord) []ReviewEffect {
	return []ReviewEffect{
		{Key: "stop", Kind: ReviewEffectComment, State: ReviewEffectConfirmed, Round: r.Round, HeadSHA: r.HeadSHA, CommentID: "IC_stop"},
		{Key: "label", Kind: ReviewEffectLabel, State: ReviewEffectConfirmed, Round: r.Round, HeadSHA: r.HeadSHA, Target: "automation-stopped"},
	}
}

func refuseRepairedHandoffSave(t *testing.T, records *ReviewRecords, before ReviewRecord, edit func(*ReviewRecord)) {
	t.Helper()
	candidate := cloneReviewRecord(before)
	edit(&candidate)
	if _, err := records.Save(candidate); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("Save = %v, want invalid record", err)
	}
	if got, err := records.Load(before.PR); err != nil || !reflect.DeepEqual(got, before) {
		t.Fatalf("refused save left %+v, %v, want %+v", got, err, before)
	}
}
