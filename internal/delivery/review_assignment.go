package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
)

type reviewAssignment struct {
	history             []prompts.ReviewRound
	repoRoot, workDir   string
	skill               config.SkillRef
	logger              *slog.Logger
	issue               *github.Issue
	prURL, branch, head string
	round, maxRounds    int
}

type preparedReview struct {
	agent     config.AgentConfig
	prompt    string
	inventory *acpInventory
	appServer *appServerRevision
	head      string
	base      string
}

func (l *reviewLoop) prepareAssignment(ctx context.Context, a reviewAssignment, agent config.AgentConfig) (preparedReview, error) {
	if l.prepareReview == nil {
		return a.prepareFor(ctx, agent)
	}
	prepared, err := l.prepareReview(ctx, a, agent.Provider, agent.EffectiveTransport())
	prepared.agent = agent
	return prepared, err
}

func (a reviewAssignment) prepareFor(ctx context.Context, agent config.AgentConfig) (preparedReview, error) {
	prepared, err := a.prepare(ctx, agent.Provider, agent.EffectiveTransport())
	prepared.agent = agent
	return prepared, err
}

func (a reviewAssignment) prepare(ctx context.Context, provider, transport string) (preparedReview, error) {
	if transport == "acp" && provider == runner.ProviderAntigravity {
		return a.prepareACP(ctx)
	}
	if transport == transportAppServer && provider == runner.ProviderCodex {
		return a.prepareAppServer(ctx)
	}
	if transport != "headless" {
		return preparedReview{}, errors.New("unsupported reviewer transport")
	}
	prompt, err := buildReviewPrompt(a.logger, a.repoRoot, a.skill, a.issue, a.prURL, a.branch, a.round, a.maxRounds)
	if err != nil {
		return preparedReview{}, err
	}
	switch provider {
	case runner.ProviderClaude, runner.ProviderCodex:
		return a.preparePinnedReview(ctx, prompt)
	case runner.ProviderAntigravity:
		prompt, err = agyReviewPrompt(ctx, a.workDir, prompt, a.issue.Body)
	}
	return preparedReview{prompt: prompt}, err
}

type headlessReviewer func(agent config.AgentConfig, round int) runner.Reviewer
type acpReviewer func(context.Context, preparedReview) (*runner.ReviewResult, error)
type snapshotReader func(context.Context, string, string) (github.PRSnapshot, error)

func (p preparedReview) verifyRevision(ctx context.Context, prURL string, snapshot snapshotReader) error {
	i := p.inventory
	snap, err := snapshot(ctx, i.repo, prURL)
	if err != nil {
		return err
	}
	if !snap.URLVerified || !strings.EqualFold(snap.URL, prURL) || !snap.SameRepo || snap.State != "OPEN" || !snap.DraftKnown || !snap.IsDraft ||
		snap.BaseRefName != "main" || snap.HeadRefName != i.branch || snap.HeadSHA != i.head || snap.BaseSHA != i.base {
		return errors.New("published ACP review revision changed or unverified")
	}
	return nil
}

type reviewRoutes struct {
	snapshot  snapshotReader
	acp       acpReviewer
	appServer appServerReviewer
	headless  headlessReviewer
}

func (p preparedReview) run(ctx context.Context, a reviewAssignment, routes reviewRoutes) (*runner.ReviewResult, error) {
	snapshot, reviewACP, headless := routes.snapshot, routes.acp, routes.headless
	budget := 8 << 10
	if p.inventory != nil {
		budget = min(budget, maxACPAssignment-len(p.prompt))
	} else if p.agent.Provider == runner.ProviderAntigravity {
		budget = min(budget, maxAgyReviewBytes-len(p.prompt))
	}
	p.prompt = prompts.WithReviewHistory(p.prompt, a.history, budget)
	if p.appServer != nil {
		return p.runAppServer(ctx, a.prURL, snapshot, routes.appServer)
	}
	if p.agent.EffectiveTransport() == transportAppServer {
		return nil, &runner.NotStartedError{Err: fmt.Errorf("%w: missing verified revision", errAppServerReview)}
	}
	if p.inventory == nil {
		if p.head != "" {
			if err := verifyPinnedReviewCheckout(ctx, a.workDir, a.branch, p.head); err != nil {
				return nil, &runner.NotStartedError{Err: errors.Join(err, ctx.Err())}
			}
		}
		result, err := headless(p.agent, a.round).Review(ctx, p.prompt, a.workDir)
		if err == nil && result != nil && p.base != "" {
			result.BaseSHA, result.BaseMayAdvance = p.base, true
		}
		return result, err
	}
	if reviewACP == nil || snapshot == nil {
		return nil, errors.New("ACP review unavailable")
	}
	if err := p.verifyRevision(ctx, a.prURL, snapshot); err != nil {
		return nil, err
	}
	result, err := reviewACP(ctx, p)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, errors.New("missing ACP result")
	}
	if err := p.verifyRevision(ctx, a.prURL, snapshot); err != nil {
		return nil, err
	}
	result.BaseSHA = p.inventory.base
	return result, nil
}

func (w *issueWorker) reviewACP(ctx context.Context, p preparedReview) (*runner.ReviewResult, error) {
	if w.wm == nil {
		return nil, errors.New("missing ACP runtime directory")
	}
	root := w.wm.RuntimeRoot()
	run := filepath.Base(root)
	if tr := traceFrom(ctx); tr != nil {
		run = tr.sum.RunID
	}
	i := p.inventory
	scope := store.AttemptScope{Repository: i.repo, Issue: i.issue, Role: "reviewer", Round: i.round, Run: run, Base: i.base, Head: i.head}
	return p.reviewACP(ctx, w.gate, root, scope, p.agent, acp.NativeCommand)
}
