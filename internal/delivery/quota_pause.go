package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
)

const (
	roleImplementation = "implementation"
	roleFix            = "fix"
	roleConflict       = "conflict"
	roleCheckRepair    = "check-repair"
	roleArchive        = "archive"
	roleFeatureArchive = "feature-archive"
	roleReview         = "review"
)

var errProviderPaused = errors.New("harness provider quota pause; call skipped")

type providerGate struct {
	authorize        func(context.Context, github.Issue) error
	authorizeArchive func(context.Context, github.MilestoneInfo) error
	pauses           *runner.PauseCoordinator
	agents           *config.LiveAgents
	once             bool
	provider         string
	logger           *slog.Logger
	clock            runner.Clock
	coderWaitDelay   time.Duration
	observe          runner.PauseObserver

	mu        sync.Mutex
	exhausted map[string]*runner.QuotaError
}

func newConfiguredProviderGate(coder config.AgentConfig, once bool, logger *slog.Logger, observe runner.PauseObserver) *providerGate {
	var pauses *runner.PauseCoordinator
	if !once {
		pauses = runner.NewPauseCoordinator(runner.PauseOptions{Logger: logger, Observer: observe})
	}
	g := newProviderGate(pauses, nil, once, coder.ResolvedCoder().Provider, logger)
	g.observe = observe
	return g
}

func newProviderGate(pauses *runner.PauseCoordinator, clock runner.Clock, once bool, coderProvider string, logger *slog.Logger) *providerGate {
	if clock == nil {
		clock = runner.SystemClock{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	if pauses == nil && !once {
		pauses = runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: logger})
	}
	return &providerGate{
		pauses:    pauses,
		once:      once,
		provider:  canonicalProvider(coderProvider),
		logger:    logger,
		clock:     clock,
		exhausted: map[string]*runner.QuotaError{},
	}
}

func (g *providerGate) follow(agents *config.LiveAgents) {
	g.agents = agents
	if agents == nil || g.pauses == nil {
		return
	}
	agents.Notify(func(snapshot config.AgentSnapshot) {
		selections := map[config.AgentRole]runner.ModelSelection{
			config.AgentCoder: modelSelection(snapshot.Coder.Settings.AgentConfig()),
		}
		if snapshot.Reviewer.Enabled {
			selections[config.AgentReviewer] = modelSelection(snapshot.Reviewer.Settings.AgentConfig())
		}
		g.pauses.SelectModels(selections)
	})
}

func modelSelection(agent config.AgentConfig) runner.ModelSelection {
	call := agentCall(agent, agent.Provider, "")
	return runner.ModelSelection{Provider: call.Provider, Model: call.Model, Transport: call.Transport, Binary: call.Binary}
}

func (g *providerGate) pauseCall(turn *agentTurn, selection agentSelection, provider, role string) runner.PauseCall {
	call := runner.PauseCall{Provider: provider, Role: role}
	if turn == nil || g.agents == nil {
		return call
	}
	call = agentCall(selection.agent, provider, role)
	call.Transport = turn.transport(selection.agent)
	if turn.live != nil {
		call.Agent = turn.role
	}
	return call
}

func agentCall(agent config.AgentConfig, provider, role string) runner.PauseCall {
	return runner.PauseCall{
		Provider: provider, Role: role, Model: strings.TrimSpace(agent.Model),
		Transport: agent.EffectiveTransport(), Binary: agent.EffectiveBinary(),
	}
}

func (g *providerGate) admit(ctx context.Context, provider, role string) (*runner.Permit, runner.PauseCall, bool) {
	call := runner.PauseCall{Provider: provider, Role: role}
	if turn := agentTurnFrom(ctx); turn != nil {
		call = g.pauseCall(turn, turn.agentSelection, provider, role)
	}
	permit, ok := g.pauses.TryAcquireCall(call)
	return permit, call, ok
}

func (g *providerGate) runAdmitted(ctx context.Context, permit *runner.Permit, role string, call func(context.Context) error) error {
	defer permit.Release()
	if err := g.authorizeLaunch(ctx, role); err != nil {
		return err
	}
	if err := agentTurnFrom(ctx).verifyLaunch(); err != nil {
		return err
	}
	ctx, called := launch.TrackCall(ctx)
	ctx = launch.Guard(ctx, func(start func() error) error {
		if !called.Load() && !permit.Valid() {
			return skipped(permit.Provider(), nil)
		}
		return start()
	})
	ctx = launch.CheckModel(ctx, func(model string) error {
		if !called.Load() && !permit.ValidFor(model) {
			return skipped(permit.Provider(), nil)
		}
		return nil
	})
	err := call(ctx)
	if _, quota := runner.AsQuotaError(err); err == nil || quota || called.Load() {
		permit.Done(err)
	}
	return err
}

func canonicalProvider(p string) string {
	return config.AgentConfig{Provider: p}.ResolvedCoder().Provider
}

func (g *providerGate) exhaustedErr(provider string) *runner.QuotaError {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.exhausted[provider]
}

func (g *providerGate) markExhausted(provider, role string, qe *runner.QuotaError) {
	g.mu.Lock()
	_, seen := g.exhausted[provider]
	if !seen {
		g.exhausted[provider] = qe
	}
	g.mu.Unlock()
	if seen {
		return
	}
	if g.observe != nil {
		ev := runner.PauseEvent{Kind: runner.PauseEventPaused, Time: g.clock.Now().UTC(), Provider: provider, Role: role, Reason: qe.Reason}
		if qe.ResetKnown() {
			ev.ResetAt = qe.ResetAt.UTC()
		}
		g.observe(ev)
	}
	attrs := []any{"provider", provider, "role", role, "reason", qe.Reason}
	if qe.ResetKnown() {
		attrs = append(attrs, "reset_at", qe.ResetAt.UTC().Format(time.RFC3339))
	} else {
		attrs = append(attrs, "reset_at", "unknown")
	}
	g.logger.Error("harness quota reached (--once); not waiting for reset and skipping further calls to this provider", attrs...)
}

func (g *providerGate) ExhaustedProviders() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.exhausted))
	for p, qe := range g.exhausted {
		reset := "unknown"
		if qe.ResetKnown() {
			reset = qe.ResetAt.UTC().Format(time.RFC3339)
		}
		out = append(out, p+"@"+reset)
	}
	sort.Strings(out)
	return out
}

func skipped(provider string, qe *runner.QuotaError) error {
	if qe != nil {
		return fmt.Errorf("%w (%s): %w", errProviderPaused, provider, qe)
	}
	return fmt.Errorf("%w (%s)", errProviderPaused, provider)
}

func (g *providerGate) invoke(ctx context.Context, provider, role string, call func(context.Context) error) error {
	if err := shutdown.Admit(ctx); err != nil {
		return err
	}
	if g == nil {
		return call(ctx)
	}
	provider = canonicalProvider(provider)
	if g.once {
		if qe := g.exhaustedErr(provider); qe != nil {
			g.logger.Warn("skipping harness call: provider quota exhausted in this --once batch", "provider", provider, "role", role)
			return skipped(provider, qe)
		}
		if err := g.authorizeLaunch(ctx, role); err != nil {
			return err
		}
		err := call(ctx)
		if qe, ok := runner.AsQuotaError(err); ok {
			g.markExhausted(provider, role, qe)
		}
		return err
	}
	permit, paused, ok := g.admit(ctx, provider, role)
	if !ok {
		g.logger.Warn("skipping harness call: provider paused", g.pauseAttrs(paused)...)
		return skipped(provider, nil)
	}
	return g.runAdmitted(ctx, permit, role, call)
}

func (g *providerGate) pauseAttrs(call runner.PauseCall) []any {
	attrs := []any{"provider", call.Provider, "role", call.Role}
	st := g.pauses.CallStatus(call)
	switch {
	case st.Available:
	case st.RetryAt.IsZero():
		attrs = append(attrs, "probing", true)
	default:
		attrs = append(attrs, "next_attempt", st.RetryAt.UTC().Format(time.RFC3339))
	}
	return attrs
}

func (g *providerGate) DispatchReady() (bool, <-chan struct{}, time.Time) {
	if g == nil || g.once {
		return true, nil, time.Time{}
	}
	changes := g.pauses.Changes()
	st := g.pauses.CallStatus(g.coderCall(nil))
	if st.Available {
		return true, nil, time.Time{}
	}
	return false, changes, st.RetryAt
}

func (g *providerGate) coderCall(pinned *config.AgentConfig) runner.PauseCall {
	if pinned != nil {
		return agentCall(*pinned, pinned.Provider, "")
	}
	if g.agents == nil {
		return runner.PauseCall{Provider: g.provider}
	}
	coder := g.agents.Snapshot().Coder.Settings.AgentConfig()
	call := agentCall(coder, coder.Provider, "")
	call.Agent = config.AgentCoder
	return call
}

func (g *providerGate) canRepair(pinned *config.AgentConfig) (bool, time.Time) {
	if g == nil || g.once {
		return true, time.Time{}
	}
	call := g.coderCall(pinned)
	call.Transport = headlessTransport
	st := g.pauses.CallStatus(call)
	return st.Available, st.RetryAt
}

func (g *providerGate) canStart(pinned *config.AgentConfig) (bool, time.Time) {
	if g == nil || g.once {
		return true, time.Time{}
	}
	if pinned == nil {
		ready, _, next := g.DispatchReady()
		return ready, next
	}
	st := g.pauses.CallStatus(g.coderCall(pinned))
	return st.Available, st.RetryAt
}

func (g *providerGate) waitAvailable(ctx context.Context, provider string) error {
	provider = canonicalProvider(provider)
	if g.once {
		if err := ctx.Err(); err != nil {
			return err
		}
		if qe := g.exhaustedErr(provider); qe != nil {
			return skipped(provider, qe)
		}
		return nil
	}
	tr := traceFrom(ctx)
	turn := agentTurnFrom(ctx)
	wait, stop := shutdown.WaitContext(ctx)
	defer stop()
	var waitStart time.Time
	for {
		if wait.Err() != nil {
			return shutdown.WaitErr(ctx)
		}
		changes := g.pauses.Changes()
		current, switched := turn.watch()
		left := switched != nil && canonicalProvider(current.agent.Provider) != provider
		st := g.pauses.CallStatus(g.pauseCall(turn, current, provider, ""))
		if left || st.Available {
			if !waitStart.IsZero() {
				tr.noteWait(g.clock.Now().Sub(waitStart))
			}
			return nil
		}
		if waitStart.IsZero() {
			waitStart = g.clock.Now()
			endPause := tr.beginLimitPause(provider, waitStart)
			defer func() { endPause(g.clock.Now()) }()
			tr.noteProvider(provider)
			tr.progress(describePause(provider), 0)
		}
		var timerC <-chan time.Time
		var timer runner.Timer
		if !st.RetryAt.IsZero() {
			timer = g.clock.NewTimer(max(st.RetryAt.Sub(g.clock.Now()), time.Millisecond))
			timerC = timer.C()
		}
		select {
		case <-wait.Done():
		case <-changes:
		case <-switched:
		case <-timerC:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

type launchIssueKey struct{}
type launchArchiveKey struct{}
type launchFeatureArchiveKey struct{}

func (g *providerGate) authorizeLaunch(ctx context.Context, role string) error {
	authorizeFeature, _ := ctx.Value(launchFeatureArchiveKey{}).(func(context.Context) error)
	if role == roleFeatureArchive || authorizeFeature != nil {
		if role != roleFeatureArchive || authorizeFeature == nil {
			return errFeatureArchiveLaunch
		}
		return authorizeFeature(ctx)
	}
	if role == roleArchive && g.authorize != nil {
		ms, ok := ctx.Value(launchArchiveKey{}).(github.MilestoneInfo)
		if !ok || g.authorizeArchive == nil {
			return errors.New("archive launch requires an enabled milestone workflow")
		}
		return g.authorizeArchive(ctx, ms)
	}
	if g.authorize == nil {
		return nil
	}
	issue, _ := ctx.Value(launchIssueKey{}).(github.Issue)
	return g.authorize(ctx, issue)
}

type gatedCoder struct {
	gate     *providerGate
	inner    runner.Coder
	provider string
	role     string
}

func (c gatedCoder) Run(ctx context.Context, prompt, workDir string) (*runner.CoderResult, error) {
	return c.run(ctx, prompt, workDir, nil)
}

func (c gatedCoder) run(ctx context.Context, prompt, workDir string, prepare func(context.Context) error) (*runner.CoderResult, error) {
	var resp *runner.CoderResult
	provider := agentTurnFrom(ctx).provider(c.provider)
	err := c.gate.invoke(ctx, provider, c.role, func(ctx context.Context) error {
		if prepare != nil {
			if err := prepare(ctx); err != nil {
				return err
			}
		}
		var err error
		resp, err = tracedCoderRun(ctx, c.inner, c.role, provider, prompt, workDir)
		return err
	})
	return resp, err
}

type gatedReviewer struct {
	gate     *providerGate
	inner    runner.Reviewer
	provider string
}

func (r gatedReviewer) Review(ctx context.Context, prompt, workDir string) (*runner.ReviewResult, error) {
	var resp *runner.ReviewResult
	err := r.gate.invoke(ctx, r.provider, roleReview, func(ctx context.Context) error {
		var err error
		resp, err = tracedReviewerRun(ctx, r.inner, r.provider, prompt, workDir)
		return err
	})
	return resp, err
}

func (g *providerGate) newSubprocessCoder(agent config.AgentConfig, opts runner.SubprocessOptions) *runner.SubprocessCoder {
	coder := runner.NewSubprocessCoder(agent, opts)
	if g != nil {
		coder.WaitDelay = g.coderWaitDelay
	}
	return coder
}

func (g *providerGate) gateCoder(c *runner.SubprocessCoder, role string) runner.Coder {
	if role == roleConflict {
		c.EditOnly = true
	}
	if g == nil {
		return c
	}
	return gatedCoder{gate: g, inner: c, provider: c.EffectiveProvider(), role: role}
}

func (g *providerGate) gateReviewer(r *runner.SubprocessReviewer) runner.Reviewer {
	if g == nil {
		return r
	}
	return gatedReviewer{gate: g, inner: r, provider: r.EffectiveProvider()}
}

var errImplementationStale = errors.New("issue no longer eligible after quota pause")

func (w *issueWorker) implement(ctx context.Context, logger *slog.Logger, issue *github.Issue, prompt, dir string, coder runner.Coder, provider string, collect implementationSnapshot) (*runner.CoderResult, error) {
	return w.implementVerified(ctx, logger, issue, prompt, dir, coder, provider, collect, nil)
}

func (w *issueWorker) implementVerified(ctx context.Context, logger *slog.Logger, issue *github.Issue, prompt, dir string, coder runner.Coder, provider string,
	collect implementationSnapshot, verifyFresh func(ctx context.Context, waited bool) error,
) (*runner.CoderResult, error) {
	g := w.gate
	if g == nil {
		return tracedCoderRun(ctx, coder, roleImplementation, canonicalProvider(provider), prompt, dir)
	}
	if g.once {
		var resp *runner.CoderResult
		err := g.invoke(ctx, provider, roleImplementation, func(ctx context.Context) error {
			var err error
			resp, err = tracedCoderRun(ctx, coder, roleImplementation, canonicalProvider(provider), prompt, dir)
			return err
		})
		return resp, err
	}
	provider = canonicalProvider(provider)
	turn := agentTurnFrom(ctx)
	attempt := 1
	waited := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if waited {
			if err := g.waitAvailable(ctx, provider); err != nil {
				return nil, err
			}
			if err := w.revalidateAfterPause(ctx, logger, issue, dir); err != nil {
				return nil, err
			}
			if turn.refresh() {
				logCoderChange(logger, turn.agent, dir)
			}
			if turn.usesACP() {
				return nil, errCoderTransport
			}
			provider = turn.provider(provider)
		}
		if err := shutdown.Admit(ctx); err != nil {
			return nil, err
		}
		attemptPrompt := prompt
		if attempt == 1 && verifyFresh != nil {
			if err := verifyFresh(ctx, waited); err != nil {
				return nil, err
			}
		}
		if attempt > 1 {
			retry, err := implementationRetryPrompt(ctx, dir, collect)
			if err != nil {
				return nil, err
			}
			attemptPrompt += retry
		}
		permit, paused, ok := g.admit(ctx, provider, roleImplementation)
		if !ok {
			logger.Info("implementation waiting for provider quota pause; keeping slot, claim and worktree",
				append(g.pauseAttrs(paused), "attempt", attempt, "worktree", dir)...)
			waited = true
			continue
		}
		var resp *runner.CoderResult
		err := g.runAdmitted(ctx, permit, roleImplementation, func(ctx context.Context) error {
			if err := shutdown.WaitErr(ctx); err != nil {
				return err
			}
			if attempt > 1 {
				logger.Info("resuming implementation after quota pause", "provider", provider, "attempt", attempt, "probe", permit.Probe())
			}
			var err error
			resp, err = tracedCoderRun(ctx, coder, roleImplementation, provider, attemptPrompt, dir)
			return err
		})
		if errors.Is(err, errCoderChanged) {
			logger.Info("coder settings changed before launch; rechecking the implementation", "worktree", dir)
			waited = true
			continue
		}
		if errors.Is(err, errProviderPaused) {
			logger.Info("provider quota changed before launch; implementation waits again", "attempt", attempt, "worktree", dir)
			waited = true
			continue
		}
		qe, quota := runner.AsQuotaError(err)
		if !quota {
			return resp, err
		}
		if writersMayRun(err) {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		logger.Warn("implementation paused by provider quota; keeping slot, claim and worktree",
			"provider", qe.Provider, "attempt", attempt, "reset_known", qe.ResetKnown(), "worktree", dir)
		attempt++
		waited = true
	}
}

func (w *issueWorker) revalidateAfterPause(ctx context.Context, logger *slog.Logger, issue *github.Issue, dir string) error {
	for {
		if _, err := os.Stat(dir); err != nil {
			return fmt.Errorf("%w: worktree %s: %w", errImplementationStale, dir, err)
		}
		if w.revalidate == nil {
			return nil
		}
		err := w.revalidate(ctx, issue.Number)
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errImplementationStale):
			return err
		}
		wait := w.poll
		if wait <= 0 {
			wait = time.Second
		}
		logger.Warn("could not revalidate issue after quota pause; retrying", "err", err, "wait", wait.String())
		if err := shutdown.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func githubIssueRevalidator(owner, repo string) func(ctx context.Context, n int) error {
	return func(ctx context.Context, n int) error {
		iss, err := github.GetIssue(ctx, owner, repo, n)
		if err != nil {
			return fmt.Errorf("revalidate issue #%d: %w", n, err)
		}
		if !strings.EqualFold(iss.State, "open") {
			return fmt.Errorf("%w: issue #%d is %s", errImplementationStale, n, strings.ToLower(iss.State))
		}
		claims, err := github.OpenPRClaimedIssues(ctx, owner, repo)
		if err != nil {
			return fmt.Errorf("revalidate claims for issue #%d: %w", n, err)
		}
		if url, ok := claims[n]; ok {
			return fmt.Errorf("%w: issue #%d is claimed by %s", errImplementationStale, n, url)
		}
		return nil
	}
}

func (g *providerGate) DispatchChanges() <-chan struct{} {
	if g == nil || g.once {
		return nil
	}
	return g.pauses.Changes()
}
