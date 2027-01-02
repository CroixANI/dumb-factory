package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

var errAppServerReview = errors.New("unverified Codex App Server review")

var errAppServerRevision = fmt.Errorf("%w: App Server review revision changed or unverified", errPRWriteBlocked)

var errAppServerDeadline = errors.New("review deadline exceeded for Codex App Server")

type appServerReviewer func(context.Context, preparedReview) (*runner.ReviewResult, error)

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

func (p preparedReview) runAppServer(ctx context.Context, prURL string, snapshot snapshotReader, review appServerReviewer) (*runner.ReviewResult, error) {
	r := p.appServer
	if review == nil || snapshot == nil {
		return nil, &runner.NotStartedError{Err: fmt.Errorf("%w: App Server review unavailable", errAppServerReview)}
	}
	if repo, number, err := github.ParsePRURL(prURL); err != nil || !strings.EqualFold(repo, r.repo) || number != r.pr {
		return nil, &runner.NotStartedError{Err: fmt.Errorf("%w: pull request does not match the verified revision", errAppServerReview)}
	}
	if err := r.verifyPublished(ctx, prURL, snapshot); err != nil {
		return nil, err
	}
	result, err := review(ctx, p)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("%w: missing verdict", errAppServerReview)
	}
	if err := r.verifyPublished(ctx, prURL, snapshot); err != nil {
		return nil, err
	}
	result.BaseSHA, result.BaseMayAdvance = r.base, false
	return result, nil
}

func (r *appServerRevision) verifyPublished(ctx context.Context, prURL string, snapshot snapshotReader) error {
	pr := publishedPR{repo: r.repo, url: prURL, branch: r.branch, draft: true}
	snap, err := readPRSnapshot(ctx, pr, snapshot)
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("%w: %w", errAppServerRevision, errors.Join(ctx.Err(), context.Cause(ctx)))
	case err != nil && unreadPR(err):
		return fmt.Errorf("%w: %w: %w", errAppServerRevision, errPRUnread, err)
	case err != nil:
		return fmt.Errorf("%w: %w", errAppServerRevision, err)
	}
	if err := pr.verifyIdentity(snap); err != nil {
		return fmt.Errorf("%w: %w", errAppServerRevision, err)
	}
	if snap.IsMerged() || snap.IsClosed() {
		return fmt.Errorf("%w: %w", errAppServerRevision, &github.PRNotOpenError{URL: prURL, State: strings.ToUpper(snap.State)})
	}
	if !strings.EqualFold(snap.State, "OPEN") || !snap.SameRepo || snap.BaseRefName != "main" || snap.HeadRefName != r.branch || !snap.DraftKnown || !snap.IsDraft {
		return fmt.Errorf("%w: source, base or Draft status unverified", errAppServerRevision)
	}
	if !strings.EqualFold(snap.HeadSHA, r.head) {
		return fmt.Errorf("%w: %w", errAppServerRevision, &github.HeadMismatchError{URL: prURL, Published: snap.HeadSHA, Local: r.head})
	}
	if !git.IsFullCommitSHA(snap.BaseSHA) || !strings.EqualFold(snap.BaseSHA, r.base) {
		return fmt.Errorf("%w: published review base changed or missing", errAppServerRevision)
	}
	base, err := acpChecker().ResolveCommit(ctx, r.dir, reviewBaseRef)
	if err != nil {
		return fmt.Errorf("%w: %w", errAppServerRevision, err)
	}
	if base != r.base {
		return fmt.Errorf("%w: local review base changed", errAppServerRevision)
	}
	return nil
}

func (w *issueWorker) reviewAppServer(ctx context.Context, p preparedReview) (*runner.ReviewResult, error) {
	if w.wm == nil {
		return nil, &runner.NotStartedError{Err: fmt.Errorf("%w: missing runtime directory", errAppServerReview)}
	}
	child, err := os.Executable()
	if err != nil {
		return nil, &runner.NotStartedError{Err: fmt.Errorf("%w: locate the submission child: %w", errAppServerReview, err)}
	}
	root := w.wm.RuntimeRoot()
	run := filepath.Base(root)
	if tr := traceFrom(ctx); tr != nil {
		run = tr.sum.RunID
	}
	attempt, err := p.appServerAttempt(p.agent, root, child, run)
	if err != nil {
		return nil, &runner.NotStartedError{Err: err}
	}
	launcher := w.runCodex
	if launcher == nil {
		launcher = codex.Run
	}
	var result *runner.ReviewResult
	err = w.gate.invoke(ctx, runner.ProviderCodex, roleReview, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeoutCause(ctx, w.reviewTimeout(), errAppServerDeadline)
		defer cancel()
		var err error
		result, err = p.reviewAppServer(ctx, attempt, launcher)
		if err != nil && errors.Is(context.Cause(ctx), errAppServerDeadline) && !errors.Is(err, errAppServerDeadline) {
			err = fmt.Errorf("%w after %s: %w", errAppServerDeadline, w.reviewTimeout(), err)
		}
		return err
	})
	if errors.Is(err, codex.ErrProcessCleanup) {
		err = errors.Join(err, w.wm.Hold(p.appServer.dir, "a Codex App Server process may still run"))
	}
	return result, err
}

func (w *issueWorker) reviewTimeout() time.Duration {
	if w.reviewLimit > 0 {
		return w.reviewLimit
	}
	return runner.ReviewerTimeout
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
