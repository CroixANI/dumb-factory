package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

type ResumeStepOutcome string

const (
	ResumeStepDone     ResumeStepOutcome = "done"
	ResumeStepPaused   ResumeStepOutcome = "paused"
	ResumeStepCanceled ResumeStepOutcome = "canceled"
	ResumeStepRefused  ResumeStepOutcome = "refused"
	ResumeStepFailed   ResumeStepOutcome = "failed"
)

type ResumeStepReason string

const (
	ResumeStepInvalid       ResumeStepReason = "invalid-input"
	ResumeStepUnauthorized  ResumeStepReason = "authorization"
	ResumeStepDrift         ResumeStepReason = "drift"
	ResumeStepCheckpoint    ResumeStepReason = "checkpoint"
	ResumeStepCheckout      ResumeStepReason = "checkout"
	ResumeStepHarness       ResumeStepReason = "harness"
	ResumeStepSetup         ResumeStepReason = "setup"
	ResumeStepBadResult     ResumeStepReason = "result"
	ResumeStepNotRetained   ResumeStepReason = "retention"
	ResumeStepQuota         ResumeStepReason = "quota"
	ResumeStepStopRequested ResumeStepReason = "canceled"
)

type ResumeCheckpoint interface {
	StepStarted(ctx context.Context, d ResumeDecision) error
	StepDone(ctx context.Context, d ResumeDecision, r ResumeStepResult) error
}

type ResumeAuthorizer func(ctx context.Context) (ResumeDecision, error)

type ResumeStepInput struct {
	history    []prompts.ReviewRound
	Decision   ResumeDecision
	PRURL      string
	Branch     string
	Issue      *github.Issue
	Authorize  ResumeAuthorizer
	Checkpoint ResumeCheckpoint
}

type ResumeStepResult struct {
	Outcome         ResumeStepOutcome
	Reason          ResumeStepReason
	Err             error
	Action          ResumeAction
	Round           int
	HeadSHA         string
	Review          *runner.ReviewResult
	Provider, Model string
	FixSHA          string
	CheckedSHA      string
	Checks          []config.Check
	PreservedRef    string
	Retained        *git.RetainedError
	Calls, Waits    int

	writersMayRun bool
	retainedCoder bool
}

type ResumeStep struct {
	records        *store.ReviewRecords
	Config         *config.Config
	RepoRoot       string
	Worktrees      *git.WorktreeManager
	Git            git.Runner
	NewCoder       func(round int) runner.Coder
	openIssueCoder func(context.Context, int, string) *issueCoderSession
	openSession    func(ctx context.Context, agent config.AgentConfig, issue int, dir string) *issueCoderSession
	coderTurn      func(context.Context) *agentTurn
	reviewACP      acpReviewer
	appServer      appServerReviewer
	snapshot       snapshotReader
	approve        func(ctx context.Context, role string) error
	newChecks      func(logger *slog.Logger, issue *github.Issue, workflow, dir, branch string, session *issueCoderSession, round int) *issueChecks
	NewReviewer    headlessReviewer
	agents         *config.LiveAgents
	CoderProvider  string
	WaitProvider   func(ctx context.Context, provider string) error
	RetryDelay     time.Duration
	Logger         *slog.Logger
}

const resumeFinalReads = 3

var errResumeDrift = errors.New("the fresh decision differs from the authorized step")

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
	if shutdown.SchedulingStopped(ctx) {
		logger.Info("resumed turn not started: stopped by shutdown")
		return res.stop(ResumeStepCanceled, ResumeStepStopRequested, shutdown.ErrStopped)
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
		if errors.Is(err, git.ErrBranchDiverged) {
			err = fmt.Errorf("%w; the branch may hold a fix commit of an earlier step whose result was not saved: compare it with the refs under %s and push or remove it by hand, nothing is reset or adopted", err, preservedRefPrefix)
		}
		return res.stop(ResumeStepRefused, ResumeStepCheckout, err)
	}
	logger.Info("prepared verified branch worktree", "worktree", wt.Path())

	history := historyFor(s.records, logger, in.PRURL, in.Branch, in.Issue)
	switch {
	case !s.setUp(ctx, logger, in, wt, res):
		logger.Warn("resumed step stopped before its turn: worktree not set up", "reason", res.Reason, "err", res.Err)
	case d.Action == ResumeActionFix:
		s.fix(ctx, logger, in, wt, res)
	default:
		in.history = history.resume(d.HeadSHA, in.history)
		s.review(ctx, logger, in, wt, res)
	}
	if errors.Is(res.Err, errCoderHandoff) {
		res.Retained = wt.Retain("interrupted work cannot pass to the current coder")
		logger.Warn("worktree retained untouched for inspection", "worktree", wt.Path(), "reason", res.Err)
	} else if res.writersMayRun {
		res.Retained = wt.Retain("a harness process may still write in the checkout")
		logger.Warn("worktree retained untouched: a harness process may still be running", "worktree", wt.Path())
	} else {
		s.release(ctx, logger, wt, res)
	}

	if ctx.Err() != nil && res.Outcome != ResumeStepCanceled {
		res.stop(ResumeStepCanceled, ResumeStepStopRequested, errors.Join(res.Err, ctx.Err()))
	}
	if res.Outcome == ResumeStepDone {
		if err := in.Checkpoint.StepDone(ctx, d, *res); err != nil {
			if ctx.Err() != nil {
				return res.stop(ResumeStepCanceled, ResumeStepStopRequested, fmt.Errorf("checkpoint: %w", err))
			}
			logger.Error("could not save the result of the resumed step; it is not usable", "err", err)
			return res.stop(ResumeStepFailed, ResumeStepCheckpoint, fmt.Errorf("checkpoint: %w", err))
		}
		if v := res.Review; v != nil && v.Verdict == runner.VerdictApprove {
			body := formatReviewComment(d.Round, d.MaxRounds, res.Provider, res.Model, d.HeadSHA, v.Verdict, v.Summary, v.Comments)
			history.save(d.HeadSHA, append(in.history, prompts.ReviewRound{Round: d.Round, Head: d.HeadSHA, Findings: body, Approved: true}))
		}
	}
	return *res
}

func (s *ResumeStep) setUp(ctx context.Context, logger *slog.Logger, in ResumeStepInput, wt *git.BranchWorktree, res *ResumeStepResult) bool {
	var approve func(context.Context) error
	if s.approve != nil {
		role := roleReview
		if in.Decision.Action == ResumeActionFix {
			role = roleFix
		}
		approve = func(ctx context.Context) error { return s.approve(ctx, role) }
	}
	err := runSetupCommands(ctx, logger, s.Config.Repository, wt.Path(), func(ctx context.Context) error {
		return s.Worktrees.VerifyBranchWorktree(ctx, wt.Path(), s.Config.Repo, in.Branch, in.Decision.HeadSHA)
	}, approve)
	switch {
	case err == nil:
		return true
	case setupInterrupted(ctx, err):
		res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
	case errors.Is(err, errSetupCheckout):
		res.stop(ResumeStepRefused, ResumeStepCheckout, err)
	case errors.Is(err, errSetupApproval):
		res.stop(ResumeStepRefused, ResumeStepUnauthorized, err)
	default:
		res.stop(ResumeStepFailed, ResumeStepSetup, err)
	}
	return false
}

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
		case s.NewCoder == nil && s.openIssueCoder == nil:
			return 0, "no coder is configured"
		case d.Review == nil || d.Review.Verdict != runner.VerdictRequestChanges || d.FixSHA != "":
			return 0, "a fix needs the stored request for changes and no fix commit"
		case suggestionOnlyRequest(d.Review):
			return 0, string(suggestionOnlyVerdict)
		case d.Round+1 > d.MaxRounds:
			return 0, "no round remains after the fix"
		}
	case ResumeActionReview:
		if !reviewEnabled(s.Config) || (s.Config.Reviewer.EffectiveTransport() == "headless" && s.NewReviewer == nil) {
			return 0, "no reviewer is configured"
		}
	default:
		return 0, "the action is not a local step of this executor"
	}
	return number, ""
}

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
		if err := shutdown.Sleep(ctx, delay); err != nil {
			return err
		}
	}
}

func sameResumeStep(a, b ResumeDecision) bool {
	if a.Action != b.Action || a.Round != b.Round || a.MaxRounds != b.MaxRounds || a.RecordedMax != b.RecordedMax ||
		!strings.EqualFold(a.HeadSHA, b.HeadSHA) || !strings.EqualFold(a.FixSHA, b.FixSHA) ||
		a.Provider != b.Provider || a.Model != b.Model || a.reviewCommentID != b.reviewCommentID ||
		!slices.Equal(a.repairEffects, b.repairEffects) || !slices.Equal(a.resumeFixes, b.resumeFixes) ||
		a.Legacy != b.Legacy || !reflect.DeepEqual(a.Review, b.Review) {
		return false
	}
	return sameResumeHandoff(a.Handoff, b.Handoff)
}

func sameResumeHandoff(a, b *HandoffProof) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, y := *a, *b
	x.Legacy, y.Legacy = nil, nil
	return x == y
}

func (s *ResumeStep) checker() git.Checker {
	return git.NewChecker(s.Git).AcceptingIgnoredFiles(s.Config != nil && s.Config.Repository.DeclaresCommands())
}

func (s *ResumeStep) gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	if s.Git != nil {
		return s.Git(ctx, dir, args...)
	}
	return hostcmd.Git(ctx, dir, args...)
}

func (s *ResumeStep) strict(ctx context.Context, in ResumeStepInput, wt *git.BranchWorktree, head string) error {
	co, err := s.verifyClean(ctx, in, wt)
	switch {
	case err != nil:
		return err
	case !strings.EqualFold(co.HeadSHA, head):
		return fmt.Errorf("the checkout is at %s, not at %s", co.HeadSHA, head)
	}
	return nil
}

func (s *ResumeStep) verifyClean(ctx context.Context, in ResumeStepInput, wt *git.BranchWorktree) (git.VerifiedCheckout, error) {
	co, err := s.checker().VerifyCheckout(ctx, wt.Path(), s.Config.Repo, in.Branch)
	if err != nil {
		return co, err
	}
	switch op, err := s.checker().UnfinishedOperation(ctx, wt.Path()); {
	case err != nil:
		return co, fmt.Errorf("rule out an unfinished Git operation: %w", err)
	case op != "":
		return co, fmt.Errorf("the checkout has an unfinished %s", op)
	}
	switch reason, err := s.checker().UncommittedWork(ctx, wt.Path()); {
	case err != nil:
		return co, fmt.Errorf("read the checkout status: %w", err)
	case reason != "":
		return co, fmt.Errorf("the checkout holds work no commit has: %s", reason)
	}
	return co, nil
}

func writersStopped(err error) bool {
	if errors.Is(err, errProviderPaused) || runner.IsRejectedAnswer(err) {
		return true
	}
	qe, ok := runner.AsQuotaError(err)
	return ok && !qe.Unreaped
}

const preservedRefPrefix = "refs/dumb-factory/preserved/"

func (s *ResumeStep) saveFixRef(fixSHA string) (string, error) {
	ctx, cancel := hostcmd.CleanupContext()
	defer cancel()
	ref := preservedRefPrefix + "resume-fix-" + fixSHA
	if _, err := s.gitRun(ctx, s.RepoRoot, "update-ref", ref, fixSHA); err != nil {
		return "", fmt.Errorf("save the fix commit under a ref: %w", err)
	}
	return ref, s.verifyRef(ctx, ref, fixSHA)
}

func (s *ResumeStep) verifyRef(ctx context.Context, ref, sha string) error {
	got, err := s.checker().ResolveCommit(ctx, s.RepoRoot, ref)
	switch {
	case err != nil:
		return fmt.Errorf("read the ref of the fix commit: %w", err)
	case !strings.EqualFold(got, sha):
		return fmt.Errorf("the ref of the fix commit points at %s, not at %s", got, sha)
	}
	return nil
}

func (s *ResumeStep) harness(ctx context.Context, logger *slog.Logger, in ResumeStepInput,
	res *ResumeStepResult, currentProvider func() string, role string, call func(ctx context.Context, interrupted bool) error,
	verify func(ctx context.Context, interrupted bool) error,
) bool {
	if err := s.authorize(ctx, logger, in, 1); err != nil {
		res.stopFor(ctx, err)
		return false
	}
	interrupted := false
	recheck := func() bool {
		if err := s.authorize(ctx, logger, in, 0); err != nil {
			res.stopFor(ctx, err)
			return false
		}
		if err := verify(ctx, interrupted); shutdown.IsStopped(err) {
			res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
			return false
		} else if err != nil {
			res.stop(ResumeStepRefused, ResumeStepCheckout, err)
			return false
		}
		return true
	}
	for {
		res.Calls++
		err := call(ctx, interrupted)
		switch {
		case err == nil:
			return true
		case shutdown.IsStopped(err) && !errors.Is(err, errACPCommit) && !errors.Is(err, codex.ErrProcessCleanup):
			logger.Info("resumed turn not started: stopped by shutdown", "role", role)
			res.Calls--
			res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
			return false
		case settingsChanged(err):
			logger.Info("agent settings changed before launch; rechecking the resumed step", "role", role, "err", err)
			res.Calls--
			if !recheck() {
				return false
			}
			continue
		case errors.Is(err, git.ErrCheckoutMoved) && ctx.Err() == nil:
			res.stop(ResumeStepRefused, ResumeStepCheckout, fmt.Errorf("%w: %w", errCoderHandoff, err))
			return false
		case errors.Is(err, errAppServerRevision) && ctx.Err() != nil:
			res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
			return false
		case errors.Is(err, errAppServerRevision):
			logger.Warn("discarding the resumed App Server review verdict: the reviewed revision changed or could not be verified", "err", err)
			res.stopFor(ctx, err)
			return false
		case runner.IsNotStarted(err) && !errors.Is(err, errProviderPaused):
			if ctx.Err() != nil {
				res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
			} else {
				logger.Error("resumed harness could not be started", "role", role, "err", err)
				res.stop(ResumeStepFailed, ResumeStepHarness, err)
			}
			return false
		case !writersStopped(err):
			res.writersMayRun = role != roleFix || !res.retainedCoder || errors.Is(err, errACPCommit)
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
			} else {
				logger.Error("resumed harness call failed", "role", role, "err", err)
				res.stop(ResumeStepFailed, ResumeStepHarness, err)
			}
			return false
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
			res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
			return false
		case runner.IsRejectedAnswer(err):
			logger.Warn("resumed reviewer answer rejected", "err", err)
			res.stop(ResumeStepFailed, ResumeStepBadResult, fmt.Errorf("the reviewer answer was rejected: %w", err))
			return false
		case s.WaitProvider == nil:
			logger.Warn("resumed step stopped by provider quota; nothing is reported or escalated", "provider", currentProvider(), "role", role)
			res.stop(ResumeStepPaused, ResumeStepQuota, err)
			return false
		}
		interrupted = interrupted || !errors.Is(err, errProviderPaused)
		provider := currentProvider()
		logger.Warn("resumed step paused by provider quota; keeping round, findings and worktree", "provider", provider, "role", role)
		res.Waits++
		if err := s.WaitProvider(ctx, provider); err != nil || ctx.Err() != nil {
			res.stop(ResumeStepCanceled, ResumeStepStopRequested, errors.Join(err, ctx.Err()))
			return false
		}
		if !recheck() {
			return false
		}
	}
}

func (s *ResumeStep) fix(ctx context.Context, logger *slog.Logger, in ResumeStepInput, wt *git.BranchWorktree, res *ResumeStepResult) {
	d := in.Decision
	if err := s.strict(ctx, in, wt, d.HeadSHA); err != nil {
		res.stop(ResumeStepRefused, ResumeStepCheckout, err)
		return
	}
	workflow, err := buildRolePrompt(logger, s.Config, s.RepoRoot, config.RoleFix, in.Issue)
	if err != nil {
		res.stop(ResumeStepFailed, ResumeStepBadResult, err)
		return
	}
	prompt := buildReviewFixPrompt(workflow, in.Branch, in.PRURL, d.Round, d.MaxRounds, d.Review)
	var resp *runner.CoderResult
	var coder runner.Coder
	var session *issueCoderSession
	var verifyIntent func(context.Context) error
	var turn *agentTurn
	if s.coderTurn != nil {
		turn = s.coderTurn(ctx)
	}
	selectCoder := func() error {
		res.retainedCoder = s.openIssueCoder != nil
		if turn != nil {
			res.retainedCoder = turn.usesACP()
		}
		if !res.retainedCoder {
			session = nil
			if coder == nil {
				coder = s.NewCoder(d.Round)
				if fix, ok := coder.(reviewFixCoder); ok {
					fix.edits.Expect(in.Branch, d.HeadSHA)
				}
			}
			return nil
		}
		checkpoint, ok := in.Checkpoint.(*ResumeRecordCheckpoint)
		if !ok {
			return ErrResumeRecordUnsupported
		}
		verifyIntent = checkpoint.verifyFixIntent
		if turn != nil {
			session = turn.bind(s.openSession(ctx, turn.agent, in.Issue.Number, wt.Path()))
		} else {
			session = s.openIssueCoder(ctx, in.Issue.Number, wt.Path())
		}
		session.branch, session.head = in.Branch, d.HeadSHA
		return nil
	}
	if err := selectCoder(); err != nil {
		res.stop(ResumeStepRefused, ResumeStepCheckpoint, err)
		return
	}
	var retryNote string
	edited := false
	refuse := func(ctx context.Context, err error) error {
		if err == nil || turn == nil || ctx.Err() != nil || shutdown.IsStopped(err) {
			return err
		}
		return fmt.Errorf("%w: worktree %s: %w", errCoderHandoff, wt.Path(), err)
	}
	verify := func(ctx context.Context, interrupted bool) error {
		former := session
		if turn.refresh() {
			logCoderChange(logger, turn.agent, wt.Path())
			if err := selectCoder(); err != nil {
				return err
			}
		}
		retryNote = ""
		if !edited || former != nil || session != nil {
			if err := s.strict(ctx, in, wt, d.HeadSHA); err != nil {
				return refuse(ctx, err)
			}
			edited = false
			if interrupted && session == nil {
				retryNote = reviewFixResume(d.HeadSHA)
			}
			return nil
		}
		err := s.checker().VerifyRepairCheckout(ctx, wt.Path(), s.Config.Repo, in.Branch, d.HeadSHA)
		if err == nil {
			retryNote, err = reviewFixRetryPrompt(ctx, coder, wt.Path(), in.Branch, d.HeadSHA)
		}
		return refuse(ctx, err)
	}
	ok := s.harness(turn.enter(ctx), logger, in, res, func() string { return turn.provider(s.CoderProvider) }, roleFix, func(ctx context.Context, interrupted bool) error {
		p := prompt
		if interrupted && session != nil {
			p += reviewFixResume(d.HeadSHA)
		}
		var err error
		if session != nil {
			resp, err = session.run(ctx, stepFix, in.Issue.Number, wt.Path(), in.Branch, d.HeadSHA, p, verifyIntent)
			return errors.Join(err, session.close())
		}
		resp, err = coder.Run(ctx, p+retryNote, wt.Path())
		_, stopped := runner.AsQuotaError(err)
		edited = edited || (stopped && !errors.Is(err, errProviderPaused))
		return err
	}, verify)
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
	if session != nil && fixSHA != session.head {
		res.stop(ResumeStepRefused, ResumeStepCheckout, errors.New("the local fix differs from the verified ACP commit"))
		return
	}
	if fixSHA, ok = s.checkFix(ctx, logger, in, wt, workflow, session, fixSHA, res); !ok {
		return
	}
	res.FixSHA = fixSHA
	ref, err := s.saveFixRef(fixSHA)
	if err != nil {
		res.stop(ResumeStepFailed, ResumeStepNotRetained, err)
		return
	}
	res.PreservedRef = ref
	if err := s.authorize(ctx, logger, in, resumeFinalReads); err != nil {
		res.stopFor(ctx, err)
		return
	}
	res.Outcome = ResumeStepDone
}

func (s *ResumeStep) verifyFix(ctx context.Context, in ResumeStepInput, wt *git.BranchWorktree) (string, error) {
	head := in.Decision.HeadSHA
	co, err := s.verifyClean(ctx, in, wt)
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

func (s *ResumeStep) review(ctx context.Context, logger *slog.Logger, in ResumeStepInput, wt *git.BranchWorktree, res *ResumeStepResult) {
	d := in.Decision
	if err := s.strict(ctx, in, wt, d.HeadSHA); err != nil {
		res.stop(ResumeStepRefused, ResumeStepCheckout, err)
		return
	}
	rc := s.Config.Reviewer
	turn := newReviewerTurn(rc, s.agents)
	ctx = turn.enter(ctx)
	assignment := reviewAssignment{history: in.history, repoRoot: s.RepoRoot, skill: rc.ReviewSkill(), logger: logger, workDir: wt.Path(),
		issue: in.Issue, prURL: in.PRURL, branch: in.Branch, head: d.HeadSHA, round: d.Round, maxRounds: d.MaxRounds}
	prepared, err := assignment.prepareFor(ctx, turn.agent)
	if ctx.Err() != nil {
		res.stop(ResumeStepCanceled, ResumeStepStopRequested, ctx.Err())
		return
	}
	if err != nil {
		res.stop(ResumeStepFailed, ResumeStepBadResult, err)
		return
	}
	var verdict *runner.ReviewResult
	ask := func() bool {
		return s.harness(ctx, logger, in, res, func() string { return turn.agent.Provider }, roleReview, func(ctx context.Context, _ bool) error {
			var err error
			if turn.refresh() {
				logger.Info("reviewer settings changed; preparing the resumed review again",
					"reviewer_provider", turn.agent.Provider, "reviewer_model", turn.agent.Model)
				if prepared, err = assignment.prepareFor(ctx, turn.agent); err != nil {
					return &runner.NotStartedError{Err: errors.Join(err, ctx.Err())}
				}
			}
			routes := reviewRoutes{snapshot: s.snapshot, acp: s.reviewACP, appServer: s.appServer, headless: s.NewReviewer}
			if verdict, err = prepared.run(ctx, assignment, routes); err != nil {
				return err
			}
			return verdict.ValidateVerdict()
		}, func(ctx context.Context, _ bool) error {
			return s.strict(ctx, in, wt, d.HeadSHA)
		})
	}
	ok := ask()
	if !ok && res.Reason == ResumeStepBadResult && runner.IsRejectedAnswer(res.Err) {
		if err := s.strict(ctx, in, wt, d.HeadSHA); err != nil {
			res.stop(ResumeStepRefused, ResumeStepCheckout, err)
			return
		}
		logger.Info("starting one new review attempt in the same round after a rejected answer")
		res.stop("", "", nil)
		ok = ask()
	}
	if !ok {
		return
	}
	if err := s.strict(ctx, in, wt, d.HeadSHA); err != nil {
		res.stop(ResumeStepFailed, ResumeStepBadResult, fmt.Errorf("the review changed the checkout: %w", err))
		return
	}
	if err := s.authorize(ctx, logger, in, resumeFinalReads); err != nil {
		res.stopFor(ctx, err)
		return
	}
	res.Review = verdict
	res.Provider = turn.agent.Provider
	res.Model = strings.TrimSpace(turn.agent.Model)
	res.Outcome = ResumeStepDone
}

func (s *ResumeStep) release(_ context.Context, logger *slog.Logger, wt *git.BranchWorktree, res *ResumeStepResult) {
	ref, err := wt.Release()
	if err != nil {
		res.attach(err)
		logger.Warn("worktree kept after the resumed step", "err", err)
	}
	if res.FixSHA == "" || res.PreservedRef == "" {
		if ref != "" {
			res.PreservedRef = ref
		}
		if res.Retained != nil && res.Retained.PreservedRef != "" {
			res.PreservedRef = res.Retained.PreservedRef
		}
	}
	if res.Outcome != ResumeStepDone {
		return
	}
	if res.Retained != nil {
		res.stop(ResumeStepFailed, ResumeStepNotRetained, errors.New("the checkout was kept for manual recovery"))
		return
	}
	if res.FixSHA != "" {
		cctx, cancel := hostcmd.CleanupContext()
		defer cancel()
		if err := s.verifyRef(cctx, res.PreservedRef, res.FixSHA); err != nil {
			res.stop(ResumeStepFailed, ResumeStepNotRetained, err)
		}
	}
}

func (r *ResumeStepResult) stop(outcome ResumeStepOutcome, reason ResumeStepReason, err error) ResumeStepResult {
	r.Outcome, r.Reason, r.Err = outcome, reason, err
	r.Review, r.Provider, r.Model = nil, "", ""
	return *r
}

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

func (w *issueWorker) resumeStep(logger *slog.Logger) *ResumeStep {
	s := &ResumeStep{
		records:       w.records,
		Config:        w.cfg,
		RepoRoot:      w.repoRoot,
		Worktrees:     w.wm,
		reviewACP:     w.reviewACP,
		appServer:     w.reviewAppServer,
		snapshot:      github.FetchPRSnapshot,
		CoderProvider: w.cfg.Coder.ResolvedCoder().Provider,
		RetryDelay:    w.poll,
		Logger:        logger,
		NewCoder: func(round int) runner.Coder {
			return w.newReviewFixCoder(fmt.Sprintf("resume-review-fix-%d", round), logger)
		},
	}
	if w.coderACP != nil {
		s.openIssueCoder = w.openIssueCoder
	}
	if w.gate != nil {
		s.coderTurn, s.openSession = w.gate.coderTurn, w.openSession
		s.approve = w.gate.authorizeLaunch
	}
	if len(w.cfg.Repository.DeclaredChecks()) > 0 {
		s.newChecks = w.newReviewChecks
	}
	if reviewEnabled(w.cfg) {
		s.agents = w.liveAgents()
		s.NewReviewer = func(agent config.AgentConfig, round int) runner.Reviewer {
			return w.gate.gateReviewer(runner.NewSubprocessReviewer(agent, runner.SubprocessOptions{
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
