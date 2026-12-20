package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
)

// HasConfirmedUnheldApproval requires positive provenance that the approval
// could only go through resume. An ordinary verdict may omit a Ready attempt
// even if it claims coverage, because both the intent and lapse saves can fail.
func (rec ReviewRecord) HasConfirmedUnheldApproval() bool {
	e := unheldApprovalEffect(rec)
	return e != nil && e.State == ReviewEffectConfirmed && (rec.ResumedApproval || len(rec.ResumeFixes) > 0)
}

func unheldApprovalEffect(rec ReviewRecord) *ReviewEffect {
	if !rec.ReconciliationCandidate() || rec.Phase != ReviewPhaseVerdict || rec.Verdict == nil ||
		rec.Verdict.Verdict != ReviewVerdictApprove || rec.Escalation != nil || rec.ResumeHandoff != nil ||
		rec.PreviousRepairedFix != nil || rec.LegacyPromotion != nil || len(rec.Effects) == 0 ||
		rec.Round > 1 && len(rec.ResumeFixes) == 0 {
		return nil
	}
	last := len(rec.Effects) - 1
	e := &rec.Effects[last]
	if !validResumeReviewComment(*e, rec.HeadSHA, rec.Round) {
		return nil
	}
	for _, prior := range rec.Effects[:last] {
		if prior.State != ReviewEffectConfirmed || prior.Kind != ReviewEffectPush && prior.Kind != ReviewEffectComment {
			return nil
		}
	}
	return e
}

func validateUnheldPromotion(rec ReviewRecord) error {
	if rec.ResumedApproval {
		e := unheldApprovalEffect(rec)
		if e == nil || e.State == ReviewEffectAbsent || len(rec.ResumeFixes) != 0 {
			return errors.New("invalid resumed approval comment provenance")
		}
	}
	if rec.UnheldReadyAt != nil && (rec.UnheldReadyAt.IsZero() || !rec.HasConfirmedUnheldApproval()) {
		return errors.New("unheld Ready intent needs a durably confirmed resumed approval")
	}
	return nil
}

func checkUnheldPromotionTransition(prev, next ReviewRecord, dispatch bool) error {
	if !prev.ResumedApproval && !next.ResumedApproval && prev.UnheldReadyAt == nil && next.UnheldReadyAt == nil {
		return nil
	}
	want := prev
	want.UpdatedAt = next.UpdatedAt
	if dispatch && !prev.ResumedApproval && next.ResumedApproval {
		if e := unheldApprovalEffect(prev); e == nil || e.State != ReviewEffectAbsent {
			return errors.New("resumed approval provenance requires a proven undispatched comment")
		}
		want.ResumedApproval = true
		want.Effects = slices.Clone(prev.Effects)
		want.Effects[len(want.Effects)-1].State = ReviewEffectPending
	}
	if prev.ResumedApproval && next.ResumedApproval && prev.UnheldReadyAt == nil {
		old, fresh := unheldApprovalEffect(prev), unheldApprovalEffect(next)
		if fresh != nil && old.State == ReviewEffectPending && fresh.State == ReviewEffectConfirmed {
			want.Effects = slices.Clone(prev.Effects)
			want.Effects[len(want.Effects)-1].State = ReviewEffectConfirmed
			want.Effects[len(want.Effects)-1].CommentID = fresh.CommentID
		}
	}
	if dispatch && prev.UnheldReadyAt == nil && next.UnheldReadyAt != nil && prev.HasConfirmedUnheldApproval() {
		want.UnheldReadyAt = next.UnheldReadyAt
	}
	if !reflect.DeepEqual(want, next) {
		return errors.New("the unheld promotion can only confirm its exact comment and start one Ready attempt")
	}
	return nil
}

// DispatchUnheldReady revalidates the exact record under repository ownership
// and the PR record lock, saves the intent, then dispatches one Ready call.
// Callbacks must be bounded and must not call the record store.
func (r *ReviewRecords) DispatchUnheldReady(ctx context.Context, want ReviewRecord, revalidate func() error, dispatch func()) (ReviewRecord, error) {
	return r.dispatchPromotion(ctx, want, revalidate, dispatch, true)
}

// RetireUnheldReady re-proves Ready and removes only the guarded revision.
func (r *ReviewRecords) RetireUnheldReady(ctx context.Context, want ReviewRecord, revalidate func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	end, err := r.begin(want.PR)
	if err != nil {
		return err
	}
	defer end()
	rec, err := r.load(want.PR)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(rec, want) || rec.UnheldReadyAt == nil {
		return ErrReviewRecordStale
	}
	if err := revalidate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.checkDir(); err != nil {
		return err
	}
	return r.remove(rec.PR)
}
