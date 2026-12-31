package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func reviewerStopRecord(pr int) ReviewRecord {
	rec := baseRecord(pr)
	rec.Coverage = ReviewCoverageIntentsV1
	rec.Phase, rec.Verdict = ReviewPhaseReview, nil
	rec.Escalation = &ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: "the reviewer failed"}
	rec.Effects = repairedStopEffects(rec)
	return rec
}

func stoppedVerdict(rec ReviewRecord, verdict *ReviewVerdict) ReviewRecord {
	rec = cloneReviewRecord(rec)
	rec.Phase, rec.Verdict = ReviewPhaseVerdict, verdict
	rec.Effects = append([]ReviewEffect{{Key: "df:v1:review:" + strings.Repeat("a", 64), Kind: ReviewEffectComment,
		State: ReviewEffectAbsent, Round: rec.Round, HeadSHA: rec.HeadSHA}}, rec.Effects...)
	rec.ResumeHandoff = &ReviewResumeHandoff{EscalationCommentID: "IC_stop", LabelEventID: "LE_stop"}
	return rec
}

func dispatchStoppedReview(t *testing.T, records *ReviewRecords, rec ReviewRecord) ReviewRecord {
	t.Helper()
	pending, err := records.DispatchReviewComment(context.Background(), rec, rec.Effects[0].Key, func() error { return nil }, func() {})
	if err != nil || pending.Effects[0].State != ReviewEffectPending {
		t.Fatalf("dispatch = %+v, %v", pending, err)
	}
	return pending
}

func TestStoppedReviewBindsItsVerdictToTheOriginalStop(t *testing.T) {
	for _, savedVerdict := range []bool{false, true} {
		_, records := openRecords(t, t.TempDir(), "o", "r")
		start := reviewerStopRecord(7)
		if savedVerdict {
			start.Phase, start.Verdict = ReviewPhaseVerdict, approval()
		}
		start = mustSave(t, records, start)
		want := stoppedVerdict(start, approval())
		edits := map[string]func(*ReviewRecord){
			"confirmed comment": func(r *ReviewRecord) {
				r.Effects[0].State, r.Effects[0].CommentID = ReviewEffectConfirmed, "IC_review"
			},
			"pending comment":     func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectPending },
			"dropped stop":        func(r *ReviewRecord) { r.Effects = r.Effects[:1] },
			"dropped escalation":  func(r *ReviewRecord) { r.Escalation = nil },
			"another escalation":  func(r *ReviewRecord) { r.ResumeHandoff.EscalationCommentID = "IC_other" },
			"another head":        func(r *ReviewRecord) { r.HeadSHA = testSHA2 },
			"missing binding":     func(r *ReviewRecord) { r.ResumeHandoff.LabelEventID = "" },
			"foreign comment key": func(r *ReviewRecord) { r.Effects[0].Key = "comment" },
		}
		if savedVerdict {
			edits["another verdict"] = func(r *ReviewRecord) { r.Verdict.Summary += "changed" }
		}
		for name, edit := range edits {
			t.Run(name, func(t *testing.T) {
				refuseRepairedHandoffSave(t, records, start, func(r *ReviewRecord) {
					*r = cloneReviewRecord(want)
					edit(r)
				})
			})
		}
		if got := mustSave(t, records, want); !got.HasStoppedReviewIntent() || got.HasConfirmedRecordedApproval() {
			t.Fatalf("bound verdict = %+v", got)
		}
	}
}

func TestStoppedReviewCommentIsSentOnce(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	rec := mustSave(t, records, stoppedVerdict(mustSave(t, records, reviewerStopRecord(7)), approval()))
	refuseRepairedHandoffSave(t, records, rec, func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectPending })
	rec = dispatchStoppedReview(t, records, rec)
	if _, err := records.DispatchReviewComment(context.Background(), rec, rec.Effects[0].Key, func() error { return nil }, func() {
		t.Error("sent the comment twice")
	}); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("second dispatch = %v", err)
	}
	refuseRepairedHandoffSave(t, records, rec, func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectAbsent })
	refuseRepairedHandoffSave(t, records, rec, func(r *ReviewRecord) { r.Verdict.Summary += "changed" })

	rec.Effects[0].State, rec.Effects[0].CommentID = ReviewEffectConfirmed, "IC_review"
	rec = mustSave(t, records, rec)
	if !rec.HasConfirmedRecordedApproval() {
		t.Fatalf("confirmed approval = %+v", rec)
	}
	removing, err := records.DispatchHeldPromotion(context.Background(), rec, func() error { return nil }, func() {})
	if err != nil || removing.LegacyPromotion == nil {
		t.Fatalf("label removal = %+v, %v", removing.LegacyPromotion, err)
	}
	refuseRepairedHandoffSave(t, records, removing, func(r *ReviewRecord) { r.LegacyPromotion.RemovalEventID = "LE_stop" })
	removing.LegacyPromotion.RemovalEventID = "LE_removed"
	mustSave(t, records, removing)
}

func TestStoppedReviewFixNeedsItsConfirmedComment(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	rec := mustSave(t, records, stoppedVerdict(mustSave(t, records, reviewerStopRecord(7)), requestChanges()))
	startFix := func(r *ReviewRecord) { r.Phase = ReviewPhaseFix }
	refuseRepairedHandoffSave(t, records, rec, startFix)
	rec = dispatchStoppedReview(t, records, rec)
	refuseRepairedHandoffSave(t, records, rec, startFix)
	rec.Effects[0].State, rec.Effects[0].CommentID = ReviewEffectConfirmed, "IC_review"
	rec = mustSave(t, records, rec)
	refuseRepairedHandoffSave(t, records, rec, func(r *ReviewRecord) {
		startFix(r)
		r.Effects = slices.Clone(r.Effects)
		r.Effects[0].CommentID = "IC_other"
	})
	startFix(&rec)
	mustSave(t, records, rec)
}
