package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

type readyRepairWorker struct {
	*publishedRepair
	worktrees *git.WorktreeManager
	client    *github.Client
	ciPath    func(string, int) (string, error)
	claim     claimReader
	authorize func(context.Context, github.Issue) error

	listedClaim listedClaimReader
}

func (w readyRepairWorker) run(ctx context.Context, slot int, p *PendingReadyPR, request readypr.Repair) readypr.Outcome {
	o := p.observer
	logger := w.logger.With("slot", slot, "issue", p.issue, "pr_url", o.pr.url)
	ctx = withPinnedCoder(withTrace(ctx, p.trace), p.coder)
	outcome, err := w.repairReady(ctx, logger, p, request)
	if err != nil {
		logger.Warn("Ready PR repair stopped", "err", err)
		var changed *github.HeadMismatchError
		if errors.As(err, &changed) && outcome == readypr.Escalated && request.Conflict && ctx.Err() == nil {
			if issue, readErr := w.issue(ctx, p.issue); readErr == nil && issue != nil && issue.Number == p.issue {
				_, number, _ := github.ParsePRURL(o.pr.url)
				writes := hostPRWrites()
				writes.snapshot = w.checkedSnapshot(o, *issue, number)
				o.state.externalHeadReported = writes.reportExternalConflict(ctx, logger, o.repo, o.prURL, number, o.branch, o.state.externalHead, o.pr.recoveredLabels)
			}
		}
		if errors.Is(err, git.ErrWorktreeRetained) {
			if h := readypr.FromContext(ctx); h != nil && h.Quarantine != nil {
				h.Quarantine(err)
			}
			return readypr.Escalated
		}
	}
	if ctx.Err() != nil {
		return readypr.Canceled
	}
	return outcome
}

func (w readyRepairWorker) repairReady(ctx context.Context, logger *slog.Logger, p *PendingReadyPR, request readypr.Repair) (outcome readypr.Outcome, err error) {
	o := p.observer
	pr, state := o.pr, o.state
	s, outcome, err := o.readRepairRequest(ctx, request, o.snapshot)
	if err != nil || outcome != "" || s == nil {
		return outcome, err
	}

	issue, err := w.issue(ctx, p.issue)
	if err != nil {
		return "", err
	}
	if issue == nil || issue.Number != p.issue {
		return readypr.Escalated, github.ErrUnverifiedClaim
	}
	if err := w.authorizeSnapshot(ctx, pr, *issue, *s); err != nil {
		if errors.Is(err, github.ErrUnverifiedClaim) {
			return readypr.Escalated, err
		}
		return "", err
	}
	task, err := w.buildTask(issue)
	if err != nil {
		return "", err
	}
	wt, err := w.worktrees.PrepareVerifiedBranch(ctx, fmt.Sprintf("repair-pr-%d", s.Number), pr.branch, s.HeadSHA)
	if err != nil {
		if errors.Is(err, git.ErrStaleHead) || errors.Is(err, git.ErrBranchDiverged) || errors.Is(err, git.ErrCheckoutMismatch) {
			if errors.Is(err, git.ErrWorktreeRetained) {
				return readypr.Escalated, err
			}
			reason := conflictUnsafe
			if errors.Is(err, git.ErrBranchDiverged) {
				reason = conflictLocalDiverged
			}
			return w.checkoutFailure(ctx, logger, o, *issue, *s, request.Conflict, reason), err
		}
		return "", err
	}
	defer func() {
		ref, releaseErr := wt.Release()
		if releaseErr != nil {
			outcome, err = readypr.Escalated, errors.Join(err, releaseErr)
		} else if ref != "" {
			preserved := &git.PreservedError{Path: wt.Path(), Branch: wt.Branch(), Ref: ref}
			if outcome == readypr.Merged || outcome == readypr.Closed {
				logger.Warn("preserved unpublished repair after PR ended", "err", preserved)
				return
			}
			outcome, err = readypr.Escalated, errors.Join(err, preserved)
		}
	}()

	ctx = context.WithValue(ctx, launchIssueKey{}, *issue)
	r := w.newRepairer(wt.Path(), pr.branch, pr.url, fmt.Sprintf("issue #%d: %s", issue.Number, issue.Title), task, logger)
	r.prRepairState, r.recoveredLabels = state, pr.recoveredLabels
	r.snapshot = w.checkedSnapshot(o, *issue, s.Number)
	r.reportRead = w.reportSnapshot(o, *issue, s.Number)
	w.checkCIFixes(r, logger, issue, task, w.authorize)
	r.verifyClaim = nil
	r.checks = w.recoveredChecks(logger, wt.Path(), pr.branch, *issue, w.authorize)
	fresh, outcome, err := o.readRepairRequest(ctx, request, r.snapshot)
	if err != nil || outcome != "" || fresh == nil {
		return outcome, err
	}
	if outcome, ok, err := w.setUpReadyRepair(ctx, logger, o, *issue, *s, request, wt); !ok {
		return outcome, err
	}
	newLoop := func() *reviewLoop {
		loop := w.newReviewLoop(issue, task, wt.Path(), pr.branch, pr.url, logger)
		loop.snapshot, loop.verifyClaim = r.snapshot, nil
		return loop
	}
	action, err := w.recover(ctx, r, *fresh, request, newLoop)
	if err != nil || !action.stop {
		return "", err
	}
	if action.escalate != "" {
		newConflictReporter(logger, r.reportWrites())(ctx, r.publication(), state.expectedHead, action.escalate)
	}
	switch action.outcome {
	case monitorHandoff:
		return readypr.HandedOff, nil
	case monitorEscalated:
		return readypr.Escalated, nil
	case monitorMerged, monitorClosed:
		confirmed, err := readPRSnapshot(ctx, pr, o.snapshot)
		if err == nil {
			err = pr.verifyIdentity(confirmed)
		}
		if err != nil {
			return "", err
		}
		if confirmed.IsMerged() {
			return readypr.Merged, nil
		}
		if confirmed.IsClosed() {
			return readypr.Closed, nil
		}
		return readypr.Escalated, nil
	default:
		return readypr.Canceled, nil
	}
}

func (w readyRepairWorker) setUpReadyRepair(ctx context.Context, logger *slog.Logger, o *readyPRObserver, issue github.Issue,
	s github.PRSnapshot, request readypr.Repair, wt *git.BranchWorktree,
) (readypr.Outcome, bool, error) {
	if w.setUp == nil {
		return "", true, nil
	}
	err := w.setUp(ctx, logger, wt.Path(), wt.Branch(), wt.HeadSHA(), func(ctx context.Context) error {
		return w.authorize(ctx, issue)
	})
	switch {
	case err == nil:
		return "", true, nil
	case setupInterrupted(ctx, err):
		return readypr.Canceled, false, nil
	case errors.Is(err, errSetupCheckout):
		return w.checkoutFailure(ctx, logger, o, issue, s, request.Conflict, conflictUnsafe), false, err
	case errors.Is(err, errSetupApproval):
		return "", false, err
	}
	return readypr.Escalated, false, err
}

func (w readyRepairWorker) checkoutFailure(ctx context.Context, logger *slog.Logger, o *readyPRObserver, issue github.Issue, initial github.PRSnapshot, conflict bool, reason escalationReason) readypr.Outcome {
	pr := o.pr
	read := w.checkedSnapshot(o, issue, initial.Number)
	outcome := readypr.Escalated
	observe := func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := read(ctx, repo, url)
		if err != nil {
			return s, err
		}
		if err := pr.verifyIdentity(s); err != nil {
			return s, err
		}
		switch {
		case s.IsMerged():
			outcome = readypr.Merged
		case s.IsClosed():
			outcome = readypr.Closed
		case conflict && !s.Conflicting():
			return s, errPRWriteBlocked
		}
		return s, nil
	}
	if conflict {
		writes := hostPRWrites()
		writes.snapshot = observe
		newConflictReporter(logger, writes)(ctx, pr, initial.HeadSHA, reason)
	} else if _, err := readPRSnapshot(ctx, pr, observe); err != nil {
		logger.Warn("could not confirm PR state after CI checkout failure", "err", err)
	}
	return outcome
}

func (w readyRepairWorker) authorizeSnapshot(ctx context.Context, pr publishedPR, issue github.Issue, s github.PRSnapshot) error {
	if err := verifyRepairClaim(ctx, w.claim, pr.repo, issue.Number, s); err != nil {
		return err
	}
	return w.authorize(ctx, issue)
}

func (w readyRepairWorker) checkedSnapshot(o *readyPRObserver, issue github.Issue, number int) func(context.Context, string, string) (github.PRSnapshot, error) {
	return func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := o.snapshot(ctx, repo, url)
		if err == nil && matchesLivePRSource(repo, number, o.branch, s) {
			err = w.authorizeSnapshot(ctx, o.pr, issue, s)
		}
		return s, err
	}
}

func (w readyRepairWorker) reportSnapshot(o *readyPRObserver, issue github.Issue, number int) func(context.Context, string, string) (github.PRSnapshot, error) {
	return reportSnapshot(o.snapshot, o.state, func(ctx context.Context, s github.PRSnapshot) (string, error) {
		if !matchesLivePRSource(o.repo, number, o.branch, s) {
			return s.HeadSHA, nil
		}
		listed, err := listedClaimHead(ctx, w.listedClaim, o.pr.repo, issue.Number, s)
		if err != nil {
			return "", err
		}
		return listed, w.authorize(ctx, issue)
	})
}

func (o *readyPRObserver) readRepairRequest(ctx context.Context, request readypr.Repair, read func(context.Context, string, string) (github.PRSnapshot, error)) (*github.PRSnapshot, readypr.Outcome, error) {
	s, err := readPRSnapshot(ctx, o.pr, read)
	if err != nil {
		if errors.Is(err, github.ErrUnverifiedClaim) {
			return nil, readypr.Escalated, err
		}
		return nil, "", err
	}
	if err := o.settleUpdate(ctx, s); err != nil {
		return nil, "", err
	}
	if err := o.pr.admit(s, o.state.expectedHead); err != nil {
		if terminal, ok := endedPR(err); ok {
			return nil, terminal.toPROutcome(), nil
		}
		var changed *github.HeadMismatchError
		if errors.As(err, &changed) && !o.state.isPreviousHead(s.HeadSHA) {
			o.state.externalHead, o.state.externalHeadBranch = s.HeadSHA, s.HeadRefName
			return nil, readypr.Escalated, err
		}
		return nil, "", err
	}
	if o.state.externalHead != "" || !o.state.isExpectedHead(request.Head) || !s.MergeableKnown() ||
		s.Conflicting() != request.Conflict || (!request.Conflict && request.Failed == nil) {
		return nil, "", nil
	}
	return &s, "", nil
}

func (w readyRepairWorker) recover(ctx context.Context, r *conflictRepairer, s github.PRSnapshot, request readypr.Repair, newLoop func() *reviewLoop) (conflictAction, error) {
	if request.Conflict {
		admit := func(ctx context.Context) error {
			pr := r.publication()
			fresh, err := readPRSnapshot(ctx, pr, r.snapshot)
			if err == nil {
				err = pr.admit(fresh, r.expectedHead)
			}
			return err
		}
		begin, replace := r.beginMerge, r.replaceMerge
		r.beginMerge = func(ctx context.Context, provider string, mc git.MergeCheck) (conflictMerge, error) {
			if err := admit(ctx); err != nil {
				return nil, err
			}
			return begin(ctx, provider, mc)
		}
		if replace != nil {
			r.replaceMerge = func(ctx context.Context, provider string, mc git.MergeCheck, rejected string) (conflictMerge, error) {
				if err := admit(ctx); err != nil {
					return nil, err
				}
				return replace(ctx, provider, mc, rejected)
			}
		}
		return resolvePublishedConflict(ctx, r.log(), r, w.reviewEnabled, w.draft, newLoop), nil
	}
	f, err := w.client.FailedCI(ctx, r.repo, s)
	if err != nil || f == nil || f.RunID != request.Failed.RunID || f.Attempt != request.Failed.Attempt {
		return conflictAction{}, err
	}
	path, err := w.ciPath(r.repo, s.Number)
	if err != nil {
		return conflictAction{}, err
	}
	return r.runCI(ctx, s, f, path, w.reviewEnabled, w.draft, newLoop, w.client)
}
