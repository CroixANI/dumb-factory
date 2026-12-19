package release

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// archive reuses an open archive PR for ms or creates one via the archive
// coder, then waits for it to merge or close.
func (m *Reconciler) archive(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, pr github.ArchivePR, changes []string, resume delivery.ArchiveResumeFunc) (runner.PROutcome, error) {
	// One run covers the archive coder, its conflict repairs and the merge
	// wait, correlated through ctx.
	tr := m.tele.BeginArchive(ms, changes)
	outcome, err := m.archiveRun(tr.Context(ctx), tr, logger, ms, pr, changes, resume)
	tr.Finish(outcome, err)
	return outcome, err
}

// archiveRun archives changes and waits for the archive PR to merge.
func (m *Reconciler) archiveRun(ctx context.Context, tr *delivery.ArchiveTrace, logger *slog.Logger, ms github.MilestoneInfo, pr github.ArchivePR, changes []string, resume delivery.ArchiveResumeFunc) (runner.PROutcome, error) {
	if pr.Number != 0 {
		logger.Info("lifecycle: reusing open archive PR", "pr_url", pr.URL)
	} else {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		logger.Info("lifecycle: archiving active OpenSpec changes", "changes", changes)
		published, err := m.ops.runArchive(ctx, ms, changes, resume)
		if err != nil {
			return "", err
		}
		pr = published
		logger.Info("lifecycle: archive PR ready", "pr_url", pr.URL)
	}
	tr.Published(pr)
	endWait := tr.WaitMerge()
	outcome := m.ops.waitForMerge(ctx, pr)
	endWait(outcome)
	logger.Info("lifecycle: archive PR wait completed", "pr_url", pr.URL, "outcome", outcome)
	return outcome, nil
}

// archiveResume returns the post-pause recheck for ms. It refreshes the
// Milestone eligibility, looks for an open archive PR and re-resolves the
// referenced changes on a refreshed origin/main, adding new references to
// *referenced so the final closure checks cover them. Transient failures are
// retried after the poll interval so the retained worktree is not discarded.
func (m *Reconciler) archiveResume(logger *slog.Logger, ms github.MilestoneInfo, referenced *[]string) delivery.ArchiveResumeFunc {
	return func(ctx context.Context) (delivery.ArchiveResumePlan, error) {
		for {
			plan, err := m.resumePlan(ctx, ms, referenced)
			switch {
			case err == nil:
				return plan, nil
			case ctx.Err() != nil:
				return delivery.ArchiveResumePlan{}, ctx.Err()
			case errors.Is(err, errMilestoneIneligible), errors.Is(err, github.ErrArchivePRIdentity):
				return delivery.ArchiveResumePlan{}, err
			}
			wait := m.poll
			if wait <= 0 {
				wait = time.Second
			}
			logger.Warn("lifecycle: could not recheck milestone after quota pause; retrying", "err", err, "wait", wait.String())
			if err := sleepCtx(ctx, wait); err != nil {
				return delivery.ArchiveResumePlan{}, err
			}
		}
	}
}

// resumePlan performs one post-pause recheck of ms for archiveResume.
func (m *Reconciler) resumePlan(ctx context.Context, ms github.MilestoneInfo, referenced *[]string) (delivery.ArchiveResumePlan, error) {
	fresh, issues, pr, err := m.refreshArchiveMilestone(ctx, ms, false)
	if err != nil {
		return delivery.ArchiveResumePlan{}, err
	}
	*referenced = unionStrings(*referenced, milestoneChangeReferences(fresh, issues))
	if pr.Number == 0 {
		pr, err = m.ops.findArchivePR(ctx, ms.Number)
		if err != nil {
			return delivery.ArchiveResumePlan{}, fmt.Errorf("find open archive PR: %w", err)
		}
	}
	if pr.Number != 0 {
		return delivery.ArchiveResumePlan{OpenPR: pr}, nil
	}
	active, err := m.existingChanges(ctx, *referenced)
	if err != nil {
		return delivery.ArchiveResumePlan{}, err
	}
	return delivery.ArchiveResumePlan{Changes: active}, nil
}

// sleepCtx waits d or until ctx is done and returns ctx.Err() in that case.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
