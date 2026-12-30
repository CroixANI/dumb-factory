package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"

	"dumb-factory/internal/config"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

func (s *ResumeStep) preservedFixPush() ResumeFixPush {
	p := ResumeFixPush{Worktrees: s.Worktrees, Git: s.Git, Config: s.Config, Logger: s.Logger}
	if s.approve != nil {
		p.approve = func(ctx context.Context) error { return s.approve(ctx, roleFix) }
	}
	return p
}

func usableFixChecks(rec store.ReviewRecord, declared []config.Check) bool {
	return reflect.DeepEqual(rec.FixChecks, storedFixChecks(rec.FixSHA, declared))
}

func (p ResumeFixPush) declaredChecks() []config.Check {
	if p.Config == nil {
		return nil
	}
	return p.Config.Repository.DeclaredChecks()
}

func (p ResumeFixPush) logger() *slog.Logger {
	if p.Logger == nil {
		return slog.Default()
	}
	return p.Logger
}

func (p ResumeFixPush) requireCheckResult(ctx context.Context, az ResumeAuthorization, records resumeFixPushStore) (ResumeAuthorization, error) {
	rec := az.Record
	declared := p.declaredChecks()
	if len(declared) == 0 {
		return az, nil
	}
	logger := p.logger().With("pr", rec.PR, "branch", rec.Branch, "fix_sha", rec.FixSHA)
	if usableFixChecks(rec, declared) {
		logger.Info("the preserved fix has a saved check result for its SHA and the declared checks; no check runs before the push")
		return az, nil
	}
	logger.Info("the preserved fix has no saved check result for its SHA and the declared checks; running setup and the checks at that SHA before the push")
	if err := p.recheck(ctx, logger, rec); err != nil {
		return ResumeAuthorization{}, err
	}
	rec.FixChecks = storedFixChecks(rec.FixSHA, declared)
	saved, err := records.Save(rec)
	if err != nil {
		return ResumeAuthorization{}, fmt.Errorf("save the check result of the preserved fix: %w", err)
	}
	logger.Info("host checks passed on the preserved fix; the result is saved in the review record", "checked_sha", rec.FixSHA)
	az.Record = saved
	return az, nil
}

func (p ResumeFixPush) recheck(ctx context.Context, logger *slog.Logger, rec store.ReviewRecord) error {
	if err := shutdown.Admit(ctx); err != nil {
		return fmt.Errorf("the checks of the preserved fix did not start: %w", err)
	}
	name := fmt.Sprintf("resume-pr-%d-checks", rec.PR)
	path, err := p.Worktrees.PrepareDetached(ctx, name, rec.FixSHA)
	if err != nil {
		return fmt.Errorf("prepare a detached worktree at the preserved fix: %w", err)
	}
	defer func() {
		if err := p.Worktrees.CleanupNamed(name); err != nil {
			logger.Warn("could not remove the detached worktree of the preserved fix checks", "worktree", path, "err", err)
		}
	}()
	verify := func(ctx context.Context) error {
		return p.Worktrees.VerifyDetachedWorktree(ctx, path, p.Config.Repo, rec.FixSHA)
	}
	if err := runSetupCommands(ctx, logger, p.Config.Repository, path, verify, p.approve); err != nil {
		return fmt.Errorf("withholding the preserved fix: setup before its checks: %w", err)
	}
	checks := &hostChecks{repository: p.Config.Repository, logger: logger, dir: path, approve: p.approve,
		verifyCheckout: func(ctx context.Context, head string) error {
			return p.Worktrees.VerifyDetachedWorktree(ctx, path, p.Config.Repo, head)
		}}
	failure, err := checks.run(ctx, rec.FixSHA)
	if err != nil {
		return fmt.Errorf("withholding the preserved fix: %w", err)
	}
	if failure != nil {
		logger.Error("withholding the preserved fix: a host check failed; no check repair starts and the record and the preserved ref stay",
			"check", failure.check.Name, "preserved_ref", rec.PreservedFixRef)
		return fmt.Errorf("%w: check %q failed on the preserved fix %s and takes no check repair: %w",
			errChecksFailed, failure.check.Name, rec.FixSHA, failure.result.Err())
	}
	return nil
}
