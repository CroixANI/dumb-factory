package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"
)

type ReviewLegacyPromotion struct {
	RemoveAt       time.Time  `json:"remove_at"`
	RemovalEventID string     `json:"removal_event_id,omitempty"`
	ReadyAt        *time.Time `json:"ready_at,omitempty"`
}

func (rec ReviewRecord) HasConfirmedLegacyApproval() bool {
	return rec.HasLegacyApprovalIntent() && rec.Effects[0].State == ReviewEffectConfirmed
}

func (rec ReviewRecord) hasConfirmedHeldApproval() bool {
	return rec.HasConfirmedLegacyApproval() || rec.HasConfirmedRecordedApproval()
}

func validateLegacyPromotion(rec ReviewRecord) error {
	p := rec.LegacyPromotion
	if p == nil {
		return nil
	}
	if !rec.hasConfirmedHeldApproval() || p.RemoveAt.IsZero() {
		return errors.New("held promotion requires the confirmed approval and a removal intent")
	}
	b := rec.ResumeHandoff
	var reviewID string
	switch {
	case b.LegacyFix != nil:
		reviewID = b.LegacyFix.ReviewCommentID
	case b.LandedFix != nil:
		reviewID = b.LandedFix.ReviewCommentID
	}
	if p.RemovalEventID != "" && (len(p.RemovalEventID) > maxReviewTokenBytes || !validReviewToken(p.RemovalEventID) ||
		p.RemovalEventID == b.LabelEventID || p.RemovalEventID == rec.Effects[0].CommentID ||
		p.RemovalEventID == b.EscalationCommentID || p.RemovalEventID == reviewID) {
		return errors.New("invalid held label removal event ID")
	}
	if p.ReadyAt != nil && (p.RemovalEventID == "" || p.ReadyAt.IsZero()) {
		return errors.New("legacy Ready intent requires a timestamp and the confirmed removal")
	}
	return nil
}

func checkLegacyPromotionTransition(prev, next ReviewRecord) error {
	p, n := prev.LegacyPromotion, next.LegacyPromotion
	if reflect.DeepEqual(p, n) {
		return nil
	}
	switch {
	case p == nil && n != nil && prev.hasConfirmedHeldApproval() && n.RemovalEventID == "" && n.ReadyAt == nil:
		return nil
	case p != nil && n != nil && p.RemoveAt.Equal(n.RemoveAt):
		switch {
		case p.RemovalEventID == "" && n.RemovalEventID != "" && n.ReadyAt == nil:
			return nil
		case p.RemovalEventID != "" && p.RemovalEventID == n.RemovalEventID && p.ReadyAt == nil && n.ReadyAt != nil:
			return nil
		}
	}
	return errors.New("invalid change to the legacy promotion evidence")
}

func checkRecordedHandoffDispatch(prev, next ReviewRecord, dispatch bool) error {
	if dispatch || !prev.HasRecordedHandoffApprovalIntent() && !prev.HasHeldSuggestionIntent() && !prev.HasStoppedReviewIntent() {
		return nil
	}
	if prev.Effects[0].State == ReviewEffectAbsent && next.Effects[0].State == ReviewEffectPending ||
		prev.LegacyPromotion == nil && next.LegacyPromotion != nil ||
		prev.LegacyPromotion != nil && prev.LegacyPromotion.ReadyAt == nil &&
			next.LegacyPromotion != nil && next.LegacyPromotion.ReadyAt != nil {
		return errors.New("a record-backed handoff attempt requires guarded dispatch")
	}
	return nil
}

func (r *ReviewRecords) DispatchLegacyPromotion(ctx context.Context, want ReviewRecord, revalidate func() error, dispatch func()) (ReviewRecord, error) {
	if !want.HasConfirmedLegacyApproval() {
		return ReviewRecord{}, ErrReviewRecordStale
	}
	return r.DispatchHeldPromotion(ctx, want, revalidate, dispatch)
}

func (r *ReviewRecords) DispatchHeldPromotion(ctx context.Context, want ReviewRecord, revalidate func() error, dispatch func()) (ReviewRecord, error) {
	return r.dispatchPromotion(ctx, want, revalidate, dispatch, false)
}

func (r *ReviewRecords) dispatchPromotion(ctx context.Context, want ReviewRecord, revalidate func() error, dispatch func(), unheld bool) (ReviewRecord, error) {
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	end, err := r.begin(want.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	defer end()
	rec, err := r.load(want.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	p := rec.LegacyPromotion
	switch {
	case !reflect.DeepEqual(rec, want):
		return ReviewRecord{}, ErrReviewRecordStale
	case unheld && (!rec.HasConfirmedUnheldApproval() || rec.UnheldReadyAt != nil):
		return ReviewRecord{}, ErrReviewRecordStale
	case !unheld && (!rec.hasConfirmedHeldApproval() || p != nil && (p.RemovalEventID == "" || p.ReadyAt != nil)):
		return ReviewRecord{}, ErrReviewRecordStale
	}
	if err := revalidate(); err != nil {
		return ReviewRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	if err := r.checkDir(); err != nil {
		return ReviewRecord{}, err
	}
	at := r.now().UTC()
	effect := "held promotion"
	switch {
	case unheld:
		rec.UnheldReadyAt = &at
		effect = "unheld Ready"
	case p == nil:
		rec.LegacyPromotion = &ReviewLegacyPromotion{RemoveAt: at}
	default:
		p.ReadyAt = &at
	}
	pending, err := r.save(rec, true)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("save %s intent: %w", effect, err)
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	dispatch()
	return pending, nil
}

func (r *ReviewRecords) RetireLegacyPromotion(ctx context.Context, want ReviewRecord) error {
	if !want.HasConfirmedLegacyApproval() {
		return ErrReviewRecordStale
	}
	return r.RetireHeldPromotion(ctx, want, func() error { return nil })
}

func (r *ReviewRecords) RetireHeldPromotion(ctx context.Context, want ReviewRecord, revalidate func() error) error {
	end, err := r.begin(want.PR)
	if err != nil {
		return err
	}
	defer end()
	rec, err := r.load(want.PR)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(rec, want) || rec.LegacyPromotion == nil || rec.LegacyPromotion.ReadyAt == nil {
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
