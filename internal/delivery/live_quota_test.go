package delivery

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
)

func (r *liveReviewer) pauseClaude() time.Time {
	r.t.Helper()
	deadline := r.clock.Now().Add(time.Hour)
	pauseProvider(r.t, r.pauses, deadline)
	return deadline
}

func (r *liveReviewer) asleepUntil(n int, deadline time.Time) {
	r.t.Helper()
	waitFor(r.t, "the work to wait for its deadline", func() bool {
		r.clock.mu.Lock()
		defer r.clock.mu.Unlock()
		armed, other := 0, 0
		for _, timer := range r.clock.timers {
			switch {
			case timer.stopped:
			case timer.at.Equal(deadline):
				armed++
			default:
				other++
			}
		}
		return armed == n && other == 0
	})
}

func (r *liveReviewer) wantPausedUntil(deadline time.Time) {
	r.t.Helper()
	if st := r.pauses.Status("claude"); !st.Paused || st.Probing || !st.NextAttempt.Equal(deadline) {
		r.t.Fatalf("pause = %+v, want it until %v", st, deadline)
	}
}

func (r *liveReviewer) reviewerTurn() *agentTurn {
	return newReviewerTurn(liveReviewerConfig().Reviewer, r.live)
}

func (r *liveReviewer) invoke(ctx context.Context, turn *agentTurn, role string, call func(context.Context) error) error {
	return r.gate.invoke(turn.enter(ctx), turn.provider(""), role, call)
}

func (r *liveReviewer) available(turn *agentTurn) bool {
	return r.pauses.AvailableCall(r.gate.pauseCall(turn, turn.current(), turn.provider(""), ""))
}

type fakeLaunch struct {
	err     error
	spawned bool
	cmd     exec.Cmd
}

func (f *fakeLaunch) Command() *exec.Cmd { return &f.cmd }

func (f *fakeLaunch) Start() error {
	if f.err == nil || f.spawned {
		f.cmd.Process = &os.Process{}
	}
	return f.err
}

func startedCall(result error) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := launch.Start(ctx, &fakeLaunch{}); err != nil {
			return err
		}
		return result
	}
}

func TestModelSwitchAdmitsOneReviewAcrossSlotsAndRoles(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	started, release := make(chan string, 4), make(chan struct{})
	r.answer = func(_ int, agent config.AgentConfig) (*runner.ReviewResult, error) {
		started <- agent.Model
		<-release
		return approve(), nil
	}
	deadline := r.pauseClaude()
	first, second := startReview(t, r.loop(&fakeGH{}).reviewLoop), startReview(t, r.loop(&fakeGH{}).reviewLoop)
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	implemented := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		turn := r.gate.coderTurn(ctx)
		_, err := (&issueWorker{gate: r.gate}).implement(turn.enter(ctx), discardLogger(), &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
		implemented <- err
	}()
	r.asleepUntil(3, deadline)

	r.set(config.AgentReviewer, "", "m2")
	if model := receiveOutcome(t, started); model != "m2" {
		t.Fatalf("early review model = %q", model)
	}
	r.asleepUntil(0, deadline)
	select {
	case model := <-started:
		t.Fatalf("a second review started with %q during the early attempt", model)
	case <-time.After(20 * time.Millisecond):
	}
	release <- struct{}{}
	if model := receiveOutcome(t, started); model != "m2" {
		t.Fatalf("second review model = %q", model)
	}
	release <- struct{}{}
	if a, b := receiveOutcome(t, first), receiveOutcome(t, second); a != reviewApproved || b != reviewApproved {
		t.Fatalf("outcomes = %v and %v", a, b)
	}
	r.asleepUntil(1, deadline)
	r.wantPausedUntil(deadline)
	if coder.calls() != 0 {
		t.Fatal("the coder took the early attempt of the reviewer")
	}
	r.clock.advance(deadline)
	if err := receiveOutcome(t, implemented); err != nil || coder.calls() != 1 || r.pauses.Status("claude").Paused {
		t.Fatalf("recovery = %v, coder calls = %d, pause = %+v", err, coder.calls(), r.pauses.Status("claude"))
	}
}

func TestEarlyAttemptSurvivesEverythingBeforeTheProviderCall(t *testing.T) {
	refused := errors.New("refused")
	for _, tc := range []struct {
		name      string
		authorize func(*liveReviewer, context.CancelFunc) error
		call      func(*liveReviewer, context.CancelFunc) func(context.Context) error
		want      error
		kept      bool
		admitted  bool
	}{
		{name: "authorization refused", authorize: func(*liveReviewer, context.CancelFunc) error { return refused }, want: refused, kept: true},
		{name: "settings changed during authorization", authorize: func(r *liveReviewer, _ context.CancelFunc) error {
			r.change(config.AgentReviewer, config.AgentChange{Effort: strPtr("low")})
			return nil
		}, want: errReviewerChanged, kept: true},
		{name: "settings changed during preparation", call: func(r *liveReviewer, _ context.CancelFunc) func(context.Context) error {
			return func(ctx context.Context) error {
				r.change(config.AgentReviewer, config.AgentChange{Effort: strPtr("low")})
				return startedCall(nil)(ctx)
			}
		}, want: errReviewerChanged, kept: true},
		{name: "program did not start", call: func(*liveReviewer, context.CancelFunc) func(context.Context) error {
			return func(ctx context.Context) error { return launch.Start(ctx, &fakeLaunch{err: refused}) }
		}, want: refused, kept: true},
		{name: "program without its job", call: func(*liveReviewer, context.CancelFunc) func(context.Context) error {
			return func(ctx context.Context) error { return launch.Start(ctx, &fakeLaunch{err: refused, spawned: true}) }
		}, want: refused},
		{name: "canceled before the start", call: func(_ *liveReviewer, cancel context.CancelFunc) func(context.Context) error {
			return func(ctx context.Context) error { cancel(); return ctx.Err() }
		}, want: context.Canceled, kept: true},
		{name: "canceled during the call", call: func(_ *liveReviewer, cancel context.CancelFunc) func(context.Context) error {
			return func(ctx context.Context) error { launch.Called(ctx); cancel(); return ctx.Err() }
		}, want: context.Canceled},
		{name: "failed call", call: func(*liveReviewer, context.CancelFunc) func(context.Context) error { return startedCall(refused) }, want: refused},
		{name: "successful call", call: func(*liveReviewer, context.CancelFunc) func(context.Context) error { return startedCall(nil) }, admitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLiveReviewer(t, liveReviewerConfig())
			deadline := r.pauseClaude()
			r.set(config.AgentReviewer, "", "m2")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.authorize != nil {
				r.gate.authorize = func(context.Context, github.Issue) error { return tc.authorize(r, cancel) }
			}
			call := startedCall(nil)
			if tc.call != nil {
				call = tc.call(r, cancel)
			}
			if err := r.invoke(ctx, r.reviewerTurn(), roleReview, call); !errors.Is(err, tc.want) {
				t.Fatalf("early attempt = %v, want %v", err, tc.want)
			}
			r.wantPausedUntil(deadline)
			if got := r.available(r.reviewerTurn()); got != (tc.kept || tc.admitted) {
				t.Fatalf("another attempt available = %t", got)
			}
			if r.available(r.gate.coderTurn(context.Background())) {
				t.Fatal("the coder can start during the pause")
			}
			if !tc.kept {
				return
			}
			r.gate.authorize = nil
			if err := r.invoke(context.Background(), r.reviewerTurn(), roleReview, startedCall(refused)); !errors.Is(err, refused) || r.available(r.reviewerTurn()) {
				t.Fatalf("kept attempt = %v, still available = %t", err, r.available(r.reviewerTurn()))
			}
		})
	}
}

func TestAcceptedChangesDecideTheEarlyAttempt(t *testing.T) {
	late := errors.New("late")
	reloaded := liveReviewerConfig()
	reloaded.Coder.Model, reloaded.Reviewer.Model = "c2", "m2"
	change := func(role config.AgentRole, change config.AgentChange) func(*config.LiveAgents) error {
		return func(live *config.LiveAgents) error { _, err := live.Switch(role, change); return err }
	}
	for _, tc := range []struct {
		name            string
		before          func(*config.LiveAgents) error
		change          func(*config.LiveAgents) error
		refused         bool
		coder, reviewer bool
	}{
		{name: "switch", change: change(config.AgentReviewer, config.AgentChange{Model: strPtr("m2")}), reviewer: true},
		{name: "switch of the coder", change: change(config.AgentCoder, config.AgentChange{Model: strPtr("c2")}), coder: true},
		{name: "same model", change: change(config.AgentReviewer, config.AgentChange{Model: strPtr("m1")})},
		{name: "effort only", change: change(config.AgentReviewer, config.AgentChange{Effort: strPtr("low")})},
		{name: "CLI default", change: change(config.AgentReviewer, config.AgentChange{Model: strPtr("")})},
		{name: "expired switch", change: func(live *config.LiveAgents) error {
			_, err := live.Switch(config.AgentReviewer, config.AgentChange{Model: strPtr("m2")}, func() error { return late })
			return err
		}, refused: true},
		{name: "refused switch", change: change(config.AgentReviewer, config.AgentChange{Model: strPtr("m2"), Transport: strPtr("acp")}), refused: true},
		{name: "reset", before: change(config.AgentReviewer, config.AgentChange{Model: strPtr("m2")}), change: func(live *config.LiveAgents) error {
			_, err := live.Reset(config.AgentReviewer)
			return err
		}, reviewer: true},
		{name: "reload", change: func(live *config.LiveAgents) error { _, err := live.Reload(reloaded); return err }, coder: true, reviewer: true},
		{name: "provider", change: func(live *config.LiveAgents) error {
			err := change(config.AgentReviewer, config.AgentChange{Provider: strPtr("codex")})(live)
			return errors.Join(err, change(config.AgentReviewer, config.AgentChange{Provider: strPtr("claude"), Model: strPtr("m2")})(live))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLiveReviewer(t, liveReviewerConfig())
			if tc.before != nil {
				if err := tc.before(r.live); err != nil {
					t.Fatal(err)
				}
			}
			deadline := r.pauseClaude()
			changes := r.gate.DispatchChanges()
			if err := tc.change(r.live); (err != nil) != tc.refused {
				t.Fatalf("change = %v", err)
			}
			if tc.coder {
				select {
				case <-changes:
				default:
					t.Fatal("the change did not wake the scheduler")
				}
			}
			if ready, _, next := r.gate.DispatchReady(); ready != tc.coder || (!ready && !next.Equal(deadline)) {
				t.Errorf("dispatch = %t, next %v", ready, next)
			}
			if got := r.available(r.reviewerTurn()); got != tc.reviewer {
				t.Errorf("early review = %t, want %t", got, tc.reviewer)
			}
			r.wantPausedUntil(deadline)
		})
	}
}

const borrowedAgy = "custom-agy"

func laterChanges() (*config.Config, map[string]config.AgentChange) {
	cfg := liveReviewerConfig()
	cfg.Coder = config.AgentConfig{Provider: "antigravity", Binary: borrowedAgy, Model: "c"}
	cfg.Reviewer.AgentConfig = config.AgentConfig{Provider: "antigravity", Model: "m1"}
	return cfg, map[string]config.AgentChange{
		"effort": {Effort: strPtr("low")}, "binary": {Binary: strPtr(borrowedAgy)}, "transport": {Transport: strPtr("acp")},
	}
}

func (r *liveReviewer) rearmed(change func()) {
	r.t.Helper()
	before := r.clock.registrations()
	change()
	waitFor(r.t, "the wait to arm a fresh timer", func() bool { return r.clock.registrations() > before })
	if got := r.clock.registrations(); got != before+1 {
		r.t.Fatalf("the change armed %d timers, want one", got-before)
	}
}

func TestLaterSettingsAfterTheEarlyAttemptAddNoSecondOne(t *testing.T) {
	failed := errors.New("exit status 1")
	cfg, changes := laterChanges()
	for name, change := range changes {
		change := change
		t.Run(name, func(t *testing.T) {
			r := newLiveReviewer(t, cfg)
			deadline := r.clock.Now().Add(time.Hour)
			permit, ok := r.pauses.TryAcquire("antigravity", roleReview)
			if !ok {
				t.Fatal("antigravity is not available")
			}
			permit.Done(&runner.QuotaError{Provider: "antigravity", ResetAt: deadline})
			r.set(config.AgentReviewer, "", "m2")
			if err := r.invoke(context.Background(), r.reviewerTurn(), roleReview, startedCall(failed)); !errors.Is(err, failed) {
				t.Fatalf("early attempt = %v", err)
			}
			before := r.live.Snapshot().Reviewer.Settings
			r.change(config.AgentReviewer, change)
			if r.live.Snapshot().Reviewer.Settings == before {
				t.Fatal("the later request changed nothing")
			}
			call := startedCall(nil)
			if err := r.invoke(context.Background(), r.reviewerTurn(), roleReview, func(context.Context) error {
				t.Error("a second attempt started before the recovery")
				return nil
			}); !errors.Is(err, errProviderPaused) {
				t.Fatalf("attempt after the later change = %v", err)
			}
			r.clock.advance(deadline)
			if err := r.invoke(context.Background(), r.reviewerTurn(), roleReview, call); err != nil || r.pauses.Status("antigravity").Paused {
				t.Fatalf("recovery = %v, pause = %+v", err, r.pauses.Status("antigravity"))
			}
		})
	}
}

func TestLaterSettingsKeepOneEarlyAttempt(t *testing.T) {
	cfg, changes := laterChanges()
	for name, change := range changes {
		change := change
		t.Run(name, func(t *testing.T) {
			r := newLiveReviewer(t, cfg)
			deadline := r.clock.Now().Add(time.Hour)
			r.answer = func(call int, agent config.AgentConfig) (*runner.ReviewResult, error) {
				reset := time.Time{}
				switch call {
				case 1:
					reset = deadline
				case 3:
					return approve(), nil
				}
				return nil, &runner.QuotaError{Provider: agent.Provider, Reason: runner.QuotaReasonUsageLimit, ResetAt: reset}
			}
			authorized := 0
			r.gate.authorize = func(context.Context, github.Issue) error {
				if authorized++; authorized == 2 {
					r.change(config.AgentReviewer, change)
				}
				return nil
			}
			l := r.loop(&fakeGH{})
			l.reviewerCfg = cfg.Reviewer
			l.prepareReview = func(context.Context, reviewAssignment, string, string) (preparedReview, error) {
				return preparedReview{prompt: "review"}, nil
			}
			done := startReview(t, l.reviewLoop)
			r.asleepUntil(1, deadline)
			r.set(config.AgentReviewer, "", "m2")
			waitFor(t, "the early attempt", func() bool { return r.ran() == "antigravity/m1 antigravity/m2" })
			r.asleepUntil(1, deadline)
			latest := r.live.Snapshot().Reviewer.Settings.AgentConfig()
			if got := r.calls[1].agent; got != latest || authorized != 3 {
				t.Fatalf("early attempt = %+v after %d authorizations, want %+v", got, authorized, latest)
			}
			r.rearmed(func() { r.change(config.AgentReviewer, config.AgentChange{Effort: strPtr("high")}) })
			r.asleepUntil(1, deadline)
			r.wantRan("antigravity/m1 antigravity/m2")
			r.clock.advance(deadline)
			if got := receiveOutcome(t, done); got != reviewApproved {
				t.Fatalf("outcome = %v (%s)", got, l.escalation)
			}
			r.wantRan("antigravity/m1 antigravity/m2 antigravity/m2")
		})
	}
}

func TestModelSwitchAtTheDeadlineRunsOneProbe(t *testing.T) {
	for _, moment := range []string{"before admission", "before the switch", "during the early attempt"} {
		t.Run(moment, func(t *testing.T) {
			r := newLiveReviewer(t, liveReviewerConfig())
			deadline := r.pauseClaude()
			var active, calls atomic.Int32
			var armed atomic.Bool
			r.answer = func(int, config.AgentConfig) (*runner.ReviewResult, error) {
				if active.Add(1) > 1 {
					t.Error("two probes ran at once")
				}
				defer active.Add(-1)
				if calls.Add(1) == 1 && moment == "during the early attempt" {
					r.clock.advance(deadline)
				}
				time.Sleep(10 * time.Millisecond)
				return approve(), nil
			}
			slots := 2
			if moment == "before admission" {
				slots = 1
			}
			var outcomes []<-chan reviewOutcome
			for range make([]struct{}, slots) {
				gh := &fakeGH{}
				l := r.loop(gh)
				l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
					if armed.CompareAndSwap(true, false) {
						r.clock.advance(deadline)
					}
					return gh.snapshot(ctx, repo, url)
				}
				outcomes = append(outcomes, startReview(t, l.reviewLoop))
			}
			r.asleepUntil(slots, deadline)
			armed.Store(moment == "before admission")
			if moment == "before the switch" {
				r.clock.advance(deadline)
			}
			r.set(config.AgentReviewer, "", "m2")
			for _, done := range outcomes {
				if got := receiveOutcome(t, done); got != reviewApproved {
					t.Fatalf("outcome = %v", got)
				}
			}
			if int(calls.Load()) != slots || r.pauses.Status("claude").Paused {
				t.Fatalf("calls = %d, pause = %+v; want the ordinary recovery", calls.Load(), r.pauses.Status("claude"))
			}
		})
	}
}

func TestLateResultOfTheFormerModelKeepsTheEarlyAttempt(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	running, release, late := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	former := r.reviewerTurn()
	go func() {
		late <- r.invoke(context.Background(), former, roleReview, func(ctx context.Context) error {
			launch.Called(ctx)
			close(running)
			<-release
			return quotaErr(time.Time{})
		})
	}()
	<-running
	deadline := r.pauseClaude()
	r.set(config.AgentReviewer, "", "m2")
	close(release)
	if _, quota := runner.AsQuotaError(receiveOutcome(t, late)); !quota {
		t.Fatal("the late result lost its quota error")
	}
	r.wantPausedUntil(deadline)
	if err := r.invoke(context.Background(), r.reviewerTurn(), roleReview, startedCall(nil)); err != nil {
		t.Fatalf("early attempt after the late result = %v", err)
	}
	r.wantPausedUntil(deadline)
}

func TestModelResetWakesItsWorkAfterTheProviderRecovered(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	deadline := r.pauseClaude()
	reset := deadline.Add(2 * time.Hour)
	r.answer = func(call int, _ config.AgentConfig) (*runner.ReviewResult, error) {
		if call == 1 {
			return nil, quotaErr(reset)
		}
		return approve(), nil
	}
	done := startReview(t, r.loop(&fakeGH{}).reviewLoop)
	r.asleepUntil(1, deadline)
	r.set(config.AgentReviewer, "", "m2")
	r.asleepUntil(1, reset)
	r.wantPausedUntil(deadline)

	r.rearmed(func() { r.set(config.AgentCoder, "", "m2") })
	if ready, _, next := r.gate.DispatchReady(); ready || !next.Equal(reset) {
		t.Fatalf("dispatch of the limited model = %t, next %v", ready, next)
	}
	r.clock.advance(deadline)
	pin := config.AgentConfig{Provider: "claude", Model: "other"}
	pinned := r.gate.coderTurn(withPinnedCoder(context.Background(), &pin))
	release, recovered := make(chan struct{}), make(chan error, 1)
	r.rearmed(func() {
		go func() {
			recovered <- r.invoke(context.Background(), pinned, roleFix, func(ctx context.Context) error {
				<-release
				return startedCall(nil)(ctx)
			})
		}()
	})
	r.rearmed(func() { close(release) })
	if err := receiveOutcome(t, recovered); err != nil || r.pauses.Status("claude").Paused {
		t.Fatalf("recovery = %v, pause = %+v", err, r.pauses.Status("claude"))
	}
	ready, changed, next := r.gate.DispatchReady()
	if ready || changed == nil || !next.Equal(reset) {
		t.Fatalf("dispatch after the recovery = %t, next %v, want %v", ready, next, reset)
	}
	r.asleepUntil(1, reset)
	r.wantRan("claude/m2")
	r.clock.advance(reset)
	if got := receiveOutcome(t, done); got != reviewApproved {
		t.Fatalf("outcome = %v", got)
	}
	if ready, _, _ := r.gate.DispatchReady(); !ready {
		t.Fatal("dispatch does not resume at the reset")
	}
}

func TestSwitchJustBeforeTheWaitIsNotLost(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	r.answer = r.pausedAnswer
	l := r.loop(&fakeGH{})
	l.waitProvider = func(ctx context.Context, provider string) error {
		r.set(config.AgentReviewer, "", "m2")
		return r.gate.waitAvailable(ctx, provider)
	}
	if got := receiveOutcome(t, startReview(t, l.reviewLoop)); got != reviewApproved {
		t.Fatalf("outcome = %v (%s)", got, l.escalation)
	}
	r.wantRan("claude/m1 claude/m2")
	if r.clock.timerCount() != 0 || !r.pauses.Status("claude").Paused {
		t.Errorf("timers = %d, pause = %+v", r.clock.timerCount(), r.pauses.Status("claude"))
	}
}

func TestPinnedCoderDoesNotTakeTheEarlyAttempt(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	deadline := r.pauseClaude()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pin := config.AgentConfig{Provider: "claude", Model: "opus"}
	pinned := r.gate.coderTurn(withPinnedCoder(ctx, &pin))
	waited := make(chan error, 1)
	go func() { waited <- r.gate.waitAvailable(pinned.enter(ctx), "claude") }()
	r.asleepUntil(1, deadline)
	r.set(config.AgentCoder, "", "opus")
	var ran []string
	call := func(name string) func(context.Context) error {
		return func(ctx context.Context) error { ran = append(ran, name); launch.Called(ctx); return nil }
	}
	if err := r.invoke(ctx, pinned, roleFix, call("pinned")); !errors.Is(err, errProviderPaused) {
		t.Fatalf("pinned attempt = %v", err)
	}
	r.asleepUntil(1, deadline)
	if err := r.invoke(ctx, r.gate.coderTurn(ctx), roleFix, call("live")); err != nil {
		t.Fatalf("early attempt = %v", err)
	}
	if err := receiveOutcome(t, waited); err != nil {
		t.Fatalf("pinned wait = %v", err)
	}
	if err := r.invoke(ctx, pinned, roleFix, call("pinned")); err != nil {
		t.Fatalf("pinned attempt with a proven model = %v", err)
	}
	if !slices.Equal(ran, []string{"live", "pinned"}) {
		t.Fatalf("calls = %q", ran)
	}
	r.wantPausedUntil(deadline)
}

func TestLateQuotaBeforeTheLaunchReturnsTheWorkToItsWait(t *testing.T) {
	for _, role := range []string{"reviewer", "coder"} {
		t.Run(role, func(t *testing.T) {
			r := newLiveReviewer(t, liveReviewerConfig())
			late, ok := r.pauses.TryAcquireCall(runner.PauseCall{Provider: "claude", Role: roleFix, Model: "m2"})
			if !ok {
				t.Fatal("the pinned call is not available")
			}
			deadline := r.pauseClaude()
			reset := deadline.Add(time.Hour)
			authorized := 0
			r.gate.authorize = func(context.Context, github.Issue) error {
				if authorized++; authorized == 1 {
					late.Done(quotaErr(reset))
				}
				return nil
			}
			calls := func() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.calls) }
			var finished func()
			if role == "reviewer" {
				done := startReview(t, r.loop(&fakeGH{}).reviewLoop)
				finished = func() {
					if got := receiveOutcome(t, done); got != reviewApproved {
						t.Errorf("outcome = %v", got)
					}
				}
			} else {
				var started atomic.Int32
				calls = func() int { return int(started.Load()) }
				coder := turnCoder(func(ctx context.Context, _, _ string) (*runner.CoderResult, error) {
					err := launch.Start(ctx, &fakeLaunch{})
					if err != nil {
						return nil, err
					}
					started.Add(1)
					return success()
				})
				done := make(chan error, 1)
				dir := t.TempDir()
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				go func() {
					_, err := (&issueWorker{gate: r.gate}).implement(r.gate.coderTurn(ctx).enter(ctx), discardLogger(), &github.Issue{Number: 4}, "p", dir, coder, "claude", fakeImplementationSnapshot)
					done <- err
				}()
				finished = func() {
					if err := receiveOutcome(t, done); err != nil {
						t.Errorf("implementation = %v", err)
					}
				}
			}
			r.asleepUntil(1, deadline)
			r.set(config.AgentRole(role), "", "m2")
			r.asleepUntil(1, reset)
			if calls() != 0 || authorized != 1 {
				t.Fatalf("calls = %d, authorizations = %d; want the early attempt withheld", calls(), authorized)
			}
			r.wantPausedUntil(reset)
			r.clock.advance(reset)
			finished()
			if calls() != 1 || authorized != 2 || r.pauses.Status("claude").Paused {
				t.Fatalf("calls = %d, authorizations = %d, pause = %+v", calls(), authorized, r.pauses.Status("claude"))
			}
		})
	}
}

func TestReloadDecidesBothRolesAtOneMoment(t *testing.T) {
	reloaded := liveReviewerConfig()
	reloaded.Coder.Model, reloaded.Reviewer.Model = "c2", "m2"
	r := newLiveReviewer(t, liveReviewerConfig())
	start, deadline := r.clock.Now(), r.pauseClaude()
	r.clock.passAfterRead(deadline)
	if _, err := r.live.Reload(reloaded); err != nil {
		t.Fatal(err)
	}
	if !r.clock.Now().Equal(deadline) {
		t.Fatal("the reload did not read the clock")
	}
	r.clock.advance(start)
	if coder, reviewer := r.available(r.gate.coderTurn(context.Background())), r.available(r.reviewerTurn()); !coder || !reviewer {
		t.Fatalf("early coder = %t, early reviewer = %t; want both decided before the deadline", coder, reviewer)
	}
}

func TestPinnedIssuesWaitForTheirOwnCoder(t *testing.T) {
	cfg := liveReviewerConfig()
	cfg.Coder = config.AgentConfig{Provider: "claude", Model: "m1"}
	cfg.CoderLabelPairs = []config.CoderPair{{Model: "m1"}, {Model: "m2"}}
	r := newLiveReviewer(t, cfg)
	d := &Delivery{cfg: cfg, gate: r.gate, worker: &issueWorker{cfg: cfg, gate: r.gate}}
	plain, first, second := issueWithLabels(1), issueWithLabels(2, "model:m1"), issueWithLabels(3, "model:m2")
	want := func(step string, ready ...bool) {
		t.Helper()
		var got []bool
		for _, issue := range []github.Issue{plain, first, second} {
			ready, _ := d.CoderReady(issue)
			got = append(got, ready)
		}
		if !slices.Equal(got, ready) {
			t.Fatalf("%s: ready = %v, want %v", step, got, ready)
		}
	}
	want("available", true, true, true)
	deadline := r.pauseClaude()
	want("paused", false, false, false)
	r.set(config.AgentCoder, "", "m2")
	want("early attempt", true, false, false)
	if err := r.invoke(context.Background(), r.gate.coderTurn(context.Background()), roleFix, func(ctx context.Context) error {
		want("early attempt running", false, false, false)
		return startedCall(nil)(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	want("proven model", true, false, true)
	r.set(config.AgentCoder, "codex", "")
	want("another provider", true, true, true)
	if _, err := r.live.Reset(config.AgentCoder); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(deadline)
	want("deadline", true, true, true)
}

func TestReadyRepairFollowsItsOwnCoder(t *testing.T) {
	r := newLiveReviewer(t, liveReviewerConfig())
	w := &issueWorker{cfg: liveReviewerConfig(), gate: r.gate, registry: newPRRegistry()}
	pin := config.AgentConfig{Provider: "claude", Model: "coder"}
	monitor := func(coder *config.AgentConfig) readypr.Monitor {
		handoff := &readypr.Handoff{}
		w.watchReady(withPinnedCoder(context.Background(), coder), handoff, readypr.Identify("o/r", 9), 4, publishedPR{repo: "o/r", url: "https://github.com/o/r/pull/9"}, &prRepairState{})
		return handoff.Monitor
	}
	pinned, live := monitor(&pin), monitor(nil)
	want := func(step string, ready bool, next time.Time) {
		t.Helper()
		if got, at := pinned.CoderReady(); got != ready || !at.Equal(next) {
			t.Fatalf("%s: ready = %t at %v, want %t at %v", step, got, at, ready, next)
		}
		if got, _ := live.CoderReady(); !got {
			t.Fatalf("%s: a repair without a pinned coder does not follow the dispatch gate", step)
		}
	}
	want("available", true, time.Time{})
	deadline := r.pauseClaude()
	r.set(config.AgentCoder, "", "m2")
	if ready, _, _ := r.gate.DispatchReady(); !ready {
		t.Fatal("the live coder has no early attempt")
	}
	want("early attempt of the live coder", false, deadline)
	r.set(config.AgentCoder, "codex", "")
	want("another provider", false, deadline)
	r.clock.advance(deadline)
	want("deadline", true, time.Time{})
}

func TestSettingsChangeAndCancellationMeetThePromptSubmission(t *testing.T) {
	for _, event := range []string{"switch", "cancel"} {
		t.Run(event, func(t *testing.T) {
			r := newLiveReviewer(t, liveReviewerConfig())
			deadline := r.pauseClaude()
			r.set(config.AgentReviewer, "", "m2")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			changed := make(chan struct{})
			var sent atomic.Bool
			err := r.invoke(ctx, r.reviewerTurn(), roleReview, func(ctx context.Context) error {
				ctx = launch.Guard(ctx, func(start func() error) error {
					if event == "cancel" {
						cancel()
						return start()
					}
					go func() {
						defer close(changed)
						r.change(config.AgentReviewer, config.AgentChange{Effort: strPtr("low")})
						if !sent.Load() {
							t.Error("the change came between the decision and the prompt")
						}
					}()
					return start()
				})
				return launch.Submit(ctx, "m2", func() error { sent.Store(true); return nil })
			})
			if event == "switch" {
				<-changed
				if err != nil || !sent.Load() {
					t.Fatalf("submission = %v, sent = %t", err, sent.Load())
				}
				return
			}
			if !errors.Is(err, context.Canceled) || sent.Load() || !r.available(r.reviewerTurn()) {
				t.Fatalf("canceled submission = %v, sent = %t, early attempt kept = %t", err, sent.Load(), r.available(r.reviewerTurn()))
			}
			r.wantPausedUntil(deadline)
		})
	}
}
