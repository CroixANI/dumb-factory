package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRecordedHandoffApprovalProvenance(t *testing.T) {
	lock, records := openRecords(t, t.TempDir(), "o", "r")
	rec := baseRecord(116)
	rec.Phase, rec.Verdict, rec.Coverage = ReviewPhaseFix, requestChanges(), ReviewCoverageIntentsV1
	rec.Escalation = &ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: "fix failed"}
	rec.Effects = []ReviewEffect{
		{Key: "review", Kind: ReviewEffectComment, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1, CommentID: "IC_1"},
		{Key: "escalation", Kind: ReviewEffectComment, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1, CommentID: "IC_2"},
		{Key: "label", Kind: ReviewEffectLabel, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1, Target: "automation-stopped"},
	}
	rec = mustSave(t, records, rec)
	rec.ResumeHandoff = &ReviewResumeHandoff{EscalationCommentID: "IC_2", LabelEventID: "LE_1"}
	rec = mustSave(t, records, rec)
	rec.Phase, rec.FixSHA = ReviewPhasePush, testSHA2
	rec.PreservedFixRef = "refs/dumb-factory/preserved/resume-fix-" + testSHA2
	rec.Effects = append(rec.Effects, resumeFixEffect(rec, ReviewEffectAbsent))
	rec = mustSave(t, records, rec)
	rec.Effects[3].State = ReviewEffectPending
	pending := mustSave(t, records, rec)

	start := cloneReviewRecord(pending)
	start.HeadSHA, start.Round, start.Phase = testSHA2, 2, ReviewPhaseReview
	start.Verdict, start.FixSHA, start.PreservedFixRef, start.Effects, start.Escalation = nil, "", "", nil, nil
	start.ResumeHandoff.LandedFix = &ReviewResumeLandedFix{
		ReviewedSHA: testSHA1, FixSHA: testSHA2, ReviewCommentID: "IC_1", EscalationReason: pending.Escalation.Reason,
		ReviewBodySHA256: strings.Repeat("c", 64), Preserved: true, AuthorLogin: "factory", AuthorType: "User",
	}
	invalid := func(candidate ReviewRecord) {
		t.Helper()
		if _, err := records.Save(candidate); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("Save = %v, want invalid record", err)
		}
	}
	invalid(start)
	rec = cloneReviewRecord(pending)
	rec.Effects[3].State = ReviewEffectConfirmed
	confirmedPush := mustSave(t, records, rec)
	start.Revision = confirmedPush.Revision
	wrong := cloneReviewRecord(start)
	wrong.ResumeHandoff.LandedFix.AuthorType = ""
	invalid(wrong)
	start = mustSave(t, records, start)

	verdict := cloneReviewRecord(start)
	verdict.Phase, verdict.Verdict = ReviewPhaseVerdict, approval()
	key := "df:v1:review:" + strings.Repeat("d", 64)
	verdict.Effects = []ReviewEffect{{Key: key, Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: 2, HeadSHA: testSHA2}}
	for _, change := range []func(*ReviewRecord){
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.AuthorLogin = "other" },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.Preserved = false },
		func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectPending },
		func(r *ReviewRecord) { r.Verdict = requestChanges() },
	} {
		candidate := cloneReviewRecord(verdict)
		change(&candidate)
		invalid(candidate)
	}
	verdict = mustSave(t, records, verdict)
	unchecked := cloneReviewRecord(verdict)
	unchecked.Effects[0].State = ReviewEffectPending
	invalid(unchecked)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	noDispatch := func() { t.Fatal("unexpected dispatch") }
	if _, err := records.DispatchReviewComment(ctx, verdict, key, func() error { cancel(); return nil }, noDispatch); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled comment guard = %v", err)
	}
	if current, err := records.Load(verdict.PR); err != nil || !reflect.DeepEqual(current, verdict) {
		t.Fatalf("canceled guard changed the record: %+v, %v", current, err)
	}

	ctx = context.Background()
	dispatched := 0
	send := func() { dispatched++ }
	check := func() error { return nil }
	rec, err := records.DispatchReviewComment(ctx, verdict, key, check, send)
	if err != nil || dispatched != 1 || rec.Effects[0].State != ReviewEffectPending {
		t.Fatalf("comment dispatch = %+v, %v", rec, err)
	}
	if _, err := records.DispatchReviewComment(ctx, verdict, key, check, noDispatch); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("stale dispatch = %v", err)
	}
	rec.Effects[0].State, rec.Effects[0].CommentID = ReviewEffectConfirmed, "IC_3"
	rec = mustSave(t, records, rec)
	now := time.Now().UTC()
	forged := cloneReviewRecord(rec)
	forged.LegacyPromotion = &ReviewLegacyPromotion{RemoveAt: now}
	invalid(forged)
	rec, err = records.DispatchHeldPromotion(ctx, rec, check, send)
	if err != nil || dispatched != 2 || rec.LegacyPromotion == nil {
		t.Fatalf("removal dispatch = %+v, %v", rec, err)
	}
	if _, err := records.DispatchHeldPromotion(ctx, rec, check, noDispatch); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("pending removal dispatch = %v", err)
	}
	rec.LegacyPromotion.RemovalEventID = "LE_removed"
	rec = mustSave(t, records, rec)
	forged = cloneReviewRecord(rec)
	forged.LegacyPromotion.ReadyAt = &now
	invalid(forged)
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := records.DispatchHeldPromotion(ctx, rec, check, noDispatch); !errors.Is(err, ErrRepoNotOwned) {
		t.Fatalf("Ready after ownership release = %v", err)
	}
}
