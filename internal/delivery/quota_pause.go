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
	"dumb-factory/internal/runner"
)

// Harness roles reported to the pause coordinator.
const (
	roleImplementation = "implementation"
	roleFix            = "fix"
	roleConflict       = "conflict"
	roleArchive        = "archive"
	roleReview         = "review"
)

// errProviderPaused is returned instead of invoking a harness whose provider
// is paused (continuous mode) or exhausted for the --once batch. The error
// chain also carries the QuotaError that exhausted the provider, when known.
var errProviderPaused = errors.New("harness provider quota pause; call skipped")

// providerGate applies harness quota pauses to the workflow.
//
// In continuous mode it wraps the shared runner.PauseCoordinator: the
// implementation role waits for the pause to end outside any subprocess
// deadline, while the other roles skip the call during a pause and their
// callers decide whether to wait (the review loop waits with waitAvailable
// and repeats only the interrupted review or fix). Under --once it never waits: the
// first verified quota failure marks the provider exhausted for the rest
// of the batch and every later call to it is skipped, including idle
// reconciliation.
//
// A nil *providerGate disables quota handling and calls through.
type providerGate struct {
	authorize func(context.Context, github.Issue) error
	pauses    *runner.PauseCoordinator
	once      bool
	// provider is the canonical coder provider gating dispatch.
	provider string
	logger   *slog.Logger
	// clock times waits; it must match the coordinator's clock.
	clock runner.Clock
	// observe, when set, receives the --once exhaustion of a provider as a
	// sanitized transition. Continuous mode reports through the pause
	// coordinator's own observer instead. It must not block.
	observe runner.PauseObserver

	mu        sync.Mutex
	exhausted map[string]*runner.QuotaError // --once only
}

// newConfiguredProviderGate binds dispatch to the configured coder and
// shares pause observations across roles.
func newConfiguredProviderGate(coder config.AgentConfig, once bool, logger *slog.Logger, observe runner.PauseObserver) *providerGate {
	var pauses *runner.PauseCoordinator
	if !once {
		pauses = runner.NewPauseCoordinator(runner.PauseOptions{Logger: logger, Observer: observe})
	}
	g := newProviderGate(pauses, nil, once, coder.ResolvedCoder().Provider, logger)
	g.observe = observe
	return g
}

// newProviderGate returns a gate for the coder provider. pauses may be nil
// under once; it is required in continuous mode.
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

// canonicalProvider maps a configured provider to the coordinator key.
func canonicalProvider(p string) string {
	return config.AgentConfig{Provider: p}.ResolvedCoder().Provider
}

// exhaustedErr returns the sticky --once quota error of provider, if any.
func (g *providerGate) exhaustedErr(provider string) *runner.QuotaError {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.exhausted[provider]
}

// markExhausted records a --once quota failure; the first one per provider
// is kept and logged.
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

// ExhaustedProviders lists the providers exhausted in this --once batch with
// their reset times, sorted for stable logs. It is empty in continuous mode.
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

// skipped returns the error reported for a call that was not invoked.
func skipped(provider string, qe *runner.QuotaError) error {
	if qe != nil {
		return fmt.Errorf("%w (%s): %w", errProviderPaused, provider, qe)
	}
	return fmt.Errorf("%w (%s)", errProviderPaused, provider)
}

// invoke runs call under the gate without ever waiting: when the provider is
// paused (continuous mode) or exhausted (--once) the call is skipped and an
// errProviderPaused error is returned.
func (g *providerGate) invoke(ctx context.Context, provider, role string, call func(context.Context) error) error {
	if g == nil {
		return call(ctx)
	}
	provider = canonicalProvider(provider)
	if g.once {
		if qe := g.exhaustedErr(provider); qe != nil {
			g.logger.Warn("skipping harness call: provider quota exhausted in this --once batch", "provider", provider, "role", role)
			return skipped(provider, qe)
		}
		if err := g.authorizeLaunch(ctx); err != nil {
			return err
		}
		err := call(ctx)
		if qe, ok := runner.AsQuotaError(err); ok {
			g.markExhausted(provider, role, qe)
		}
		return err
	}
	permit, ok := g.pauses.TryAcquire(provider, role)
	if !ok {
		g.logger.Warn("skipping harness call: provider paused", g.pauseAttrs(provider, role)...)
		return skipped(provider, nil)
	}
	err := g.authorizeLaunch(ctx)
	if err == nil {
		err = call(ctx)
	}
	permit.Done(err)
	return err
}

// pauseAttrs returns log attributes describing the pause of provider. The
// next attempt is only reported when known: while a recovery probe is in
// flight it is logged as probing instead.
func (g *providerGate) pauseAttrs(provider, role string) []any {
	attrs := []any{"provider", provider, "role", role}
	st := g.pauses.Status(provider)
	switch {
	case st.Probing:
		attrs = append(attrs, "probing", true)
	case !st.NextAttempt.IsZero():
		attrs = append(attrs, "next_attempt", st.NextAttempt.UTC().Format(time.RFC3339))
	}
	return attrs
}

// DispatchReady reports whether new issues may be dispatched. When the coder
// provider is paused it returns a channel closed on the next pause change
// and the next attempt time (zero while a recovery probe is in flight), so
// the scheduler sleeps instead of polling GitHub. Under once it always
// reports ready: a single batch is dispatched before any quota failure.
func (g *providerGate) DispatchReady() (bool, <-chan struct{}, time.Time) {
	if g == nil || g.once {
		return true, nil, time.Time{}
	}
	changes := g.pauses.Changes()
	if g.pauses.Available(g.provider) {
		return true, nil, time.Time{}
	}
	st := g.pauses.Status(g.provider)
	if st.Probing {
		return false, changes, time.Time{}
	}
	return false, changes, st.NextAttempt
}

// waitAvailable blocks until a call to provider could be admitted or ctx is
// done. It never reserves a probe: the following Acquire does.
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
	// Time spent here is wait time of the run, kept apart from the
	// execution time of the invocation that follows.
	tr := traceFrom(ctx)
	var waitStart time.Time
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		changes := g.pauses.Changes()
		if g.pauses.Available(provider) {
			if !waitStart.IsZero() {
				tr.noteWait(g.clock.Now().Sub(waitStart))
			}
			return nil
		}
		if waitStart.IsZero() {
			waitStart = g.clock.Now()
			tr.noteProvider(provider)
			tr.progress(describePause(provider), 0)
		}
		var timerC <-chan time.Time
		var timer runner.Timer
		if st := g.pauses.Status(provider); !st.Probing {
			timer = g.clock.NewTimer(max(st.NextAttempt.Sub(g.clock.Now()), time.Millisecond))
			timerC = timer.C()
		}
		select {
		case <-ctx.Done():
		case <-changes:
		case <-timerC:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

type launchIssueKey struct{}

func (g *providerGate) authorizeLaunch(ctx context.Context) error {
	if g.authorize == nil {
		return nil
	}
	issue, _ := ctx.Value(launchIssueKey{}).(github.Issue)
	return g.authorize(ctx, issue)
}

// gatedCoder runs a coder under the provider gate.
type gatedCoder struct {
	gate     *providerGate
	inner    runner.Coder
	provider string
	role     string
}

// Run implements runner.Coder. It never waits for a paused provider.
func (c gatedCoder) Run(ctx context.Context, prompt, workDir string) (*runner.CoderResult, error) {
	var resp *runner.CoderResult
	err := c.gate.invoke(ctx, c.provider, c.role, func(ctx context.Context) error {
		var err error
		resp, err = tracedCoderRun(ctx, c.inner, c.role, c.provider, prompt, workDir)
		return err
	})
	return resp, err
}

// gatedReviewer runs a reviewer under the provider gate.
type gatedReviewer struct {
	gate     *providerGate
	inner    runner.Reviewer
	provider string
}

// Review implements runner.Reviewer. It never waits for a paused provider.
func (r gatedReviewer) Review(ctx context.Context, prompt, workDir string) (*runner.ReviewResult, error) {
	var resp *runner.ReviewResult
	err := r.gate.invoke(ctx, r.provider, roleReview, func(ctx context.Context) error {
		var err error
		resp, err = tracedReviewerRun(ctx, r.inner, r.provider, prompt, workDir)
		return err
	})
	return resp, err
}

// gateCoder wraps c for role, or returns it unchanged when g is nil.
func (g *providerGate) gateCoder(c *runner.SubprocessCoder, role string) runner.Coder {
	if g == nil {
		return c
	}
	return gatedCoder{gate: g, inner: c, provider: c.EffectiveProvider(), role: role}
}

// gateReviewer wraps r, or returns it unchanged when g is nil.
func (g *providerGate) gateReviewer(r *runner.SubprocessReviewer) runner.Reviewer {
	if g == nil {
		return r
	}
	return gatedReviewer{gate: g, inner: r, provider: r.EffectiveProvider()}
}

// implementationResume is appended to the workflow prompt when an
// implementation interrupted by a provider quota resumes in the retained
// worktree.
const implementationResume = `

---

## Resuming after a provider quota pause

A previous run of this task was interrupted because the coding harness reached its usage limit. The worktree was kept as it was, including any feature branch, commits and uncommitted edits.

Before editing anything:
- Inspect ` + "`git status`" + `, ` + "`git branch --show-current`" + ` and ` + "`git log --oneline origin/main..HEAD`" + `.
- If a feature branch for this issue already exists, stay on it; do not recreate it from origin/main.
- Continue from the existing changes. Never reset, stash, clean or discard them.
- Finish the remaining work, rerun every required check and commit, then return the structured JSON response.
`

// errImplementationStale reports that the issue may no longer be worked on
// after a pause: it was closed, claimed by an open PR or lost its worktree.
var errImplementationStale = errors.New("issue no longer eligible after quota pause")

// implement runs the implementation coder. In continuous mode availability
// is checked before every invocation, including the first: whenever the
// provider is paused, or an attempt hits a verified quota failure, the worker
// keeps its worktree and partial edits, waits for the shared pause to end
// (outside the subprocess timeout), and revalidates the worktree and the
// issue before trying again. The admission itself never blocks, so the
// harness only starts right after a successful revalidation. A resume after
// a quota failure stays on the same provider with a continuation
// instruction. Under --once or without a gate the first outcome is returned
// unchanged.
func (w *issueWorker) implement(ctx context.Context, logger *slog.Logger, issue *github.Issue, prompt, dir string, coder runner.Coder, provider string) (*runner.CoderResult, error) {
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
	attemptPrompt := prompt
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
		}
		// Admission must not block: a wait here would skip the
		// revalidation above, so a lost race goes back to waiting.
		permit, ok := g.pauses.TryAcquire(provider, roleImplementation)
		if !ok {
			logger.Info("implementation waiting for provider quota pause; keeping slot, claim and worktree",
				append(g.pauseAttrs(provider, roleImplementation), "attempt", attempt, "worktree", dir)...)
			waited = true
			continue
		}
		if attempt > 1 {
			logger.Info("resuming implementation after quota pause", "provider", provider, "attempt", attempt, "probe", permit.Probe())
		}
		if err := g.authorizeLaunch(ctx); err != nil {
			permit.Done(err)
			return nil, err
		}
		resp, err := tracedCoderRun(ctx, coder, roleImplementation, provider, attemptPrompt, dir)
		permit.Done(err)
		qe, quota := runner.AsQuotaError(err)
		if !quota {
			return resp, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		logger.Warn("implementation paused by provider quota; keeping slot, claim and worktree",
			"provider", qe.Provider, "attempt", attempt, "reset_known", qe.ResetKnown(), "worktree", dir)
		attempt++
		attemptPrompt = prompt + implementationResume
		waited = true
	}
}

// revalidateAfterPause checks that the worktree still exists and that the
// issue is still open and unclaimed before resuming. A failed GitHub query
// is retried after the poll interval so a transient error never discards the
// retained edits. It never resets edits itself.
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
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// githubIssueRevalidator returns the post-pause ownership check: the issue
// must still be open and must not be claimed by an open PR.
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
