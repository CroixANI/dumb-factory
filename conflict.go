package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"dumb-factory/internal/runner"
)

const (
	// maxConflictRepairs bounds the coder runs that integrate main into one
	// branch. It is separate from the review round limit.
	maxConflictRepairs = 3
	// mergeCheckAttempts bounds consecutive failed merge checks (fetch or
	// merge-tree errors) before the gate gives up.
	mergeCheckAttempts = 3
	// mergeCheckRetryDelay is the first delay between failed merge checks; it
	// grows linearly with the attempt.
	mergeCheckRetryDelay = 5 * time.Second
)

// Public escalation reasons for conflict handling. Like the review reasons
// they are fixed strings; command output stays in local logs.
const (
	conflictCheckFailed      escalationReason = "mergeability against main could not be verified"
	conflictRepairsExhausted escalationReason = "merge conflicts with main remain after the automated repair limit"
	conflictRepairFailed     escalationReason = "the coder could not resolve merge conflicts with main"
	conflictAmbiguous        escalationReason = "the conflict resolution needs human judgment"
	conflictUnsafe           escalationReason = "the branch or pull request changed outside dumb-factory, so conflicts with main need a human"
	conflictDraftFailed      escalationReason = "returning the conflicting PR to Draft failed"
	conflictPushFailed       escalationReason = "pushing the conflict resolution failed"
)

// gateResult is the outcome of conflictRepairer.ensureClean.
type gateResult int

const (
	// gateClean means the current head merges cleanly with refreshed main
	// and nothing was changed.
	gateClean gateResult = iota
	// gateRepaired means one or more conflicts were resolved by the coder and
	// the resulting head merges cleanly. When prURL is set the new head was
	// pushed, which invalidates any earlier review approval.
	gateRepaired
	// gateCanceled means ctx was canceled.
	gateCanceled
	// gateFailed means the gate could not reach a clean head; failure holds
	// the public reason.
	gateFailed
)

// String returns a human-readable name for the result.
func (g gateResult) String() string {
	switch g {
	case gateClean:
		return "clean"
	case gateRepaired:
		return "repaired"
	case gateCanceled:
		return "canceled"
	case gateFailed:
		return "failed"
	}
	return fmt.Sprintf("gateResult(%d)", int(g))
}

// conflictRepairer verifies that the branch checked out in workDir merges
// cleanly with refreshed origin/main and routes confirmed conflicts back to
// the coder, which integrates main locally on the same branch. The host
// verifies the resolution and pushes it normally (never forced) when the
// branch is already published. One repairer is shared by every gate of a
// branch, so its repair budget spans publication, review and merge waiting.
// It is not safe for concurrent use.
type conflictRepairer struct {
	// repo is the configured GitHub repository ("owner/repo").
	repo string
	// workDir is the worktree with branch checked out.
	workDir string
	// branch is the verified feature branch.
	branch string
	// prURL is the published PR; empty before publication (no push then).
	prURL string
	// subject describes the work in the coder prompt.
	subject string
	// workflowPrompt is the original workflow prompt prepended for context.
	workflowPrompt string
	// maxRepairs bounds coder runs; zero uses maxConflictRepairs.
	maxRepairs int
	// retryDelay is the base delay between failed checks; zero uses
	// mergeCheckRetryDelay.
	retryDelay time.Duration
	// logger receives structured logs. Uses slog.Default() when nil.
	logger *slog.Logger

	// repairs counts coder runs so far.
	repairs int
	// head is the last verified local head (after a check or repair).
	head string
	// failure is the public reason of the last gateFailed result.
	failure escalationReason

	// syncMain refreshes origin/main (runner.SyncOriginMain).
	syncMain func(ctx context.Context, workDir string) error
	// check runs the merge check of headRef (runner.CheckMerge).
	check func(ctx context.Context, workDir, headRef string) (runner.MergeCheck, error)
	// verifyCheckout verifies the clean branch checkout (runner.VerifyCheckout).
	verifyCheckout func(ctx context.Context, workDir, repo, branch string) (runner.VerifiedCheckout, error)
	// verifyRemote verifies that prURL is still the factory PR at head before
	// the branch is changed. Nil skips the check.
	verifyRemote func(ctx context.Context, repo, prURL, branch, head string) error
	// verifyResolution checks the coder's resolution
	// (runner.VerifyConflictResolution).
	verifyResolution func(ctx context.Context, workDir, oldHead, base, newHead string) error
	// push publishes the resolution without force (runner.PushBranch).
	push func(ctx context.Context, repo, workDir, branch string, logger *slog.Logger) error
	// newCoder returns the coder for the given repair attempt.
	newCoder func(attempt int) runner.Coder
	// sleep waits d or until ctx is done; defaults to sleepCtx.
	sleep func(ctx context.Context, d time.Duration) error
}

func (r *conflictRepairer) log() *slog.Logger {
	if r.logger == nil {
		return slog.Default()
	}
	return r.logger
}

func (r *conflictRepairer) budget() int {
	if r.maxRepairs > 0 {
		return r.maxRepairs
	}
	return maxConflictRepairs
}

func (r *conflictRepairer) fail(reason escalationReason) gateResult {
	r.failure = reason
	return gateFailed
}

// ensureClean checks the current head against refreshed main and repairs
// confirmed conflicts until the head merges cleanly, the repair budget is
// exhausted, a step fails or ctx is canceled. A clean branch that is merely
// behind main needs no repair. beforeRepair, when non-nil, runs once before
// the first repair of this call (for example to return a Ready PR to Draft);
// its error stops the gate with the returned reason.
func (r *conflictRepairer) ensureClean(ctx context.Context, beforeRepair func(ctx context.Context) escalationReason) gateResult {
	logger := r.log()
	repaired := false
	for {
		mc, res := r.checkWithRetry(ctx)
		if res != gateClean {
			return res
		}
		if !mc.Conflict {
			if repaired {
				logger.Info("conflict resolution merges cleanly with origin/main", "head", mc.HeadSHA, "base", mc.BaseSHA)
				return gateRepaired
			}
			logger.Debug("branch merges cleanly with origin/main", "head", mc.HeadSHA, "base", mc.BaseSHA)
			return gateClean
		}
		logger.Warn("confirmed merge conflict with origin/main", "branch", r.branch,
			"head", mc.HeadSHA, "base", mc.BaseSHA, "repairs", r.repairs, "max_repairs", r.budget())
		if r.repairs >= r.budget() {
			logger.Error("conflict repair budget exhausted", "repairs", r.repairs)
			return r.fail(conflictRepairsExhausted)
		}
		// Guard against concurrent edits before any write (including the
		// Draft conversion): only repair the head the factory published.
		if res := r.verifyPublishedHead(ctx, mc.HeadSHA); res != gateClean {
			return res
		}
		if beforeRepair != nil && !repaired {
			reason := beforeRepair(ctx)
			if ctx.Err() != nil {
				return gateCanceled
			}
			if reason != "" {
				return r.fail(reason)
			}
		}
		r.repairs++
		if res := r.repair(ctx, mc); res != gateRepaired {
			return res
		}
		repaired = true
	}
}

// checkWithRetry verifies the local checkout, refreshes origin/main and runs
// the merge check for the exact local head, retrying failures with a
// bounded, growing delay. It returns gateClean with the check on success.
func (r *conflictRepairer) checkWithRetry(ctx context.Context) (runner.MergeCheck, gateResult) {
	logger := r.log()
	delay := r.retryDelay
	if delay <= 0 {
		delay = mergeCheckRetryDelay
	}
	sleep := r.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	for attempt := 1; ; attempt++ {
		mc, err := r.checkOnce(ctx)
		if ctx.Err() != nil {
			return runner.MergeCheck{}, gateCanceled
		}
		if err == nil {
			r.head = mc.HeadSHA
			return mc, gateClean
		}
		if attempt >= mergeCheckAttempts {
			logger.Error("merge check failed; giving up", "attempts", attempt, "err", err)
			return runner.MergeCheck{}, r.fail(conflictCheckFailed)
		}
		logger.Warn("merge check failed; retrying", "attempt", attempt, "err", err, "wait", (delay * time.Duration(attempt)).String())
		if sleep(ctx, delay*time.Duration(attempt)) != nil {
			return runner.MergeCheck{}, gateCanceled
		}
	}
}

// checkOnce performs one verified merge check of the local branch head.
func (r *conflictRepairer) checkOnce(ctx context.Context) (runner.MergeCheck, error) {
	co, err := r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
	if err != nil {
		return runner.MergeCheck{}, fmt.Errorf("verify checkout: %w", err)
	}
	if err := r.syncMain(ctx, r.workDir); err != nil {
		return runner.MergeCheck{}, err
	}
	mc, err := r.check(ctx, r.workDir, co.HeadSHA)
	if err != nil {
		return runner.MergeCheck{}, err
	}
	if mc.HeadSHA != co.HeadSHA {
		return runner.MergeCheck{}, fmt.Errorf("checked head %s is not the local head %s", mc.HeadSHA, co.HeadSHA)
	}
	return mc, nil
}

// verifyPublishedHead checks that the published PR (if any) is still the
// factory PR at head. It returns gateClean when the branch may be changed.
func (r *conflictRepairer) verifyPublishedHead(ctx context.Context, head string) gateResult {
	if r.prURL == "" || r.verifyRemote == nil {
		return gateClean
	}
	if err := r.verifyRemote(ctx, r.repo, r.prURL, r.branch, head); err != nil {
		if ctx.Err() != nil {
			return gateCanceled
		}
		r.log().Error("PR no longer matches the local head; not repairing", "head", head, "err", err)
		return r.fail(conflictUnsafe)
	}
	return gateClean
}

// repair runs the coder to integrate mc.BaseSHA into the branch, verifies the
// resolution and pushes it when the branch is published. The caller verifies
// the published head first (verifyPublishedHead).
func (r *conflictRepairer) repair(ctx context.Context, mc runner.MergeCheck) gateResult {
	logger := r.log().With("repair_attempt", r.repairs, "max_repairs", r.budget())
	prompt := buildConflictPrompt(r.workflowPrompt, r.subject, r.branch, r.prURL, mc, r.repairs, r.budget())
	logger.Info("running coder to integrate origin/main", "branch", r.branch, "base", mc.BaseSHA)
	resp, err := r.newCoder(r.repairs).Run(ctx, prompt, r.workDir)
	if err != nil {
		if ctx.Err() != nil {
			return gateCanceled
		}
		logger.Error("conflict repair coder run failed", "err", err)
		return r.fail(conflictRepairFailed)
	}
	logger.Info("conflict repair coder finished", "status", resp.Status, "branch", deref(resp.Branch),
		"cost_usd", resp.CostUSD, "log_file", resp.LogFile, "summary", resp.Summary)
	if resp.Status != "success" {
		return r.fail(conflictAmbiguous)
	}
	if b := strings.TrimSpace(deref(resp.Branch)); b != "" && b != r.branch {
		logger.Error("conflict repair reported an unexpected branch", "reported", b)
		return r.fail(wrongFixBranch)
	}
	if ctx.Err() != nil {
		return gateCanceled
	}
	co, err := r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
	if err != nil {
		if ctx.Err() != nil {
			return gateCanceled
		}
		logger.Error("checkout invalid after conflict repair", "err", err)
		return r.fail(conflictUnsafe)
	}
	if err := r.verifyResolution(ctx, r.workDir, mc.HeadSHA, mc.BaseSHA, co.HeadSHA); err != nil {
		if ctx.Err() != nil {
			return gateCanceled
		}
		logger.Error("refusing conflict resolution", "new_head", co.HeadSHA, "err", err)
		if errors.Is(err, runner.ErrUnsafeResolution) {
			return r.fail(conflictAmbiguous)
		}
		return r.fail(conflictCheckFailed)
	}
	r.head = co.HeadSHA
	if r.prURL == "" {
		logger.Info("conflict resolved locally before publication", "new_head", co.HeadSHA)
		return gateRepaired
	}
	if err := r.push(ctx, r.repo, r.workDir, r.branch, logger); err != nil {
		if ctx.Err() != nil {
			return gateCanceled
		}
		logger.Error("failed to push conflict resolution", "err", err)
		return r.fail(conflictPushFailed)
	}
	logger.Info("pushed conflict resolution", "branch", r.branch, "new_head", co.HeadSHA)
	return gateRepaired
}

// buildConflictPrompt asks the coder to merge the checked base commit into the
// current branch, preserving both sides' independent edits.
func buildConflictPrompt(workflowPrompt, subject, branch, prURL string, mc runner.MergeCheck, attempt, maxAttempts int) string {
	var sb strings.Builder
	if strings.TrimSpace(workflowPrompt) != "" {
		sb.WriteString(workflowPrompt)
		sb.WriteString("\n\n---\n\n")
	}
	fmt.Fprintf(&sb, "## Merge conflict repair (attempt %d/%d)\n\n", attempt, maxAttempts)
	if s := strings.TrimSpace(subject); s != "" {
		fmt.Fprintf(&sb, "**Work:** %s\n\n", s)
	}
	fmt.Fprintf(&sb, "Branch `%s` (head `%s`) conflicts with `origin/main` at `%s`.", branch, mc.HeadSHA, mc.BaseSHA)
	if prURL != "" {
		fmt.Fprintf(&sb, " It is published as pull request %s.", prURL)
	}
	sb.WriteString("\n\n**Instructions (override the branch-creation step of any workflow above):**\n\n")
	fmt.Fprintf(&sb, "- Stay on branch `%s`. Do NOT create, switch, reset, rebase or amend; do NOT rewrite history.\n", branch)
	fmt.Fprintf(&sb, "- Integrate main locally with a merge commit: `git merge --no-ff --no-edit %s`. Do NOT run `git fetch`.\n", mc.BaseSHA)
	sb.WriteString("- Resolve every conflict so that both sides' independent changes survive. For example, when both sides mark different OpenSpec tasks complete (`- [x]`), keep every completion.\n")
	sb.WriteString("- If a correct resolution needs human judgment, run `git merge --abort` and return `\"status\": \"failed\"` with the reason.\n")
	sb.WriteString("- Re-run all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`) and fix failures caused by the merge.\n")
	sb.WriteString("- Commit the merge on the same branch and leave a clean working tree. Do NOT push or open a PR; the host verifies and pushes.\n")
	fmt.Fprintf(&sb, "- Return the structured JSON response with `\"branch\": \"%s\"` and `\"prUrl\": null`.\n", branch)
	return sb.String()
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

// newHostRepairer wires a conflictRepairer to host git, gh and coder runs.
func newHostRepairer(repo, workDir, branch, subject, workflowPrompt string, logger *slog.Logger, newCoder func(attempt int) runner.Coder) *conflictRepairer {
	return &conflictRepairer{
		repo:           repo,
		workDir:        workDir,
		branch:         branch,
		subject:        subject,
		workflowPrompt: workflowPrompt,
		logger:         logger,
		syncMain: func(ctx context.Context, dir string) error {
			return runner.SyncOriginMain(ctx, dir, logger)
		},
		check:          runner.CheckMerge,
		verifyCheckout: runner.VerifyCheckout,
		verifyRemote: func(ctx context.Context, repo, prURL, branch, head string) error {
			_, err := runner.VerifyPR(ctx, prURL, runner.PRExpectation{Repo: repo, Branch: branch, HeadSHA: head})
			return err
		},
		verifyResolution: runner.VerifyConflictResolution,
		push:             runner.PushBranch,
		newCoder:         newCoder,
	}
}

// escalateConflict reports on prURL that automated conflict handling stopped
// and labels it needs-human-review. It reports whether both writes succeeded.
func escalateConflict(ctx context.Context, logger *slog.Logger, repo, prURL string, reason escalationReason,
	comment func(ctx context.Context, repo, prURL, body string) error,
	addLabel func(ctx context.Context, repo, prURL, label string) error,
) bool {
	note := fmt.Sprintf("## Merge conflict — escalated to human review\n\n"+
		"dumb-factory stopped automated conflict handling: %s.\n\n"+
		"The branch was not modified further and is labeled `%s`. Please resolve it manually.\n",
		reason, needsHumanReviewLabel)
	ok := true
	if err := comment(ctx, repo, prURL, note); err != nil {
		logger.Warn("failed to post conflict escalation comment", "err", err)
		ok = false
	}
	if err := addLabel(ctx, repo, prURL, needsHumanReviewLabel); err != nil {
		logger.Warn("failed to add label", "label", needsHumanReviewLabel, "err", err)
		ok = false
	}
	logger.Warn("conflict handling escalated to human", "pr_url", prURL, "reason", reason)
	return ok
}
