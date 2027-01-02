package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

var errAppServerReview = errors.New("unverified Codex App Server review")

type appServerRevision struct {
	repo, dir, branch     string
	base, mergeBase, head string
	procedureDigest       string
	pr, issue, round      int
}

func (a reviewAssignment) prepareAppServer(ctx context.Context) (preparedReview, error) {
	repo, pr, err := github.ParsePRURL(a.prURL)
	if err != nil {
		return preparedReview{}, err
	}
	if a.issue == nil || a.issue.Number <= 0 || a.round <= 0 || a.maxRounds < a.round {
		return preparedReview{}, fmt.Errorf("%w: missing review identity", errAppServerReview)
	}
	review, procedure, err := resolveReviewPrompt(a.logger, a.repoRoot, a.skill, a.issue, a.prURL, a.branch, a.round, a.maxRounds)
	if err != nil {
		return preparedReview{}, err
	}
	pinned, err := a.pinReview(ctx, review)
	if err != nil {
		return preparedReview{}, err
	}
	revision := &appServerRevision{repo: repo, dir: a.workDir, branch: a.branch, base: pinned.Base, mergeBase: pinned.MergeBase, head: pinned.Head,
		procedureDigest: contentDigest(procedure), pr: pr, issue: a.issue.Number, round: a.round}
	prompt := prompts.AppServerReview{Assignment: pinned.Render(), MergeBase: pinned.MergeBase, Head: pinned.Head}.Render()
	return preparedReview{prompt: prompt, head: pinned.Head, appServer: revision}, nil
}

func (p preparedReview) appServerAttempt(agent config.AgentConfig, root, child, run string) (codex.Attempt, error) {
	r := p.appServer
	if r == nil || agent.EffectiveProvider() != runner.ProviderCodex {
		return codex.Attempt{}, fmt.Errorf("%w: missing verified revision", errAppServerReview)
	}
	scope := store.AttemptScope{Repository: r.repo, Issue: r.issue, Run: run, Role: workerReviewer, Round: r.round, Base: r.base, Head: r.head}
	settings := codex.Settings{Model: strings.TrimSpace(agent.Model), Effort: strings.TrimSpace(agent.Effort)}
	return codex.Attempt{Executable: agent.EffectiveBinary(), Dir: r.dir, Root: root, Child: child, Scope: scope, Settings: settings, SkillDigest: r.procedureDigest}, nil
}

func contentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func (p preparedReview) reviewAppServer(ctx context.Context, attempt codex.Attempt, run codexRun) (*runner.ReviewResult, error) {
	r := p.appServer
	if r == nil || run == nil || !r.assigned(attempt) {
		return nil, &runner.NotStartedError{Err: fmt.Errorf("%w: attempt does not match the verified revision", errAppServerReview)}
	}
	if err := verifyPinnedReviewCheckout(ctx, r.dir, r.branch, r.head); err != nil {
		return nil, &runner.NotStartedError{Err: errors.Join(err, ctx.Err())}
	}
	attempt.BeforeTurn = r.admitTurn
	turn, err := tracedCodexAttempt(ctx, stepReview, attempt, p.prompt, run)
	if err != nil {
		return nil, err
	}
	return r.accept(ctx, turn.Submission)
}

func (r *appServerRevision) admitTurn(ctx context.Context) error {
	if err := r.verifyCheckout(ctx); err != nil {
		return err
	}
	return shutdown.Admit(ctx)
}

func (r *appServerRevision) verifyCheckout(ctx context.Context) error {
	if err := verifyPinnedReviewCheckout(ctx, r.dir, r.branch, r.head); err != nil {
		return fmt.Errorf("%w: %w", errAppServerReview, err)
	}
	return nil
}

func (r *appServerRevision) assigned(a codex.Attempt) bool {
	want := store.AttemptScope{Repository: r.repo, Issue: r.issue, Run: a.Scope.Run, Role: workerReviewer, Round: r.round, Base: r.base, Head: r.head}
	return a.Scope == want && a.Dir == r.dir && a.SkillDigest == r.procedureDigest
}

func (r *appServerRevision) accept(ctx context.Context, s runner.Submission) (*runner.ReviewResult, error) {
	if s.Coder != nil || s.Review == nil {
		return nil, fmt.Errorf("%w: submission is not a review verdict", errAppServerReview)
	}
	result, err := revalidateVerdict(s.Review)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAppServerReview, err)
	}
	if err := r.verifyCheckout(ctx); err != nil {
		return nil, err
	}
	result.BaseSHA = r.base
	return result, nil
}

func revalidateVerdict(review *runner.ReviewResult) (*runner.ReviewResult, error) {
	arguments, err := json.Marshal(runner.ReviewResult{Verdict: review.Verdict, Summary: review.Summary, Comments: review.Comments})
	if err != nil {
		return nil, err
	}
	tool, err := runner.SubmissionToolForRole(workerReviewer)
	if err != nil {
		return nil, err
	}
	parsed, err := tool.Parse(tool.Name(), arguments)
	if err != nil {
		return nil, err
	}
	return parsed.Review, nil
}
