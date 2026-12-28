package release

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
)

func (m *Reconciler) archive(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, pr github.ArchivePR, changes []string, resume delivery.ArchiveResumeFunc) (*delivery.ArchiveTrace, delivery.PROutcome, error) {
	tr := m.tele.BeginArchive(ms, changes)
	outcome, err := m.archiveRun(tr.Context(ctx), tr, logger, ms, pr, changes, resume)
	tr.Finish(outcome, err)
	return tr, outcome, err
}

func (m *Reconciler) archiveRun(ctx context.Context, tr *delivery.ArchiveTrace, logger *slog.Logger, ms github.MilestoneInfo, pr github.ArchivePR, changes []string, resume delivery.ArchiveResumeFunc) (delivery.PROutcome, error) {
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
	if shutdown.SchedulingStopped(ctx) && ctx.Err() == nil {
		logger.Info("lifecycle: archive PR open during shutdown; skipping the merge wait; the next start monitors it", "pr_url", pr.URL)
		return delivery.PRCanceled, nil
	}
	endWait := tr.WaitMerge()
	outcome := m.ops.waitForMerge(ctx, pr)
	endWait(outcome)
	logger.Info("lifecycle: archive PR wait completed", "pr_url", pr.URL, "outcome", outcome)
	return outcome, nil
}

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
