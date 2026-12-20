package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// ReviewLegacyPromotion belongs to the confirmed approval in the same record.
// Each timestamp starts a single attempt. An attempt can only be settled with
// positive evidence, even when the process stopped before its command ran.
// The timestamps are wall-clock samples for GitHub readback. The journal's
// revision and state transitions establish write order even if the clock jumps.
type ReviewLegacyPromotion struct {
	RemoveAt       time.Time  `json:"remove_at"`
	RemovalEventID string     `json:"removal_event_id,omitempty"`
	ReadyAt        *time.Time `json:"ready_at,omitempty"`
}

// HasConfirmedLegacyApproval requires the #116-style resumed verdict and its
// durably confirmed comment. Finding a Pending comment on GitHub is insufficient.
func (rec ReviewRecord) HasConfirmedLegacyApproval() bool {
	return rec.HasLegacyApprovalIntent() && rec.Effects[0].State == ReviewEffectConfirmed
}

func validateLegacyPromotion(rec ReviewRecord) error {
	p := rec.LegacyPromotion
	if p == nil {
		return nil
	}
	if !rec.HasConfirmedLegacyApproval() || p.RemoveAt.IsZero() {
		return errors.New("legacy promotion requires the confirmed approval and a removal intent")
	}
	if p.RemovalEventID != "" && (len(p.RemovalEventID) > maxReviewTokenBytes || !validReviewToken(p.RemovalEventID) ||
		p.RemovalEventID == rec.ResumeHandoff.LabelEventID || p.RemovalEventID == rec.Effects[0].CommentID ||
		p.RemovalEventID == rec.ResumeHandoff.EscalationCommentID || p.RemovalEventID == rec.ResumeHandoff.LegacyFix.ReviewCommentID) {
		return errors.New("invalid legacy label removal event ID")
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
	case p == nil && n != nil && prev.HasConfirmedLegacyApproval() && n.RemovalEventID == "" && n.ReadyAt == nil:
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

// DispatchLegacyPromotion guards one removal or Ready call under repository
// ownership and the exact record revision. The caller supplies the bounded
// revalidation and write for that phase. Callbacks must not use the store.
func (r *ReviewRecords) DispatchLegacyPromotion(ctx context.Context, want ReviewRecord, revalidate func() error, dispatch func()) (ReviewRecord, error) {
	return r.dispatchPromotion(ctx, want, revalidate, dispatch, false)
}

// Both promotion paths share the ownership, revision and pre-send checks.
// The journal transition depends on whether there is a hold to clean up.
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
	case !unheld && (!rec.HasConfirmedLegacyApproval() || p != nil && (p.RemovalEventID == "" || p.ReadyAt != nil)):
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
	effect := "legacy promotion"
	switch {
	case unheld:
		rec.UnheldReadyAt = &at
		effect = "unheld Ready"
	case p == nil:
		rec.LegacyPromotion = &ReviewLegacyPromotion{RemoveAt: at}
	default:
		p.ReadyAt = &at
	}
	pending, err := r.save(rec, unheld)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("save %s intent: %w", effect, err)
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	dispatch()
	return pending, nil
}

// RetireLegacyPromotion records completion by retiring only the revision
// whose Ready intent the caller just confirmed from GitHub.
func (r *ReviewRecords) RetireLegacyPromotion(ctx context.Context, want ReviewRecord) error {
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
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.remove(rec.PR)
}
