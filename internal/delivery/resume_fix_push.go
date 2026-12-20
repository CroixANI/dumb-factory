package delivery

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"dumb-factory/internal/git"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

// ErrResumeFixPushUnconfirmed means dispatch may have occurred. A later
// request needs positive evidence of the exact fix on the remote.
var ErrResumeFixPushUnconfirmed = errors.New("the preserved fix push is unconfirmed")

// ResumeFixPush publishes one verified result of ResumeStep, or reconciles
// that result at its exact landed head on an explicit restart. It runs under
// the caller's repository ownership and PR admission. It starts no review.
type ResumeFixPush struct {
	Worktrees *git.WorktreeManager
	Git       git.Runner
}

type resumeFixPushStore interface {
	ResumeRecordStore
	DispatchPreservedFix(context.Context, store.ReviewRecord, func()) error
}

// Run returns the authorized next review only after exact Git and GitHub
// readback and durable confirmation. Further steps require authorization for
// that new head. An error yields no usable decision.
func (p ResumeFixPush) Run(ctx context.Context, a *ResumeEvidenceAuthorizer, az ResumeAuthorization) (ResumeAuthorization, error) {
	if p.Worktrees == nil || a == nil {
		return ResumeAuthorization{}, errors.New("the resume push requires a repository and authorizer")
	}
	if err := a.owns(az); err != nil {
		return ResumeAuthorization{}, err
	}
	records, ok := a.records.(resumeFixPushStore)
	if !ok {
		return ResumeAuthorization{}, errors.New("the record store cannot guard a resumed push")
	}
	rec, d := az.Record, az.Decision
	if rec.PreservedFixRef == "" || rec.PR != a.target.PR || rec.Issue != az.Issue.Number ||
		rec.Branch != az.Branch || rec.Phase != store.ReviewPhasePush || len(rec.Effects) == 0 {
		return ResumeAuthorization{}, unsupported("the record has no exact result of a resumed Developer")
	}
	push := d.Action == ResumeActionPushFix && d.HeadSHA == rec.HeadSHA &&
		d.FixSHA == rec.FixSHA && d.Round == rec.Round && unsentPreservedFix(rec)
	landed := d.Action == ResumeActionReview && d.HeadSHA == rec.FixSHA && d.Round == rec.Round+1
	if !push && !landed {
		return ResumeAuthorization{}, unsupported("the decision neither dispatches nor reconciles the preserved fix")
	}

	plan, err := p.Worktrees.PreparePreservedFixPush(ctx, git.NewChecker(p.Git), a.target.Repo, rec.Branch, rec.HeadSHA, rec.FixSHA, rec.PreservedFixRef)
	if err != nil {
		return ResumeAuthorization{}, err
	}
	var pushErr error
	if push {
		rec, pushErr, err = dispatchResumeFix(ctx, a, az, records, plan)
		if err != nil {
			return ResumeAuthorization{}, err
		}
	}
	next, err := confirmResumeFix(ctx, a, az, rec, records, plan)
	if err != nil {
		return ResumeAuthorization{}, errors.Join(ErrResumeFixPushUnconfirmed, pushErr, err)
	}
	return next, nil
}

// The first error is the command result, which requires readback in either
// direction. The second stops the operation at the checkpoint boundary.
func dispatchResumeFix(ctx context.Context, a *ResumeEvidenceAuthorizer, az ResumeAuthorization,
	records resumeFixPushStore, plan *git.PreservedFixPush,
) (store.ReviewRecord, error, error) {
	rec := az.Record
	if err := plan.VerifyRemote(ctx, rec.HeadSHA); err != nil {
		return rec, nil, err
	}
	dispatch, cleanup, err := plan.PrepareDispatch(ctx)
	if err != nil {
		return rec, nil, err
	}
	defer cleanup()
	fresh, err := a.Authorize(ctx)
	if err != nil {
		return rec, nil, err
	}
	if !sameResumeStep(fresh.Decision, az.Decision) || !reflect.DeepEqual(fresh.Record, rec) {
		return rec, nil, ErrResumeRecordChanged
	}
	if err := plan.VerifyLocal(ctx); err != nil {
		return rec, nil, err
	}
	rec = fresh.Record
	rec.Effects[len(rec.Effects)-1].State = store.ReviewEffectPending
	if err := ctx.Err(); err != nil {
		return rec, nil, err
	}
	rec, err = records.Save(rec)
	if err != nil {
		return rec, nil, fmt.Errorf("save the pending fix push: %w", err)
	}
	var pushErr, guardErr error
	if err := records.DispatchPreservedFix(ctx, rec, func() {
		if needsRecordedHandoffTimeline(rec) {
			// The guarded revision has the pending push. Decide on the
			// pre-dispatch copy so a pre-existing pending push is still
			// never eligible for a send.
			readCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
			defer cancel()
			current, err := a.authorize(readCtx, false, func(int) (store.ReviewRecord, error) { return az.Record, nil })
			if err != nil {
				guardErr = err
				return
			}
			if !sameResumeStep(current.Decision, az.Decision) {
				guardErr = ErrResumeRecordChanged
				return
			}
		}
		pushErr = dispatch(ctx)
	}); err != nil {
		return rec, nil, fmt.Errorf("guard the pending fix push: %w", err)
	}
	if guardErr != nil {
		return rec, nil, fmt.Errorf("revalidate the guarded fix push: %w", guardErr)
	}
	return rec, pushErr, nil
}

func confirmResumeFix(ctx context.Context, a *ResumeEvidenceAuthorizer, az ResumeAuthorization, rec store.ReviewRecord,
	records resumeFixPushStore, plan *git.PreservedFixPush,
) (ResumeAuthorization, error) {
	// Reuse the original binding at exactly one other head: the preserved
	// target. The usual gates still check the claim, holds and mergeability.
	post := &ResumeEvidenceAuthorizer{
		cfg: a.cfg, gh: a.gh, records: a.records, bound: a.binding(), maxUnreadable: a.maxUnreadable,
		target: ResumeTarget{Repo: a.target.Repo, PR: a.target.PR, Head: rec.FixSHA},
	}
	next, err := post.Authorize(ctx)
	if err != nil {
		return ResumeAuthorization{}, err
	}
	d := next.Decision
	if d.Action != ResumeActionReview || d.HeadSHA != rec.FixSHA || d.Round != rec.Round+1 ||
		d.MaxRounds != az.Decision.MaxRounds || d.RecordedMax != az.Decision.RecordedMax ||
		!sameResumeHandoff(d.Handoff, az.Decision.Handoff) || !reflect.DeepEqual(next.Record, rec) {
		return ResumeAuthorization{}, ErrResumeRecordChanged
	}
	if err := plan.VerifyRemote(ctx, rec.FixSHA); err != nil {
		return ResumeAuthorization{}, err
	}
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	effect := &next.Record.Effects[len(next.Record.Effects)-1]
	needsSave := effect.State != store.ReviewEffectConfirmed
	effect.State = store.ReviewEffectConfirmed
	if err := checkpointRow(d, next.Record, records.Repository()); err != nil {
		return ResumeAuthorization{}, err
	}
	if needsSave {
		next.Record, err = records.Save(next.Record)
		if err != nil {
			return ResumeAuthorization{}, fmt.Errorf("confirm the preserved fix push: %w", err)
		}
	} else {
		current, err := records.Load(rec.PR)
		if err != nil {
			return ResumeAuthorization{}, err
		}
		if !reflect.DeepEqual(current, rec) {
			return ResumeAuthorization{}, ErrResumeRecordChanged
		}
	}
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	return next, nil
}
