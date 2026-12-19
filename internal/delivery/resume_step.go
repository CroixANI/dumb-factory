package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
)

// ResumeStepOutcome is how one local resume step ended.
type ResumeStepOutcome string

const (
	// ResumeStepDone means the step finished and its result is verified: a
	// validated verdict (review) or a clean forward fix commit that a ref holds
	// (fix).
	ResumeStepDone ResumeStepOutcome = "done"
	// ResumeStepPaused means a provider quota stopped the step and nothing waits
	// for it (no WaitProvider). Nothing was reported, labeled or escalated.
	ResumeStepPaused ResumeStepOutcome = "paused"
	// ResumeStepCanceled means the context ended the step.
	ResumeStepCanceled ResumeStepOutcome = "canceled"
	// ResumeStepRefused means the authorization, the checkpoint or the local
	// state ruled the step out before or while it ran. Nothing was published.
	ResumeStepRefused ResumeStepOutcome = "refused"
	// ResumeStepFailed means the harness, the checkout or the result was not
	// usable. Nothing was published.
	ResumeStepFailed ResumeStepOutcome = "failed"
)

// ResumeStepReason names why a step did not finish. The wording is fixed.
type ResumeStepReason string

// The reasons of a step that did not finish: invalid input, a refused or
// unreadable authorization, a changed decision, a checkpoint failure, a local
// branch or checkout the host refuses, a failed harness, an unusable result, a
// fix commit no ref holds, a provider quota and a canceled context.
const (
	ResumeStepInvalid       ResumeStepReason = "invalid-input"
	ResumeStepUnauthorized  ResumeStepReason = "authorization"
	ResumeStepDrift         ResumeStepReason = "drift"
	ResumeStepCheckpoint    ResumeStepReason = "checkpoint"
	ResumeStepCheckout      ResumeStepReason = "checkout"
	ResumeStepHarness       ResumeStepReason = "harness"
	ResumeStepBadResult     ResumeStepReason = "result"
	ResumeStepNotRetained   ResumeStepReason = "retention"
	ResumeStepQuota         ResumeStepReason = "quota"
	ResumeStepStopRequested ResumeStepReason = "canceled"
)

// ResumeCheckpoint is the injected boundary to the recovery record. The owner
// supplies it; this step never reads or writes a record itself.
//
// StepStarted saves the intent of the step. It runs after the authorization and
// before any local effect (no worktree, no harness call): when it fails, the
// step stops and nothing ran. StepDone saves the verified result (the verdict,
// or the fix commit and the ref that holds it) and runs before the step reports
// ResumeStepDone: when it fails, the step is Failed, and its result is only
// diagnostics that nothing may publish. A step that does not reach StepDone
// (pause, cancellation, refusal, failure) leaves its intent for the next
// resume, which keeps the round.
//
// The record may only be written so that the fresh decision for the same
// evidence stays the same: the step compares it with the authorized one.
type ResumeCheckpoint interface {
	StepStarted(ctx context.Context, d ResumeDecision) error
	StepDone(ctx context.Context, d ResumeDecision, r ResumeStepResult) error
}

// ResumeAuthorizer is the injected revalidation. It reads fresh evidence for
// the pull request (head, holds, labels, branch, claim, history, record and the
// mergeability, which the caller must read: this step has no GitHub access) and
// returns DecideResume for it. It must decide for the head the operator asked
// to resume, not for whatever head it read, so a moved head refuses. A
// *ResumeRefusal is final; any other error is an unreadable state, which fails
// closed before a step starts and is retried while a paused step waits.
type ResumeAuthorizer func(ctx context.Context) (ResumeDecision, error)

// ResumeStepInput is one already authorized step.
type ResumeStepInput struct {
	// Decision is the authorized step: ResumeActionFix or ResumeActionReview.
	Decision ResumeDecision
	// PRURL and Branch identify the pull request and its head branch, Issue is
	// the issue of its verified claim. All of it is data from GitHub.
	PRURL  string
	Branch string
	Issue  *github.Issue
	// Authorize revalidates the authorization; Checkpoint saves the step.
	Authorize  ResumeAuthorizer
	Checkpoint ResumeCheckpoint
}

// ResumeStepResult is the outcome of one step. Only ResumeStepDone carries a
// result that later publication may use, and only exactly as reported here.
type ResumeStepResult struct {
	Outcome ResumeStepOutcome
	Reason  ResumeStepReason
	// Err is the cause for logs; it can name paths and must not be published.
	Err    error
	Action ResumeAction
	Round  int
	// HeadSHA is the remote head the step was bound to.
	HeadSHA string
	// Review is the validated verdict of a review with the reviewer that gave it.
	Review          *runner.ReviewResult
	Provider, Model string
	// FixSHA is the verified fix commit of a fix and PreservedRef the local ref
	// that holds it. The commit is not published.
	FixSHA       string
	PreservedRef string
	// Retained is set when the checkout was kept for manual recovery (dirty or
	// unproven state, partial edits). Its path and refs are diagnostics.
	Retained *git.RetainedError
	// Calls is the number of harness calls and Waits the number of pauses waited.
	Calls, Waits int
}

// ResumeStep runs one authorized local step of an interrupted review: the
// Developer fix or the read-only review, in a verified worktree of the pull
// request branch, through the existing gated harnesses and quota handling. It
// never publishes: no push, comment, label, Ready, escalation or conflict
// repair, and it starts no new work. A fix leaves its commit unpublished under
// a local ref; a review returns its verdict.
type ResumeStep struct {
	Config *config.Config
	// RepoRoot holds the workflow and review skills and the primary repository
	// whose refs keep a fix commit.
	RepoRoot  string
	Worktrees *git.WorktreeManager
	// Git runs the host git checks; nil selects hostcmd.Git.
	Git git.Runner
	// NewCoder and NewReviewer return the gated harnesses of a round.
	NewCoder    func(round int) runner.Coder
	NewReviewer func(round int) runner.Reviewer
	// CoderProvider is the provider whose pause the fix waits for.
	CoderProvider string
	// WaitProvider blocks until a call to provider could be admitted again or
	// ctx is done. Nil stops with ResumeStepPaused on a quota instead.
	WaitProvider func(ctx context.Context, provider string) error
	// RetryDelay spaces a repeated unreadable revalidation; zero is one second.
	RetryDelay time.Duration
	Logger     *slog.Logger
}

// resumeFinalReads bounds the reads of the last revalidation of a finished step.
const resumeFinalReads = 3

// errResumeDrift reports that the fresh decision is not the authorized one.
var errResumeDrift = errors.New("the fresh decision differs from the authorized step")

// Run executes the step. Every exit releases the worktree with git.BranchWorktree
// Release: the harness has returned (a canceled call is stopped) before it runs,
// so nothing writes in the checkout. A clean fix is removed after its commit is
// saved under a ref; dirty, unproven or partial work stays and is reported in
// Retained.
func (s *ResumeStep) Run(ctx context.Context, in ResumeStepInput) ResumeStepResult {
	d := in.Decision
	res := &ResumeStepResult{Action: d.Action, Round: d.Round, HeadSHA: d.HeadSHA}
	number, problem := s.check(in)
	if problem != "" {
		return res.stop(ResumeStepRefused, ResumeStepInvalid, errors.New(problem))
	}
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("pr", number, "action", d.Action, "round", d.Round, "max_rounds", d.MaxRounds, "head_sha", d.HeadSHA)

	if ctx.Err() != nil {
		return res.stop(ResumeStepCanceled, ResumeStepStopRequested, ctx.Err())
	}
	if err := s.authorize(ctx, logger, in, 1); err != nil {
		return res.stopFor(ctx, err)
	}
	if err := in.Checkpoint.StepStarted(ctx, d); err != nil {
		logger.Error("could not save the intent of the resumed step; nothing ran", "err", err)
		return res.stopFor(ctx, fmt.Errorf("checkpoint: %w", err), ResumeStepCheckpoint)
	}
	if ctx.Err() != nil {
		return res.stop(ResumeStepCanceled, ResumeStepStopRequested, ctx.Err())
	}

	name := fmt.Sprintf("resume-pr-%d", number)
	wt, err := s.Worktrees.PrepareVerifiedBranch(ctx, name, in.Branch, d.HeadSHA)
	if err != nil {
		res.attach(err)
		if ctx.Err() != nil {
			return res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
		}
		logger.Warn("could not prepare the verified branch worktree", "err", err)
		return res.stop(ResumeStepRefused, ResumeStepCheckout, err)
	}
	logger.Info("prepared verified branch worktree", "worktree", wt.Path())

	if d.Action == ResumeActionFix {
		s.fix(ctx, logger, in, wt, res)
	} else {
		s.review(ctx, logger, in, wt, res)
	}
	s.release(ctx, logger, wt, res)

	if res.Outcome == ResumeStepDone {
		if ctx.Err() != nil {
			return res.stop(ResumeStepCanceled, ResumeStepStopRequested, ctx.Err())
		}
		if err := in.Checkpoint.StepDone(ctx, d, *res); err != nil {
			logger.Error("could not save the result of the resumed step; it is not usable", "err", err)
			return res.stop(ResumeStepFailed, ResumeStepCheckpoint, fmt.Errorf("checkpoint: %w", err))
		}
	}
	return *res
}

// check validates the input and returns the pull request number, or a fixed
// description of the first problem.
func (s *ResumeStep) check(in ResumeStepInput) (int, string) {
	d := in.Decision
	repo, number, err := github.ParsePRURL(in.PRURL)
	switch {
	case s.Config == nil || s.Worktrees == nil || s.RepoRoot == "":
		return 0, "the step is not configured"
	case in.Authorize == nil || in.Checkpoint == nil:
		return 0, "the authorization and the checkpoint are required"
	case err != nil || !strings.EqualFold(repo, s.Config.Repo):
		return 0, "the pull request is not in the configured repository"
	case git.ValidateBranchName(in.Branch) != nil:
		return 0, "the branch is not a plain publishable name"
	case in.Issue == nil || in.Issue.Number <= 0:
		return 0, "the issue of the claim is missing"
	case !git.IsCommitID(d.HeadSHA) || d.Round < 1 || d.MaxRounds < d.Round:
		return 0, "the decision names no full head or no round within the budget"
	}
	switch d.Action {
	case ResumeActionFix:
		switch {
		case s.NewCoder == nil:
			return 0, "no coder is configured"
		case d.Review == nil || d.Review.Verdict != runner.VerdictRequestChanges || d.FixSHA != "":
			return 0, "a fix needs the stored request for changes and no fix commit"
		case d.Round+1 > d.MaxRounds:
			return 0, "no round remains after the fix"
		}
	case ResumeActionReview:
		if s.NewReviewer == nil || !reviewEnabled(s.Config) {
			return 0, "no reviewer is configured"
		}
	default:
		return 0, "the action is not a local step of this executor"
	}
	return number, ""
}

// authorize revalidates with a fresh decision that must be the authorized step.
// attempts bounds the reads of an unreadable state; zero repeats until ctx ends.
func (s *ResumeStep) authorize(ctx context.Context, logger *slog.Logger, in ResumeStepInput, attempts int) error {
	delay := s.RetryDelay
	if delay <= 0 {
		delay = time.Second
	}
	for n := 1; ; n++ {
		d, err := in.Authorize(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var refusal *ResumeRefusal
		switch {
		case err == nil:
			if !sameResumeStep(in.Decision, d) {
				return errResumeDrift
			}
			return nil
		case errors.As(err, &refusal), attempts > 0 && n >= attempts:
			return err
		}
		logger.Warn("could not read the evidence to revalidate the resumed step; retrying", "err", err, "wait", delay.String())
		if sleepCtx(ctx, delay) != nil {
			return ctx.Err()
		}
	}
}

// sameResumeStep reports whether b is the step a authorized: the same action,
// round, budget, head, commit, stored verdict and reviewer, and a handoff proof
// for the same escalation comment and label event.
func sameResumeStep(a, b ResumeDecision) bool {
	if a.Action != b.Action || a.Round != b.Round || a.MaxRounds != b.MaxRounds || a.RecordedMax != b.RecordedMax ||
		!strings.EqualFold(a.HeadSHA, b.HeadSHA) || !strings.EqualFold(a.FixSHA, b.FixSHA) ||
		a.Provider != b.Provider || a.Model != b.Model || a.Legacy != b.Legacy || !reflect.DeepEqual(a.Review, b.Review) {
		return false
	}
	if a.Handoff == nil || b.Handoff == nil {
		return a.Handoff == b.Handoff
	}
	x, y := *a.Handoff, *b.Handoff
	x.Legacy, y.Legacy = nil, nil
	return x == y
}

func (s *ResumeStep) checker() git.Checker { return git.NewChecker(s.Git) }

func (s *ResumeStep) gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	if s.Git != nil {
		return s.Git(ctx, dir, args...)
	}
	return hostcmd.Git(ctx, dir, args...)
}

// strict verifies the clean, attached checkout of the branch at head.
func (s *ResumeStep) strict(ctx context.Context, in ResumeStepInput, wt *git.BranchWorktree, head string) error {
	co, err := s.checker().VerifyCheckout(ctx, wt.Path(), s.Config.Repo, in.Branch)
	switch {
	case err != nil:
		return err
	case !strings.EqualFold(co.HeadSHA, head):
		return fmt.Errorf("the checkout is at %s, not at %s", co.HeadSHA, head)
	}
	return nil
}

// harness repeats call after a provider quota pause without losing the round,
// the worktree or partial edits: only the interrupted call is repeated, and the
// continuation applies once an attempt was interrupted (a call skipped before it
// started changed nothing). interrupted tells the call so. Without WaitProvider
// a quota stops the step. After each wait the authorization and the checkout are
// revalidated before the harness starts again.
func (s *ResumeStep) harness(ctx context.Context, logger *slog.Logger, in ResumeStepInput, wt *git.BranchWorktree,
	res *ResumeStepResult, provider, role string, call func(ctx context.Context, interrupted bool) error,
) bool {
	interrupted := false
	for {
		res.Calls++
		err := call(ctx, interrupted)
		switch {
		case err == nil:
			return true
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
			res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
			return false
		case !isQuotaPause(err):
			logger.Error("resumed harness call failed", "role", role, "err", err)
			res.stop(ResumeStepFailed, ResumeStepHarness, err)
			return false
		case s.WaitProvider == nil:
			logger.Warn("resumed step stopped by provider quota; nothing is reported or escalated", "provider", provider, "role", role)
			res.stop(ResumeStepPaused, ResumeStepQuota, err)
			return false
		}
		interrupted = interrupted || !errors.Is(err, errProviderPaused)
		logger.Warn("resumed step paused by provider quota; keeping round, findings and worktree", "provider", provider, "role", role)
		res.Waits++
		if err := s.WaitProvider(ctx, provider); err != nil || ctx.Err() != nil {
			res.stop(ResumeStepCanceled, ResumeStepStopRequested, errors.Join(err, ctx.Err()))
			return false
		}
		if err := s.authorize(ctx, logger, in, 0); err != nil {
			res.stopFor(ctx, err)
			return false
		}
		// Partial edits are expected after an interrupted fix; the checkout must
		// still be this branch at the reviewed head or a descendant of it.
		if err := s.checker().VerifyRepairCheckout(ctx, wt.Path(), s.Config.Repo, in.Branch, in.Decision.HeadSHA); err != nil {
			res.stop(ResumeStepRefused, ResumeStepCheckout, err)
			return false
		}
	}
}

// fix runs the Developer on the stored findings and verifies its commit.
func (s *ResumeStep) fix(ctx context.Context, logger *slog.Logger, in ResumeStepInput, wt *git.BranchWorktree, res *ResumeStepResult) {
	d := in.Decision
	if err := s.strict(ctx, in, wt, d.HeadSHA); err != nil {
		res.stop(ResumeStepRefused, ResumeStepCheckout, err)
		return
	}
	workflow, err := buildPrompt(s.Config, s.RepoRoot, in.Issue)
	if err != nil {
		res.stop(ResumeStepFailed, ResumeStepBadResult, err)
		return
	}
	prompt := buildReviewFixPrompt(workflow, in.Branch, in.PRURL, d.Round, d.MaxRounds, d.Review)
	var resp *runner.CoderResult
	ok := s.harness(ctx, logger, in, wt, res, s.CoderProvider, roleFix, func(ctx context.Context, interrupted bool) error {
		p := prompt
		if interrupted {
			p += reviewFixResume(d.HeadSHA)
		}
		var err error
		resp, err = s.NewCoder(d.Round).Run(ctx, p, wt.Path())
		return err
	})
	if !ok {
		return
	}
	switch b := strings.TrimSpace(deref(resp.Branch)); {
	case resp.Status != "success":
		res.stop(ResumeStepFailed, ResumeStepBadResult, errors.New("the coder reported an unsuccessful fix"))
		return
	case b != "" && b != in.Branch:
		res.stop(ResumeStepFailed, ResumeStepBadResult, errors.New("the coder reported an unexpected branch"))
		return
	}
	fixSHA, err := s.verifyFix(ctx, in, wt)
	if err != nil {
		res.stop(ResumeStepFailed, ResumeStepBadResult, err)
		return
	}
	// The fix commit only counts for a pull request that is still the authorized
	// one; it stays unpublished and is saved under a ref either way.
	if err := s.authorize(ctx, logger, in, resumeFinalReads); err != nil {
		res.stopFor(ctx, err)
		res.FixSHA = fixSHA
		return
	}
	res.FixSHA = fixSHA
	res.Outcome = ResumeStepDone
}

// verifyFix returns the fix commit when the checkout is clean, attached to the
// branch, origin is the repository and HEAD is a genuine forward commit: a
// descendant of the reviewed head that changes files, loses no OpenSpec task
// mark and leaves no conflict marker.
func (s *ResumeStep) verifyFix(ctx context.Context, in ResumeStepInput, wt *git.BranchWorktree) (string, error) {
	head := in.Decision.HeadSHA
	co, err := s.checker().VerifyCheckout(ctx, wt.Path(), s.Config.Repo, in.Branch)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(co.HeadSHA, head) {
		return "", errors.New("the coder made no commit")
	}
	if err := s.checker().VerifyConflictResolution(ctx, wt.Path(), head, head, co.HeadSHA); err != nil {
		return "", err
	}
	changed, err := s.gitRun(ctx, wt.Path(), "diff", "--name-only", "--no-renames", head, co.HeadSHA, "--")
	if err != nil {
		return "", fmt.Errorf("compare the fix with the reviewed head: %w", err)
	}
	if strings.TrimSpace(changed) == "" {
		return "", errors.New("the fix commit changes no file")
	}
	return strings.ToLower(co.HeadSHA), nil
}

// review runs the read-only reviewer at the verified head and validates the
// verdict and the untouched checkout.
func (s *ResumeStep) review(ctx context.Context, logger *slog.Logger, in ResumeStepInput, wt *git.BranchWorktree, res *ResumeStepResult) {
	d := in.Decision
	if err := s.strict(ctx, in, wt, d.HeadSHA); err != nil {
		res.stop(ResumeStepRefused, ResumeStepCheckout, err)
		return
	}
	rc := s.Config.Reviewer
	provider := rc.ResolvedReviewer().Provider
	prompt, err := buildReviewPrompt(s.RepoRoot, rc.EffectiveSkill(), in.Issue, in.PRURL, in.Branch, d.Round, d.MaxRounds)
	if err == nil && provider == runner.ProviderAntigravity {
		prompt, err = agyReviewPrompt(ctx, wt.Path(), prompt, in.Issue.Body)
	}
	if ctx.Err() != nil {
		res.stop(ResumeStepCanceled, ResumeStepStopRequested, ctx.Err())
		return
	}
	if err != nil {
		res.stop(ResumeStepFailed, ResumeStepBadResult, err)
		return
	}
	var verdict *runner.ReviewResult
	ok := s.harness(ctx, logger, in, wt, res, provider, roleReview, func(ctx context.Context, _ bool) error {
		var err error
		verdict, err = s.NewReviewer(d.Round).Review(ctx, prompt, wt.Path())
		return err
	})
	if !ok {
		return
	}
	if verdict == nil || verdict.Verdict != runner.VerdictApprove && verdict.Verdict != runner.VerdictRequestChanges {
		res.stop(ResumeStepFailed, ResumeStepBadResult, errors.New("the reviewer returned no valid verdict"))
		return
	}
	// The verdict applies to the head it was given for: a reviewer that changed
	// the checkout, or a pull request that moved meanwhile, voids it.
	if err := s.strict(ctx, in, wt, d.HeadSHA); err != nil {
		res.stop(ResumeStepFailed, ResumeStepBadResult, fmt.Errorf("the review changed the checkout: %w", err))
		return
	}
	if err := s.authorize(ctx, logger, in, resumeFinalReads); err != nil {
		res.stopFor(ctx, err)
		return
	}
	res.Review = verdict
	res.Provider = provider
	res.Model = strings.TrimSpace(rc.Model)
	res.Outcome = ResumeStepDone
}

// release gives the worktree back with the non-forcing Release and records its
// diagnostics. A done fix needs a ref that holds exactly the fix commit.
func (s *ResumeStep) release(ctx context.Context, logger *slog.Logger, wt *git.BranchWorktree, res *ResumeStepResult) {
	ref, err := wt.Release()
	if err != nil {
		res.attach(err)
		logger.Warn("worktree kept after the resumed step", "err", err)
	}
	if ref != "" {
		res.PreservedRef = ref
	}
	if res.Retained != nil && res.Retained.PreservedRef != "" {
		res.PreservedRef = res.Retained.PreservedRef
	}
	if res.FixSHA == "" || res.Outcome != ResumeStepDone {
		return
	}
	got := ""
	if res.PreservedRef != "" {
		got, err = s.checker().ResolveCommit(ctx, s.RepoRoot, res.PreservedRef)
	}
	if res.PreservedRef == "" || err != nil || !strings.EqualFold(got, res.FixSHA) {
		res.stop(ResumeStepFailed, ResumeStepNotRetained, errors.New("no local ref holds the fix commit"))
	}
}

// stop records a non-done end and returns the result.
func (r *ResumeStepResult) stop(outcome ResumeStepOutcome, reason ResumeStepReason, err error) ResumeStepResult {
	r.Outcome, r.Reason, r.Err = outcome, reason, err
	r.Review, r.Provider, r.Model = nil, "", ""
	return *r
}

// stopFor ends the step for an authorization error: a canceled context is a
// cancellation, a changed decision is drift and anything else a failed
// revalidation. A reason overrides the last two.
func (r *ResumeStepResult) stopFor(ctx context.Context, err error, reason ...ResumeStepReason) ResumeStepResult {
	switch {
	case ctx.Err() != nil:
		return r.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
	case len(reason) > 0:
		return r.stop(ResumeStepRefused, reason[0], err)
	case errors.Is(err, errResumeDrift):
		return r.stop(ResumeStepRefused, ResumeStepDrift, err)
	}
	return r.stop(ResumeStepRefused, ResumeStepUnauthorized, err)
}

// attach keeps the retention and preservation diagnostics of a git error.
func (r *ResumeStepResult) attach(err error) {
	var retained *git.RetainedError
	if errors.As(err, &retained) {
		r.Retained = retained
	}
	var preserved *git.PreservedError
	if errors.As(err, &preserved) {
		r.PreservedRef = preserved.Ref
	}
}

// resumeStep wires the step with the worker's real adapters: the same worktree
// manager, the same gated Developer and read-only reviewer as the ordinary
// review, and, in continuous mode, the shared quota pause to wait for. Under
// --once or without a gate a quota stops the step without waiting.
func (w *issueWorker) resumeStep(logger *slog.Logger) *ResumeStep {
	s := &ResumeStep{
		Config:        w.cfg,
		RepoRoot:      w.repoRoot,
		Worktrees:     w.wm,
		CoderProvider: w.cfg.Coder.ResolvedCoder().Provider,
		RetryDelay:    w.poll,
		Logger:        logger,
		NewCoder: func(round int) runner.Coder {
			return w.gate.gateCoder(w.newCoder(fmt.Sprintf("resume-review-fix-%d", round), logger), roleFix)
		},
	}
	if reviewEnabled(w.cfg) {
		rc := w.cfg.Reviewer
		s.NewReviewer = func(round int) runner.Reviewer {
			return w.gate.gateReviewer(runner.NewSubprocessReviewer(rc.AgentConfig, runner.SubprocessOptions{
				LogDir:         w.logDir,
				RunLabel:       fmt.Sprintf("resume-review-round-%d", round),
				Logger:         logger,
				SuppressStderr: w.slots > 1,
			}))
		}
	}
	if w.gate != nil && !w.gate.once {
		s.WaitProvider = w.gate.waitAvailable
	}
	return s
}
