package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

var ErrResumeFixPushUnconfirmed = errors.New("the preserved fix push is unconfirmed")

type ResumeFixPush struct {
	Worktrees *git.WorktreeManager
	Git       git.Runner
	Config    *config.Config
	Logger    *slog.Logger
	approve   func(ctx context.Context) error
}

type resumeFixPushStore interface {
	ResumeRecordStore
	DispatchPreservedFix(context.Context, store.ReviewRecord, func() error, func()) (store.ReviewRecord, error)
}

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
		if az, err = p.requireCheckResult(ctx, az, records); err != nil {
			return ResumeAuthorization{}, err
		}
		rec, pushErr, err = dispatchResumeFix(ctx, a, az, records, plan)
		if err != nil {
			return ResumeAuthorization{}, err
		}
		if pushErr == nil {
			traceFrom(ctx).recordChangeSize(ctx, p.Worktrees.RepositoryDir(), rec.FixSHA)
		}
	}
	next, err := confirmResumeFix(ctx, a, az, rec, records, plan)
	if err != nil {
		return ResumeAuthorization{}, errors.Join(ErrResumeFixPushUnconfirmed, pushErr, err)
	}
	if pushErr != nil {
		traceFrom(ctx).recordChangeSize(ctx, p.Worktrees.RepositoryDir(), rec.FixSHA)
	}
	return next, nil
}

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
	var pushErr error
	pending, err := records.DispatchPreservedFix(ctx, rec, func() error {
		readCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
		defer cancel()
		current, err := a.authorize(readCtx, false, func(int) (store.ReviewRecord, error) { return rec, nil })
		if err != nil {
			return err
		}
		if !sameResumeStep(current.Decision, az.Decision) {
			return ErrResumeRecordChanged
		}
		return plan.VerifyLocal(readCtx)
	}, func() {
		pushErr = dispatch(ctx)
	})
	if err != nil {
		return rec, nil, fmt.Errorf("guard the preserved fix push: %w", err)
	}
	return pending, pushErr, nil
}

func confirmResumeFix(ctx context.Context, a *ResumeEvidenceAuthorizer, az ResumeAuthorization, rec store.ReviewRecord,
	records resumeFixPushStore, plan *git.PreservedFixPush,
) (ResumeAuthorization, error) {
	post := a.atFixHead(rec.FixSHA)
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
	traceFrom(ctx).recordedRound(next.Record, next.commentLinks)
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	return next, nil
}

func (a *ResumeEvidenceAuthorizer) atFixHead(head string) *ResumeEvidenceAuthorizer {
	target := a.target
	target.Head = head
	return &ResumeEvidenceAuthorizer{
		cfg: a.cfg, gh: a.gh, records: a.records, bound: a.binding(), maxUnreadable: a.maxUnreadable, target: target,
	}
}
