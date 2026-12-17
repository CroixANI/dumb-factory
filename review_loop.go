package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// needsHumanReviewLabel is applied to a Draft PR when automated review cannot
// reach an approval (rounds exhausted, reviewer error, or failed fix round).
const needsHumanReviewLabel = "needs-human-review"

// reviewOutcome is the terminal state of a Draft PR review/fix loop.
type reviewOutcome int

const (
	// reviewApproved means the reviewer approved and the PR was marked ready.
	reviewApproved reviewOutcome = iota
	// reviewEscalated means the PR was left as a Draft for human review.
	reviewEscalated
	// reviewCanceled means ctx was canceled before the loop finished.
	reviewCanceled
)

// String returns a human-readable name for the outcome.
func (o reviewOutcome) String() string {
	switch o {
	case reviewApproved:
		return "approved"
	case reviewEscalated:
		return "escalated"
	case reviewCanceled:
		return "canceled"
	}
	return fmt.Sprintf("reviewOutcome(%d)", int(o))
}

// reviewLoop holds everything needed to run the bounded Draft PR review/fix
// loop for one issue. GitHub and subprocess interactions are injected as
// functions so every branch can be unit-tested deterministically.
type reviewLoop struct {
	// repo is the GitHub repository in "owner/repo" format.
	repo string
	// repoRoot is the primary repository root used to resolve the review skill.
	repoRoot string
	// reviewerCfg is the enabled reviewer configuration.
	reviewerCfg *config.ReviewerConfig
	// issue is the issue being implemented.
	issue *github.Issue
	// prURL is the Draft pull request under review.
	prURL string
	// branch is the feature branch checked out in workDir.
	branch string
	// workDir is the issue worktree shared by reviewer and coder.
	workDir string
	// workflowPrompt is the original workflow_skill + issue prompt.
	workflowPrompt string
	// logger receives structured logs. Uses slog.Default() when nil.
	logger *slog.Logger

	// newReviewer returns the reviewer for the given round.
	newReviewer func(round int) runner.Reviewer
	// newCoder returns the coder used for the fix after the given round.
	newCoder func(round int) runner.Coder
	// comment posts a PR comment (runner.CommentPR).
	comment func(ctx context.Context, repo, prURL, body string) error
	// ready promotes a Draft PR (runner.ReadyPR).
	ready func(ctx context.Context, repo, prURL string) error
	// addLabel labels a PR (runner.AddPRLabel).
	addLabel func(ctx context.Context, repo, prURL, label string) error
	// push verifies the checkout and pushes fix commits (runner.PushBranch).
	push func(ctx context.Context, repo, workDir, branch string, logger *slog.Logger) error
	// verifyHead returns the commit that is both the clean local HEAD of
	// branch and the head of the open Draft PR (runner.VerifyReviewHead).
	verifyHead func(ctx context.Context, repo, workDir, branch, prURL string) (string, error)

	// conflicts, when non-nil, verifies that the published head merges
	// cleanly with refreshed main before each review handoff and before
	// Ready, and routes confirmed conflicts to the coder. Its prURL must be
	// the PR under review so repairs are pushed.
	conflicts *conflictRepairer

	// escalation is the reason of the last escalation, set by escalate.
	escalation escalationReason
	// writeFailed records a failed best-effort GitHub write (review comment,
	// escalation note or label), which makes an escalation an operational
	// failure rather than a normal handoff.
	writeFailed bool
}

// run executes up to EffectiveMaxRounds review rounds. It returns
// reviewApproved once the reviewer approves and the PR is marked ready,
// reviewEscalated when the PR is left as a Draft labeled needs-human-review,
// or reviewCanceled when ctx is canceled.
func (l *reviewLoop) run(ctx context.Context) reviewOutcome {
	logger := l.logger
	if logger == nil {
		logger = slog.Default()
	}
	var previousSHA string
	maxRounds := l.reviewerCfg.EffectiveMaxRounds()
	provider := runner.NormalizeReviewerProvider(l.reviewerCfg.EffectiveProvider(), l.reviewerCfg.EffectiveBinary())
	model := strings.TrimSpace(l.reviewerCfg.Model)

	for round := 1; round <= maxRounds; {
		rlog := logger.With("review_round", round, "max_rounds", maxRounds, "pr_url", l.prURL)
		if ctx.Err() != nil {
			return reviewCanceled
		}

		// Hand off for review only a head that merges cleanly with
		// refreshed main; a confirmed conflict goes back to the coder.
		if _, outcome, ok := l.gateConflicts(ctx, rlog, round, maxRounds); !ok {
			return outcome
		}

		// Bind the round to the published commit: the clean local HEAD must
		// be the head of the verified open Draft. After a fix this requires
		// the newly pushed SHA.
		headSHA, err := l.roundHead(ctx, rlog, previousSHA, time.Second, 2*time.Second, 4*time.Second)
		if ctx.Err() != nil {
			return reviewCanceled
		}
		if err != nil {
			rlog.Error("failed to verify published head before review", "err", err)
			return l.escalate(ctx, rlog, round, maxRounds, headUnverified)
		}
		previousSHA = headSHA
		rlog = rlog.With("head_sha", headSHA)

		reviewPrompt, err := buildReviewPrompt(l.repoRoot, l.reviewerCfg.EffectiveSkill(), l.issue, l.prURL, l.branch, round, maxRounds)
		if err == nil && provider == runner.ProviderAntigravity {
			reviewPrompt, err = agyReviewPrompt(ctx, l.workDir, reviewPrompt, l.issue.Body)
		}
		if ctx.Err() != nil {
			return reviewCanceled
		}
		if err != nil {
			rlog.Error("failed to build review prompt", "err", err)
			return l.escalate(ctx, rlog, round, maxRounds, promptFailed)
		}

		rlog.Info("starting PR review", "reviewer_provider", provider, "reviewer_model", model)
		res, err := l.newReviewer(round).Review(ctx, reviewPrompt, l.workDir)
		if err != nil {
			if ctx.Err() != nil {
				return reviewCanceled
			}
			rlog.Error("reviewer failed", "err", err)
			return l.escalate(ctx, rlog, round, maxRounds, reviewerFailed)
		}
		rlog.Info("review finished",
			"verdict", res.Verdict,
			"comments", len(res.Comments),
			"cost_usd", res.CostUSD,
			"duration_ms", res.DurationMS,
			"log_file", res.LogFile,
		)

		// The verdict only applies to headSHA. Local edits, a switched
		// branch or an external push during review invalidate it.
		if outcome, ok := l.checkHead(ctx, rlog, round, maxRounds, headSHA); !ok {
			return outcome
		}

		body := runner.FormatReviewComment(round, maxRounds, provider, model, headSHA, res.Verdict, res.Summary, toFindings(res.Comments))
		if err := l.comment(ctx, l.repo, l.prURL, body); err != nil {
			if ctx.Err() != nil {
				return reviewCanceled
			}
			rlog.Warn("failed to post review comment", "err", err)
			l.writeFailed = true
		}

		if res.Verdict == runner.VerdictApprove {
			// Main may have advanced during review. A repaired conflict
			// pushes a new head, which invalidates this approval.
			repaired, outcome, ok := l.gateConflicts(ctx, rlog, round, maxRounds)
			if !ok {
				return outcome
			}
			if repaired {
				rlog.Info("conflict with main repaired after approval; repeating review on the new head")
				continue
			}
			// Query GitHub again immediately before Ready so only an
			// approval of the current published head promotes the Draft.
			if outcome, ok := l.checkHead(ctx, rlog, round, maxRounds, headSHA); !ok {
				return outcome
			}
			if ctx.Err() != nil {
				return reviewCanceled
			}
			if err := l.ready(ctx, l.repo, l.prURL); err != nil {
				if ctx.Err() != nil {
					return reviewCanceled
				}
				rlog.Error("failed to mark PR ready for review", "err", err)
				return l.escalate(ctx, rlog, round, maxRounds, readyFailed)
			}
			rlog.Info("review approved; PR marked ready for review")
			return reviewApproved
		}

		if round == maxRounds {
			return l.escalate(ctx, rlog, round, maxRounds, roundsExhausted)
		}

		if outcome, ok := l.fix(ctx, rlog, round, maxRounds, res); !ok {
			return outcome
		}
		round++
	}
	// Unreachable: the final round always returns.
	return reviewEscalated
}

// gateConflicts runs the conflict gate when one is configured. It reports
// repaired=true when a conflict was resolved and pushed (a new head), and
// ok=false with the terminal outcome when the gate failed or was canceled.
func (l *reviewLoop) gateConflicts(ctx context.Context, logger *slog.Logger, round, maxRounds int) (bool, reviewOutcome, bool) {
	if l.conflicts == nil {
		return false, 0, true
	}
	switch l.conflicts.ensureClean(ctx, nil) {
	case gateClean:
		return false, 0, true
	case gateRepaired:
		return true, 0, true
	case gateCanceled:
		return false, reviewCanceled, false
	}
	return false, l.escalate(ctx, logger, round, maxRounds, l.conflicts.failure), false
}

// checkHead re-verifies that the clean local HEAD and the open Draft head are
// still reviewedSHA. It reports ok=true when they are; otherwise it escalates
// (or reports cancellation) and returns the terminal outcome.
func (l *reviewLoop) checkHead(ctx context.Context, logger *slog.Logger, round, maxRounds int, reviewedSHA string) (reviewOutcome, bool) {
	sha, err := l.verifyHead(ctx, l.repo, l.workDir, l.branch, l.prURL)
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	if err != nil {
		logger.Error("failed to re-verify published head after review", "err", err)
		return l.escalate(ctx, logger, round, maxRounds, headChanged), false
	}
	if sha != reviewedSHA {
		logger.Error("published head changed during review", "reviewed_sha", reviewedSHA, "current_sha", sha)
		return l.escalate(ctx, logger, round, maxRounds, headChanged), false
	}
	return 0, true
}

// fix runs the coder with the review findings on the current branch and
// pushes the resulting commits. It reports ok=true when the next round may
// start; otherwise it returns the terminal outcome.
func (l *reviewLoop) fix(ctx context.Context, logger *slog.Logger, round, maxRounds int, res *runner.ReviewResult) (reviewOutcome, bool) {
	fixPrompt := buildReviewFixPrompt(l.workflowPrompt, l.branch, l.prURL, round, maxRounds, res)
	logger.Info("running coder to address review findings", "branch", l.branch)
	resp, err := l.newCoder(round).Run(ctx, fixPrompt, l.workDir)
	if err != nil {
		if ctx.Err() != nil {
			return reviewCanceled, false
		}
		logger.Error("review fix coder run failed", "err", err)
		return l.escalate(ctx, logger, round, maxRounds, fixFailed), false
	}
	logger.Info("review fix coder finished",
		"status", resp.Status,
		"branch", deref(resp.Branch),
		"cost_usd", resp.CostUSD,
		"log_file", resp.LogFile,
		"summary", resp.Summary,
	)
	if resp.Status != "success" {
		return l.escalate(ctx, logger, round, maxRounds, fixIncomplete), false
	}
	if b := strings.TrimSpace(deref(resp.Branch)); b != "" && b != l.branch {
		return l.escalate(ctx, logger, round, maxRounds, wrongFixBranch), false
	}
	// push re-verifies that l.branch is still the clean checked-out branch
	// and that origin is l.repo before writing, even when the coder omitted
	// the branch in its response.
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	if err := l.push(ctx, l.repo, l.workDir, l.branch, logger); err != nil {
		if ctx.Err() != nil {
			return reviewCanceled, false
		}
		logger.Error("failed to push review fixes", "err", err)
		return l.escalate(ctx, logger, round, maxRounds, pushFailed), false
	}
	logger.Info("pushed review fixes", "branch", l.branch)
	return 0, true
}

// Only fixed messages may reach the public escalation comment. Keep command
// output, paths and coder responses in local logs.
type escalationReason string

const (
	promptFailed    escalationReason = "could not build the review prompt"
	reviewerFailed  escalationReason = "the reviewer failed"
	readyFailed     escalationReason = "the reviewer approved, but marking the PR ready failed"
	roundsExhausted escalationReason = "the reviewer still requests changes after the final round"
	fixFailed       escalationReason = "the coder could not address review findings"
	fixIncomplete   escalationReason = "the coder reported an unsuccessful fix"
	wrongFixBranch  escalationReason = "the coder reported an unexpected branch"
	pushFailed      escalationReason = "pushing review fixes failed"
	headUnverified  escalationReason = "the local commit could not be verified as the published Draft head"
	headChanged     escalationReason = "the branch or published head changed during review, so the reviewed commit is no longer current"
)

// escalate posts an escalation note, applies the needs-human-review label on
// a best-effort basis, and leaves the PR as a Draft.
func (l *reviewLoop) escalate(ctx context.Context, logger *slog.Logger, round, maxRounds int, reason escalationReason) reviewOutcome {
	note := fmt.Sprintf("## Automated review — escalated to human review (round %d/%d)\n\n"+
		"Automated review could not approve this pull request: %s.\n\n"+
		"The PR is left as a **Draft** and labeled `%s`. Please review it manually.\n",
		round, maxRounds, reason, needsHumanReviewLabel)
	l.escalation = reason
	if err := l.comment(ctx, l.repo, l.prURL, note); err != nil {
		logger.Warn("failed to post escalation comment", "err", err)
		l.writeFailed = true
	}
	if err := l.addLabel(ctx, l.repo, l.prURL, needsHumanReviewLabel); err != nil {
		logger.Warn("failed to add label", "label", needsHumanReviewLabel, "err", err)
		l.writeFailed = true
	}
	logger.Warn("review escalated to human; leaving Draft PR open", "reason", reason)
	return reviewEscalated
}

// handedOff reports whether the loop escalated only because the review round
// limit was reached and every review comment, the escalation note and the
// label were written: a normal human handoff without an operational failure.
func (l *reviewLoop) handedOff() bool {
	return l.escalation == roundsExhausted && !l.writeFailed
}

// toFindings converts reviewer comments to the formatter's finding type.
func toFindings(comments []runner.ReviewComment) []runner.ReviewFinding {
	out := make([]runner.ReviewFinding, 0, len(comments))
	for _, c := range comments {
		out = append(out, runner.ReviewFinding(c))
	}
	return out
}

// buildReviewPrompt reads the review skill from repoRoot and appends issue
// details, the PR URL, the branch, and round metadata.
func buildReviewPrompt(repoRoot, skillRel string, issue *github.Issue, prURL, branch string, round, maxRounds int) (string, error) {
	if issue == nil {
		return "", errors.New("build review prompt: nil issue")
	}
	skillPath := filepath.Join(repoRoot, skillRel)
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		return "", fmt.Errorf("read review skill file %s: %w", skillPath, err)
	}

	var sb strings.Builder
	sb.Write(skill)
	sb.WriteString("\n\n---\n\n")
	fmt.Fprintf(&sb, "## Review round %d/%d\n\n", round, maxRounds)
	fmt.Fprintf(&sb, "**Pull request:** %s\n\n", prURL)
	if branch != "" {
		fmt.Fprintf(&sb, "**Branch:** %s\n\n", branch)
	}
	writeIssueDetails(&sb, issue)
	return sb.String(), nil
}

// buildReviewFixPrompt extends the original workflow prompt with the
// reviewer's findings and instructions to fix them on the current branch.
func buildReviewFixPrompt(workflowPrompt, branch, prURL string, round, maxRounds int, res *runner.ReviewResult) string {
	var sb strings.Builder
	sb.WriteString(workflowPrompt)
	sb.WriteString("\n\n---\n\n")
	fmt.Fprintf(&sb, "## Review fix (after review round %d/%d)\n\n", round, maxRounds)
	fmt.Fprintf(&sb, "Your implementation is already committed on branch `%s` and published as Draft pull request %s. "+
		"An automated reviewer requested changes.\n\n", branch, prURL)
	sb.WriteString("**Instructions (override the branch-creation step of the workflow above):**\n\n")
	fmt.Fprintf(&sb, "- Stay on the current branch `%s`. Do NOT create, switch, or reset branches, and do NOT branch from `origin/main`.\n", branch)
	sb.WriteString("- Address every blocker listed below (and any other `request_changes` finding).\n")
	sb.WriteString("- Re-run all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`).\n")
	sb.WriteString("- Commit the fixes locally on the same branch with a clean working tree. Do NOT push or open a PR; the host pushes your commits.\n")
	fmt.Fprintf(&sb, "- Return the structured JSON response with `\"branch\": \"%s\"` and `\"prUrl\": null`.\n\n", branch)

	sb.WriteString("### Reviewer summary\n\n")
	if res != nil && strings.TrimSpace(res.Summary) != "" {
		sb.WriteString(strings.TrimSpace(res.Summary))
	} else {
		sb.WriteString("(no summary)")
	}
	sb.WriteString("\n\n### Reviewer comments\n\n")
	if res == nil || len(res.Comments) == 0 {
		sb.WriteString("(no individual comments)\n")
		return sb.String()
	}
	for _, c := range res.Comments {
		loc := strings.TrimSpace(c.File)
		if loc == "" {
			loc = "general"
		} else if c.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, c.Line)
		}
		sev := strings.TrimSpace(c.Severity)
		if sev == "" {
			sev = "info"
		}
		fmt.Fprintf(&sb, "- [%s] `%s`: %s\n", sev, loc, strings.TrimSpace(c.Comment))
	}
	return sb.String()
}

// writeIssueDetails appends the issue number, title, optional Milestone, and
// body in the same layout as buildPrompt.
func writeIssueDetails(sb *strings.Builder, issue *github.Issue) {
	fmt.Fprintf(sb, "## GitHub Issue #%d\n\n", issue.Number)
	fmt.Fprintf(sb, "**Title:** %s\n\n", issue.Title)
	if ms := strings.TrimSpace(issue.MilestoneTitle()); ms != "" {
		fmt.Fprintf(sb, "**Milestone:** %s\n\n", ms)
	}
	fmt.Fprintf(sb, "**Body:**\n\n%s\n", issue.Body)
}

// roundHead tolerates a stale GitHub read after a fix push only while the
// PR still reports the last reviewed SHA and the local fix stays unchanged.
func (l *reviewLoop) roundHead(ctx context.Context, logger *slog.Logger, previous string, delays ...time.Duration) (string, error) {
	var expected string
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		sha, err := l.verifyHead(ctx, l.repo, l.workDir, l.branch, l.prURL)
		if err == nil {
			if expected != "" && sha != expected {
				return "", fmt.Errorf("review fix changed during verification: expected %s, got %s", expected, sha)
			}
			return sha, nil
		}
		var mismatch *runner.HeadMismatchError
		if previous == "" || attempt >= len(delays) || !errors.As(err, &mismatch) || mismatch.Published != previous ||
			(expected != "" && mismatch.Local != expected) {
			return "", err
		}
		expected = mismatch.Local
		delay := delays[attempt]
		logger.Info("PR still reports previous review head; retrying verification", "previous_sha", previous, "expected_sha", expected, "delay", delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}
