package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type liveReviewCall struct {
	agent  config.AgentConfig
	round  int
	prompt string
}

type liveReviewer struct {
	t      *testing.T
	live   *config.LiveAgents
	clock  *firingClock
	pauses *runner.PauseCoordinator
	gate   *providerGate

	mu     sync.Mutex
	calls  []liveReviewCall
	answer func(call int, agent config.AgentConfig) (*runner.ReviewResult, error)
}

func liveReviewerConfig() *config.Config {
	return &config.Config{
		Repo:     "o/r",
		Coder:    config.AgentConfig{Provider: "claude", Model: "coder"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude", Model: "m1"}, MaxRounds: 3},
	}
}

func newLiveReviewer(t *testing.T, cfg *config.Config) *liveReviewer {
	t.Helper()
	r := &liveReviewer{t: t, live: config.NewLiveAgents(cfg), clock: &firingClock{now: time.Now().Truncate(time.Second)}}
	r.pauses = runner.NewPauseCoordinator(runner.PauseOptions{Clock: r.clock, Logger: discardLogger()})
	r.gate = newProviderGate(r.pauses, r.clock, false, "claude", discardLogger())
	r.gate.follow(r.live)
	r.answer = func(int, config.AgentConfig) (*runner.ReviewResult, error) { return approve(), nil }
	return r
}

type liveReviewRun func(context.Context, string, string) (*runner.ReviewResult, error)

func (f liveReviewRun) Review(ctx context.Context, prompt, dir string) (*runner.ReviewResult, error) {
	return f(ctx, prompt, dir)
}

func (r *liveReviewer) reviewer(agent config.AgentConfig, round int) runner.Reviewer {
	return gatedReviewer{gate: r.gate, provider: agent.Provider, inner: liveReviewRun(func(ctx context.Context, prompt, _ string) (*runner.ReviewResult, error) {
		if err := launch.Start(ctx, &fakeLaunch{}); err != nil {
			return nil, err
		}
		r.mu.Lock()
		r.calls = append(r.calls, liveReviewCall{agent, round, prompt})
		n := len(r.calls)
		r.mu.Unlock()
		return r.answer(n, agent)
	})}
}

func (r *liveReviewer) set(role config.AgentRole, provider, model string) {
	r.t.Helper()
	change := config.AgentChange{Model: &model}
	if provider != "" {
		change.Provider = &provider
	}
	if _, err := r.live.Switch(role, change); err != nil {
		r.t.Error(err)
	}
}

func (r *liveReviewer) change(role config.AgentRole, change config.AgentChange) {
	r.t.Helper()
	if _, err := r.live.Switch(role, change); err != nil {
		r.t.Error(err)
	}
}

func (r *liveReviewer) ran() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ran []string
	for _, call := range r.calls {
		ran = append(ran, call.agent.Provider+"/"+call.agent.Model)
	}
	return strings.Join(ran, " ")
}

func (r *liveReviewer) wantRan(want string) {
	r.t.Helper()
	if got := r.ran(); got != want {
		r.t.Fatalf("reviews = %q, want %q", got, want)
	}
}

func (r *liveReviewer) loop(gh *fakeGH) *recordedLoop {
	r.t.Helper()
	l := newRecordedLoop(r.t, 3, &fakeReviewer{}, successCoder(), gh)
	l.reviewerCfg = liveReviewerConfig().Reviewer
	l.agents, l.newReviewer = r.live, r.reviewer
	l.waitProvider, l.retryDelay = r.gate.waitAvailable, time.Millisecond
	return l
}

func (r *liveReviewer) pausedAnswer(call int, agent config.AgentConfig) (*runner.ReviewResult, error) {
	if call == 1 {
		return nil, &runner.QuotaError{Provider: agent.Provider, Role: "reviewer", Reason: runner.QuotaReasonUsageLimit, ResetAt: r.clock.Now().Add(time.Hour)}
	}
	return approve(), nil
}

func (r *liveReviewer) asleep() {
	r.t.Helper()
	waitFor(r.t, "the review to wait for its provider", func() bool { return r.clock.timerCount() == 1 })
}

func receiveOutcome[T any](t *testing.T, done <-chan T) T {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("the review did not continue")
		panic("unreachable")
	}
}

func startReview(t *testing.T, l *reviewLoop) <-chan reviewOutcome {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan reviewOutcome, 1)
	go func() { done <- l.run(ctx) }()
	return done
}

func TestReviewWaitingForQuotaContinuesWithTheNewReviewer(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	r.answer = r.pausedAnswer
	gh := &fakeGH{}
	l := r.loop(gh)
	done := startReview(t, l.reviewLoop)
	r.asleep()
	r.set(config.AgentReviewer, "codex", "m2")

	if got := receiveOutcome(t, done); got != reviewApproved {
		t.Fatalf("outcome = %v (%s)", got, l.escalation)
	}
	r.wantRan("claude/m1 codex/m2")
	if r.calls[0].round != 1 || r.calls[1].round != 1 {
		t.Errorf("rounds = %d and %d, want the same round", r.calls[0].round, r.calls[1].round)
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "round 1/3") || !strings.Contains(gh.comments[0], "codex (m2)") || gh.readies != 1 || len(gh.labels) != 0 {
		t.Errorf("comments=%q readies=%d labels=%v", gh.comments, gh.readies, gh.labels)
	}
	if st := r.pauses.Status("claude"); !st.Paused || st.Probing || !st.NextAttempt.Equal(r.clock.Now().Add(time.Hour)) {
		t.Errorf("former provider = %+v, want its pause unchanged", st)
	}
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	_, err := gatedCoder{gate: r.gate, inner: coder, provider: "claude", role: roleFix}.Run(context.Background(), "p", "")
	if !errors.Is(err, errProviderPaused) || coder.calls() != 0 {
		t.Errorf("coder of the paused provider = %v, calls = %d", err, coder.calls())
	}
	if r.clock.timerCount() != 0 {
		t.Error("the former deadline still has a timer")
	}
}

func TestReviewKeepsWaitingAfterAnUnrelatedChange(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	r.answer = r.pausedAnswer
	l := r.loop(&fakeGH{})
	done := startReview(t, l.reviewLoop)
	r.asleep()
	for _, change := range []func(){
		func() { r.set(config.AgentCoder, "codex", "other") },
		func() { r.change(config.AgentReviewer, config.AgentChange{Effort: strPtr("low")}) },
	} {
		change()
		time.Sleep(20 * time.Millisecond)
		r.asleep()
		r.wantRan("claude/m1")
	}
	r.clock.advance(r.clock.Now().Add(time.Hour))
	if got := receiveOutcome(t, done); got != reviewApproved {
		t.Fatalf("outcome = %v (%s)", got, l.escalation)
	}
	r.wantRan("claude/m1 claude/m1")
	if got := r.calls[1].agent.Effort; got != "low" {
		t.Errorf("effort after the wait = %q", got)
	}
}

func TestReviewWaitsAgainWhenTheNewProviderIsPaused(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	r.answer = r.pausedAnswer
	permit, ok := r.pauses.TryAcquire("codex", roleReview)
	if !ok {
		t.Fatal("codex is not available")
	}
	permit.Done(quotaErr(r.clock.Now().Add(30 * time.Minute)))
	l := r.loop(&fakeGH{})
	done := startReview(t, l.reviewLoop)
	r.asleep()
	r.set(config.AgentReviewer, "codex", "m2")
	waitFor(t, "the wait for codex", func() bool {
		r.clock.mu.Lock()
		defer r.clock.mu.Unlock()
		return slices.ContainsFunc(r.clock.timers, func(timer *firingTimer) bool {
			return !timer.stopped && timer.at.Equal(r.clock.now.Add(30*time.Minute))
		})
	})
	r.wantRan("claude/m1")
	r.clock.advance(r.clock.Now().Add(30 * time.Minute))
	if got := receiveOutcome(t, done); got != reviewApproved {
		t.Fatalf("outcome = %v (%s)", got, l.escalation)
	}
	r.wantRan("claude/m1 codex/m2")
	if !r.pauses.Status("claude").Paused || r.pauses.Status("codex").Paused {
		t.Error("the recovery of codex changed the wrong pause")
	}
}

func TestResetAndReloadReachAWaitingReview(t *testing.T) {
	reloaded := liveReviewerConfig()
	reloaded.Reviewer.AgentConfig = config.AgentConfig{Provider: "codex", Model: "file"}
	invalid := liveReviewerConfig()
	invalid.Reviewer.AgentConfig = config.AgentConfig{Provider: "codex", Transport: "acp"}
	for _, tc := range []struct {
		name   string
		change func(*config.LiveAgents) error
		want   string
	}{
		{"reset", func(live *config.LiveAgents) error { _, err := live.Reset(config.AgentReviewer); return err }, "antigravity/temporary claude/m1"},
		{"reload", func(live *config.LiveAgents) error {
			if _, err := live.Reload(invalid); err == nil {
				return errors.New("an invalid file was accepted")
			}
			_, err := live.Reload(reloaded)
			return err
		}, "antigravity/temporary codex/file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLiveReviewer(t, liveReviewerConfig())
			r.set(config.AgentReviewer, "agy", "temporary")
			r.answer = r.pausedAnswer
			l := r.loop(&fakeGH{})
			l.prepareReview = func(context.Context, reviewAssignment, string, string) (preparedReview, error) {
				return preparedReview{prompt: "review"}, nil
			}
			done := startReview(t, l.reviewLoop)
			r.asleep()
			if err := tc.change(r.live); err != nil {
				t.Fatal(err)
			}
			if got := receiveOutcome(t, done); got != reviewApproved {
				t.Fatalf("outcome = %v (%s)", got, l.escalation)
			}
			r.wantRan(tc.want)
		})
	}
}

func TestSwitchRechecksThePullRequestBeforeTheNextReview(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*github.PRSnapshot)
		local  string
		want   reviewOutcome
	}{
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, "", reviewClosed},
		{"merged", func(s *github.PRSnapshot) { s.State = "MERGED" }, "", reviewMerged},
		{"moved head", func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(4) }, "", reviewEscalated},
		{"hold", func(s *github.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }, "", reviewEscalated},
		{"moved checkout", func(*github.PRSnapshot) {}, publishedSHA(4), reviewEscalated},
	} {
		for _, moment := range []string{"quota wait", "admission"} {
			t.Run(tc.name+" during "+moment, func(t *testing.T) {
				r := newLiveReviewer(t, liveReviewerConfig())
				r.answer = r.pausedAnswer
				gh := &fakeGH{}
				l := r.loop(gh)
				var mu sync.Mutex
				changed := false
				change := func() {
					mu.Lock()
					changed = true
					mu.Unlock()
					r.set(config.AgentReviewer, "codex", "m2")
				}
				state := func() bool { mu.Lock(); defer mu.Unlock(); return changed }
				l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
					s, err := gh.snapshot(ctx, repo, url)
					if state() {
						tc.change(&s)
					}
					return s, err
				}
				l.checkoutHead = func(ctx context.Context, repo, dir, branch string) (string, error) {
					if state() && tc.local != "" {
						return tc.local, nil
					}
					return gh.checkoutHead(ctx, repo, dir, branch)
				}
				want := "claude/m1"
				if moment == "admission" {
					want = ""
					r.gate.authorize = func(context.Context, github.Issue) error { change(); return nil }
				}
				done := startReview(t, l.reviewLoop)
				if moment == "quota wait" {
					r.asleep()
					change()
				}
				if got := receiveOutcome(t, done); got != tc.want {
					t.Fatalf("outcome = %v (%s), want %v", got, l.escalation, tc.want)
				}
				r.wantRan(want)
				if gh.readies != 0 {
					t.Error("a stale pull request was promoted")
				}
			})
		}
	}
}

func TestSwitchBetweenAdmissionAndLaunch(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	pauseProvider(t, r.pauses, r.clock.Now().Add(time.Hour))
	r.clock.advance(r.clock.Now().Add(time.Hour))
	authorizations := 0
	r.gate.authorize = func(context.Context, github.Issue) error {
		authorizations++
		if authorizations == 1 {
			if !r.pauses.Status("claude").Probing {
				t.Error("the first admission holds no probe")
			}
			r.set(config.AgentReviewer, "codex", "m2")
		}
		return nil
	}
	gh := &fakeGH{}
	l := r.loop(gh)
	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v (%s)", got, l.escalation)
	}
	r.wantRan("codex/m2")
	if st := r.pauses.Status("claude"); authorizations != 2 || !st.Paused || st.Probing || !r.pauses.Available("claude") {
		t.Errorf("authorizations = %d, former provider = %+v; want its probe returned", authorizations, st)
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "round 1/3") {
		t.Errorf("comments = %q", gh.comments)
	}
}

func TestAuthorizationRefusesAReviewAfterASwitch(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	r.answer = r.pausedAnswer
	refused := errors.New("approval withdrawn")
	authorizations := 0
	r.gate.authorize = func(context.Context, github.Issue) error {
		if authorizations++; authorizations > 1 {
			return refused
		}
		return nil
	}
	gh := &fakeGH{}
	l := r.loop(gh)
	done := startReview(t, l.reviewLoop)
	r.asleep()
	r.set(config.AgentReviewer, "codex", "m2")
	if got := receiveOutcome(t, done); got != reviewEscalated || gh.readies != 0 {
		t.Fatalf("outcome = %v, readies = %d", got, gh.readies)
	}
	r.wantRan("claude/m1")
}

func TestSwitchDuringAReviewKeepsItsResult(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	gh := &fakeGH{}
	l := r.loop(gh)
	r.answer = func(call int, _ config.AgentConfig) (*runner.ReviewResult, error) {
		if call == 1 {
			r.set(config.AgentReviewer, "codex", "m2")
			return requestChanges(), nil
		}
		return approve(), nil
	}
	var verdicts []store.ReviewVerdict
	comment := l.comment
	l.comment = func(ctx context.Context, repo, url, body string) error {
		verdicts = append(verdicts, *l.load(t).Verdict)
		return comment(ctx, repo, url, body)
	}
	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v (%s)", got, l.escalation)
	}
	r.wantRan("claude/m1 codex/m2")
	if r.calls[0].round != 1 || r.calls[1].round != 2 || len(gh.pushes) != 1 {
		t.Errorf("rounds = %d and %d, pushes = %v", r.calls[0].round, r.calls[1].round, gh.pushes)
	}
	if len(gh.comments) != 2 || !strings.Contains(gh.comments[0], "claude (m1)") || !strings.Contains(gh.comments[1], "codex (m2)") {
		t.Fatalf("comments = %q", gh.comments)
	}
	for i, want := range []string{"claude/m1", "codex/m2"} {
		if got := verdicts[i].Provider + "/" + verdicts[i].Model; got != want {
			t.Errorf("recorded verdict %d = %s, want %s", i+1, got, want)
		}
	}
}

func TestSwitchAfterAVerdictRepeatsNoReviewOrComment(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	gh := &fakeGH{}
	l := r.loop(gh)
	comments := 0
	l.comment = func(context.Context, string, string, string) error {
		comments++
		r.set(config.AgentReviewer, "codex", "m2")
		return errors.New("the outcome of the write is unknown")
	}
	if got := l.run(context.Background()); got != reviewApproved || comments != 1 || gh.readies != 1 {
		t.Fatalf("outcome = %v, comments = %d, readies = %d", got, comments, gh.readies)
	}
	r.wantRan("claude/m1")
}

func TestSwitchChangesTheReviewTransport(t *testing.T) {
	requireProcessTier(t)
	headless := config.AgentConfig{Provider: "claude", Binary: "claude", Transport: "headless", Model: "m1"}
	acpAgent := config.AgentConfig{Provider: "antigravity", Binary: "agy", Transport: "acp", Model: "gemini"}
	for _, toACP := range []bool{true, false} {
		name, from, to := "ACP to headless", acpAgent, headless
		if toACP {
			name, from, to = "headless to ACP", headless, acpAgent
		}
		t.Run(name, func(t *testing.T) {
			cfg := liveReviewerConfig()
			cfg.Reviewer.AgentConfig = from
			r := newLiveReviewer(t, cfg)
			r.answer = r.pausedAnswer
			gh := &fakeGH{}
			l := r.loop(gh)
			l.reviewerCfg = cfg.Reviewer
			l.prepareReview = nil
			l.workDir = generateHeadlessFixture(t, 64<<10)
			reviewGit(t, l.workDir, "branch", "-m", l.branch)
			reviewGit(t, l.workDir, "remote", "add", "origin", "https://github.com/o/r.git")
			gh.initialHead = gitFixture(t, l.workDir, "rev-parse", "HEAD")
			base := gitFixture(t, l.workDir, "rev-parse", reviewBaseRef)
			l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				s, err := gh.snapshot(ctx, repo, url)
				s.BaseSHA = base
				return s, err
			}
			l.reviewACP = func(ctx context.Context, p preparedReview) (*runner.ReviewResult, error) {
				return r.reviewer(p.agent, p.inventory.round).Review(ctx, p.prompt, l.workDir)
			}
			done := startReview(t, l.reviewLoop)
			r.asleep()
			if _, err := r.live.Switch(config.AgentReviewer, config.AgentChange{Provider: &to.Provider, Transport: &to.Transport, Model: &to.Model}); err != nil {
				t.Fatal(err)
			}
			if got := receiveOutcome(t, done); got != reviewApproved {
				t.Fatalf("outcome = %v (%s)", got, l.escalation)
			}
			if len(r.calls) != 2 || r.calls[0].agent != from || r.calls[1].agent != to {
				t.Fatalf("reviews = %+v", r.calls)
			}
			for _, call := range r.calls {
				if pinned := strings.Contains(call.prompt, "REVIEW SKILL"); pinned != (call.agent.Transport == "headless") {
					t.Errorf("the prompt of %s does not fit its transport", call.agent.Provider)
				}
			}
		})
	}
}

func TestSwitchedReviewIsAttributedInTelemetry(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	r.answer = r.pausedAnswer
	env := startTeleEnv(t, 1, r.clock.Now)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	l := r.loop(&fakeGH{})
	done := make(chan reviewOutcome, 1)
	go func() { done <- l.run(withTrace(context.Background(), tr)) }()
	r.asleep()
	r.clock.advance(r.clock.Now().Add(10 * time.Minute))
	r.set(config.AgentReviewer, "codex", "m2")
	if got := receiveOutcome(t, done); got != reviewApproved {
		t.Fatalf("outcome = %v (%s)", got, l.escalation)
	}
	tr.finishIssue(ResultHandoff)
	env.close(5 * time.Second)
	run := env.runs()[0]
	var steps []string
	for _, step := range run.Steps {
		steps = append(steps, step.Provider)
	}
	if !slices.Equal(steps, []string{"claude", "codex"}) || run.Steps[1].WaitMS != (10*time.Minute).Milliseconds() {
		t.Fatalf("steps = %+v", run.Steps)
	}
	if p := run.Phases.LimitPauses; len(p) != 1 || p[0].Provider != "claude" || p[0].End == nil || p[0].End.Sub(p[0].Start) != 10*time.Minute {
		t.Fatalf("limit pauses = %+v", p)
	}
}

func TestDeliverySharesLiveReviewerSettings(t *testing.T) {
	cfg := liveReviewerConfig()
	live := config.NewLiveAgents(cfg)
	d := New(Options{Config: cfg, Owner: "o", Repo: "r", Logger: discardLogger(), Agents: live})
	issue := &github.Issue{Number: 7}
	for name, loop := range map[string]*reviewLoop{
		"issue":  d.worker.newReviewLoop(issue, testTask("p"), "dir", "b", testPRURL, discardLogger()),
		"repair": d.repair.newReviewLoop(issue, testTask("p"), "dir", "b", testPRURL, discardLogger()),
	} {
		if loop.agents != live {
			t.Errorf("%s review does not read the live settings", name)
		}
	}
	step := d.worker.resumeStep(discardLogger())
	if step.agents != live {
		t.Error("the admitted resume does not read the live settings")
	}
	provider, effort := "codex", "high"
	if _, err := live.Switch(config.AgentReviewer, config.AgentChange{Provider: &provider, Effort: &effort}); err != nil {
		t.Fatal(err)
	}
	agent := newReviewerTurn(cfg.Reviewer, live).agent
	gated := step.NewReviewer(agent, 1).(gatedReviewer)
	if sub := gated.inner.(*runner.SubprocessReviewer); gated.provider != "codex" || sub.Binary != "codex" || sub.Effort != "high" || sub.Model != "" {
		t.Errorf("switched reviewer = %+v", sub)
	}
	if cfg.Reviewer.Provider != "claude" || d.worker.newCoder("x", discardLogger()).Model != "coder" {
		t.Error("the switch changed the startup configuration or the coder")
	}
	cfg.Reviewer = nil
	off := New(Options{Config: cfg, Owner: "o", Repo: "r", Logger: discardLogger(), Agents: config.NewLiveAgents(cfg)})
	if off.worker.newReviewLoop(issue, testTask("p"), "dir", "b", testPRURL, discardLogger()) != nil {
		t.Error("live settings enabled a disabled reviewer")
	}
}

func liveResumeStep(t *testing.T) (*resumeStepFixture, *liveReviewer) {
	t.Helper()
	f := newResumeStepFixture(t)
	cfg := liveReviewerConfig()
	f.step.Config.Reviewer = cfg.Reviewer
	r := newLiveReviewer(t, cfg)
	f.in.Decision = f.reviewDecision(f.head)
	f.step.agents, f.step.NewReviewer, f.step.WaitProvider = r.live, r.reviewer, r.gate.waitAvailable
	return f, r
}

func startResume(f *resumeStepFixture) <-chan ResumeStepResult {
	done := make(chan ResumeStepResult, 1)
	go func() { done <- f.run(context.Background()) }()
	return done
}

func TestAdmittedResumeContinuesWithTheNewReviewer(t *testing.T) {
	f, r := liveResumeStep(t)
	r.answer = r.pausedAnswer
	done := startResume(f)
	r.asleep()
	r.set(config.AgentReviewer, "codex", "m2")
	res := receiveOutcome(t, done)
	wantOutcome(t, res, ResumeStepDone, "")
	r.wantRan("claude/m1 codex/m2")
	if res.Provider != "codex" || res.Model != "m2" || res.Round != 2 || res.Calls != 2 || res.Waits != 1 || r.calls[1].round != 2 || len(f.cp.started) != 1 {
		t.Errorf("result = %+v, started = %d", res, len(f.cp.started))
	}
	if !r.pauses.Status("claude").Paused {
		t.Error("the switch cleared the pause of the former provider")
	}
}

func TestAdmittedResumeChecksTheReviewerBeforeLaunch(t *testing.T) {
	f, r := liveResumeStep(t)
	authorizations := 0
	r.gate.authorize = func(context.Context, github.Issue) error {
		if authorizations++; authorizations == 1 {
			r.set(config.AgentReviewer, "codex", "m2")
		}
		return nil
	}
	res := receiveOutcome(t, startResume(f))
	wantOutcome(t, res, ResumeStepDone, "")
	r.wantRan("codex/m2")
	if res.Calls != 1 || res.Waits != 0 || res.Provider != "codex" || f.auths != 4 {
		t.Errorf("result = %+v, authorizations = %d", res, f.auths)
	}
}

func TestAdmittedResumeStopsAStaleReviewAfterASwitch(t *testing.T) {
	f, r := liveResumeStep(t)
	r.answer = r.pausedAnswer
	f.authorize = func(n int) (ResumeDecision, error) {
		d := f.in.Decision
		if n > 2 {
			d.HeadSHA = publishedSHA(4)
		}
		return d, nil
	}
	done := startResume(f)
	r.asleep()
	r.set(config.AgentReviewer, "codex", "m2")
	wantOutcome(t, receiveOutcome(t, done), ResumeStepRefused, ResumeStepDrift)
	r.wantRan("claude/m1")
}

func TestResumeKeepsASettledReviewAfterASwitch(t *testing.T) {
	f := newResumeExecutionFixture(t, unstartedReview, "")
	r := newLiveReviewer(t, f.cfg)
	f.work.step.agents, f.work.step.NewReviewer = r.live, r.reviewer
	f.interrupt(t, "comment", f.work.head)
	r.wantRan("codex/m1")
	r.set(config.AgentReviewer, "claude", "m2")
	if _, err := f.run(context.Background(), f.work.head); err != nil {
		t.Fatal(err)
	}
	r.wantRan("codex/m1")
	if !slices.Equal(f.effects, []string{"comment", "ready"}) {
		t.Errorf("effects = %v, want one comment and one promotion", f.effects)
	}
}
