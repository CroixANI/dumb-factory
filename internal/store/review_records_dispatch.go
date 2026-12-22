package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
)

func (r *ReviewRecords) DispatchPreservedFix(ctx context.Context, want ReviewRecord, revalidate func() error, dispatch func()) (ReviewRecord, error) {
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
	if !reflect.DeepEqual(rec, want) || rec.PreservedFixRef == "" ||
		rec.Effects[len(rec.Effects)-1] != resumeFixEffect(rec, ReviewEffectAbsent) {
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
	rec.Effects[len(rec.Effects)-1].State = ReviewEffectPending
	pending, err := r.save(rec, false)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("save the pending fix push: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	dispatch()
	return pending, nil
}

func (r *ReviewRecords) DispatchReviewComment(ctx context.Context, want ReviewRecord, key string, revalidate func() error, dispatch func()) (ReviewRecord, error) {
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
	if !reflect.DeepEqual(rec, want) || rec.Phase != ReviewPhaseVerdict ||
		!rec.ReconciliationCandidate() && !rec.HasLegacyApprovalIntent() ||
		rec.ResumeHandoff != nil && !rec.HasLegacyApprovalIntent() && !rec.HasRecordedHandoffApprovalIntent() {
		return ReviewRecord{}, ErrReviewRecordStale
	}
	idx := slices.Index(rec.Effects, ReviewEffect{
		Key: key, Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: rec.Round, HeadSHA: rec.HeadSHA,
	})
	if idx < 0 {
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
	rec.Effects[idx].State = ReviewEffectPending
	if len(rec.ResumeFixes) == 0 && idx == len(rec.Effects)-1 && unheldApprovalEffect(rec) != nil {
		rec.ResumedApproval = true
	}
	pending, err := r.save(rec, true)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("save the pending review comment: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	dispatch()
	return pending, nil
}
