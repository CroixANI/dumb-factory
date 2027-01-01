package delivery

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

func stoppedExecution() context.Context {
	c := shutdown.New(context.Background())
	c.Stop()
	return c.Execution()
}

func assertStopped(t *testing.T, what string, err error) {
	t.Helper()
	if !shutdown.IsStopped(err) || errors.Is(err, errProviderPaused) || isQuotaPause(err) {
		t.Fatalf("%s error = %v, want stopped by shutdown without a provider failure", what, err)
	}
}

func TestRefusedTurnRecordsNoProviderFailure(t *testing.T) {
	var mu sync.Mutex
	var events []runner.PauseEvent
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger(), Observer: func(ev runner.PauseEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, ev)
	}})
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
	authorized := 0
	gate.authorize = func(context.Context, github.Issue) error {
		authorized++
		return nil
	}
	once := newProviderGate(nil, nil, true, "claude", discardLogger())
	ctx := stoppedExecution()
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	for _, g := range []*providerGate{gate, once, nil} {
		for _, role := range []string{roleFix, roleConflict} {
			_, err := gatedCoder{gate: g, inner: coder, provider: "claude", role: role}.Run(ctx, "p", t.TempDir())
			assertStopped(t, role, err)
		}
		reviewer := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
		_, err := gatedReviewer{gate: g, inner: reviewer, provider: "claude"}.Review(ctx, "p", t.TempDir())
		assertStopped(t, roleReview, err)
		called := false
		assertStopped(t, "invoke", g.invoke(ctx, "claude", roleImplementation, func(context.Context) error {
			called = true
			return nil
		}))
		if called || reviewer.calls != 0 {
			t.Fatalf("refused call ran: invoke = %v, reviewer calls = %d", called, reviewer.calls)
		}
	}
	if coder.calls() != 0 || authorized != 0 {
		t.Fatalf("refused turns ran the coder %d times and authorized %d launches", coder.calls(), authorized)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 0 || pc.Status("claude").Paused || !pc.Available("claude") || len(once.ExhaustedProviders()) != 0 {
		t.Fatalf("refused turns changed provider state: events = %+v, exhausted = %v", events, once.ExhaustedProviders())
	}
}

func stoppingGate(c *shutdown.Controller, events *[]runner.PauseEvent) *providerGate {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger(), Observer: func(ev runner.PauseEvent) {
		*events = append(*events, ev)
	}})
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
	gate.authorize = func(context.Context, github.Issue) error {
		c.Stop()
		return nil
	}
	return gate
}

func TestFirstStepDuringLaunchAuthorizationRefusesTurn(t *testing.T) {
	dir := t.TempDir()
	launches := map[string]func(context.Context, *providerGate, *scriptedCoder, *fakeReviewer) error{
		"fix": func(ctx context.Context, g *providerGate, coder *scriptedCoder, _ *fakeReviewer) error {
			_, err := gatedCoder{gate: g, inner: coder, provider: "claude", role: roleFix}.Run(ctx, "p", dir)
			return err
		},
		"review": func(ctx context.Context, g *providerGate, _ *scriptedCoder, reviewer *fakeReviewer) error {
			_, err := gatedReviewer{gate: g, inner: reviewer, provider: "claude"}.Review(ctx, "p", dir)
			return err
		},
		"implementation": func(ctx context.Context, g *providerGate, coder *scriptedCoder, _ *fakeReviewer) error {
			_, err := (&issueWorker{gate: g}).implement(ctx, discardLogger(), &github.Issue{Number: 4}, "p", dir, coder, "claude", fakeImplementationSnapshot)
			return err
		},
		"implementation in a once batch": func(ctx context.Context, g *providerGate, coder *scriptedCoder, _ *fakeReviewer) error {
			g.once = true
			_, err := (&issueWorker{gate: g}).implement(ctx, discardLogger(), &github.Issue{Number: 4}, "p", dir, coder, "claude", fakeImplementationSnapshot)
			return err
		},
	}
	for name, launch := range launches {
		t.Run(name, func(t *testing.T) {
			c := shutdown.New(context.Background())
			var events []runner.PauseEvent
			gate := stoppingGate(c, &events)
			coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
			reviewer := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			assertStopped(t, name, launch(c.Execution(), gate, coder, reviewer))
			if !c.Stopping() || coder.calls() != 0 || reviewer.calls != 0 || c.Execution().Err() != nil {
				t.Fatalf("turn ran after a step during authorization: coder %d, reviewer %d", coder.calls(), reviewer.calls)
			}
			if len(events) != 0 || !gate.pauses.Available("claude") || len(gate.ExhaustedProviders()) != 0 {
				t.Fatalf("refused turn changed provider state: events = %+v", events)
			}
		})
	}
}

func TestRefusedTurnRecordsNoStep(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	issue := github.Issue{Number: 12}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withTrace(stoppedExecution(), tr)
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	_, err := tracedCoderRun(ctx, coder, roleImplementation, "claude", "p", t.TempDir())
	assertStopped(t, "coder", err)
	_, err = tracedReviewerRun(withRound(ctx, 1), &fakeReviewer{results: []*runner.ReviewResult{approve()}}, "claude", "p", t.TempDir())
	assertStopped(t, "reviewer", err)
	tr.finishIssue(workError(discardLogger(), "coder run failed", err))
	run := runForIssue(t, env.runs(), 12)
	if len(run.Steps) != 0 || run.Status != store.StatusInterrupted || coder.calls() != 0 {
		t.Fatalf("refused run recorded status %q and steps %+v", run.Status, run.Steps)
	}
}

func TestImplementationAdmissionRacesWithFirstStep(t *testing.T) {
	t.Run("step during the turn", func(t *testing.T) {
		c := shutdown.New(context.Background())
		pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
		w := &issueWorker{gate: newProviderGate(pc, nil, false, "claude", discardLogger())}
		coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
			c.Stop()
			return success()
		}}
		resp, err := w.implement(c.Execution(), discardLogger(), &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
		if err != nil || resp == nil || resp.Status != "success" || coder.calls() != 1 {
			t.Fatalf("admitted implementation = %+v, %v after %d calls", resp, err, coder.calls())
		}
	})
	t.Run("step before the retry", func(t *testing.T) {
		c := shutdown.New(context.Background())
		pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
		w := &issueWorker{gate: newProviderGate(pc, nil, false, "claude", discardLogger())}
		coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
			return nil, quotaErr(time.Now().Add(time.Hour))
		}}
		logger := slog.New(logCallback{Handler: discardLogger().Handler(), onLog: func(record slog.Record) {
			if strings.HasPrefix(record.Message, "implementation paused by provider quota") {
				c.Stop()
			}
		}})
		done := make(chan error)
		go func() {
			_, err := w.implement(c.Execution(), logger, &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
			done <- err
		}()
		select {
		case err := <-done:
			assertStopped(t, "implementation", err)
			if got := workError(discardLogger(), "coder run failed", err); got != ResultCanceled {
				t.Fatalf("refused retry result = %v, want canceled", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("quota wait did not end on the first step")
		}
		if coder.calls() != 1 || c.Execution().Err() != nil {
			t.Fatalf("coder calls = %d, execution = %v", coder.calls(), c.Execution().Err())
		}
	})
}

func TestRevalidationRetryEndsOnFirstStep(t *testing.T) {
	c := shutdown.New(context.Background())
	w := &issueWorker{poll: time.Hour, revalidate: func(context.Context, int) error {
		c.Stop()
		return errors.New("gh: 502")
	}}
	err := w.revalidateAfterPause(c.Execution(), discardLogger(), &github.Issue{Number: 4}, t.TempDir())
	if !shutdown.IsStopped(err) {
		t.Fatalf("revalidation retry = %v, want stopped by shutdown", err)
	}
}

func TestRefusedConflictRepairSpendsNoAttempt(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer(testPRURL)
	if got := r.ensureClean(stoppedExecution(), nil); got != gateCanceled {
		t.Fatalf("gate = %v (%s), want canceled", got, r.failure)
	}
	if r.repairs != 0 || len(e.coderPrompts) != 0 || len(e.pushes) != 0 || r.failure != "" {
		t.Fatalf("refused repair spent %d attempts, actions %v, failure %q", r.repairs, e.actions, r.failure)
	}

	c := shutdown.New(context.Background())
	e = newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.onCoder = func(context.Context) { c.Stop() }
	r = e.repairer(testPRURL)
	if got := r.ensureClean(c.Execution(), nil); got != gateRepaired || r.repairs != 1 || len(e.pushes) != 1 {
		t.Fatalf("admitted repair = %v, repairs %d, pushes %v", got, r.repairs, e.pushes)
	}
}

func TestFirstStepDuringConflictMergeRefusesRepair(t *testing.T) {
	c := shutdown.New(context.Background())
	var events []runner.PauseEvent
	gate := stoppingGate(c, &events)
	gate.authorize = nil
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer(testPRURL)
	merges := 0
	r.beginMerge = func(context.Context, string, git.MergeCheck) (conflictMerge, error) {
		merges++
		c.Stop()
		return e, nil
	}
	r.newCoder = func(int) runner.Coder {
		return gatedCoder{gate: gate, inner: repairCoder{e}, provider: "claude", role: roleConflict}
	}
	if got := r.ensureClean(c.Execution(), nil); got != gateCanceled {
		t.Fatalf("gate = %v (%s), want canceled", got, r.failure)
	}
	if merges != 1 || r.repairs != 0 || len(e.coderPrompts) != 0 || len(e.pushes) != 0 || r.failure != "" || len(events) != 0 {
		t.Fatalf("merges %d, repairs %d, coder %d, pushes %v, failure %q, events %+v", merges, r.repairs, len(e.coderPrompts), e.pushes, r.failure, events)
	}
}

func TestFirstStepDuringCILaunchSpendsNoAttempt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ci.json")
	e := newRepairEnv(publishedSHA(0))
	s := snap("MERGEABLE", "OPEN", e.head)
	c := shutdown.New(context.Background())
	var events []runner.PauseEvent
	gate := stoppingGate(c, &events)
	r := ciTestRepairer(e)
	r.newCICoder = func(int) runner.Coder {
		return gatedCoder{gate: gate, inner: repairCoder{e}, provider: "claude", role: roleFix}
	}
	a, err := r.runCI(c.Execution(), s, &github.CIFailure{RunID: 7, Attempt: 1, Evidence: "TestBroken"}, path, false, nil, nil, nil)
	if err != nil || !a.stop || a.outcome != monitorCanceled || a.escalate != "" {
		t.Fatalf("CI repair after a step during launch = %+v, %v", a, err)
	}
	if b, err := loadCI(path, testPRURL); err != nil || b.Attempts != 0 || len(e.coderPrompts) != 0 || len(events) != 0 {
		t.Fatalf("budget = %+v, %v; coder calls %d, events %+v", b, err, len(e.coderPrompts), events)
	}
}

func TestRefusedCIRepairSpendsNoAttempt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ci.json")
	e := newRepairEnv(publishedSHA(0))
	s := snap("MERGEABLE", "OPEN", e.head)
	run := func(ctx context.Context) conflictAction {
		r := ciTestRepairer(e)
		r.newCICoder = r.newCoder
		a, err := r.runCI(ctx, s, &github.CIFailure{RunID: 7, Attempt: 1, Evidence: "TestBroken"}, path, false, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := run(stoppedExecution()); !a.stop || a.outcome != monitorCanceled || a.escalate != "" {
		t.Fatalf("refused CI repair = %+v", a)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || len(e.coderPrompts) != 0 {
		t.Fatalf("refused CI repair reserved an attempt: %v, coder calls %d", err, len(e.coderPrompts))
	}
	if a := run(context.Background()); a.stop || a.head != publishedSHA(1) {
		t.Fatalf("CI repair after restart = %+v", a)
	}
	if b, err := loadCI(path, testPRURL); err != nil || b.Attempts != 1 {
		t.Fatalf("budget = %+v, %v; want one attempt", b, err)
	}
}

func TestRefusedReviewFixSpendsNoRound(t *testing.T) {
	c := shutdown.New(context.Background())
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}, onCall: func() { c.Stop() }}
	coder := successCoder()
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, coder, gh)
	gate := newProviderGate(runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()}), nil, false, "claude", discardLogger())
	l.newReviewer = func(config.AgentConfig, int) runner.Reviewer {
		return gatedReviewer{gate: gate, inner: rev, provider: "codex"}
	}
	l.newCoder = func(int) runner.Coder {
		return gatedCoder{gate: gate, inner: fixCoder{inner: coder, gh: gh}, provider: "claude", role: roleFix}
	}
	if got := l.run(c.Execution()); got != reviewCanceled {
		t.Fatalf("outcome = %v, want canceled", got)
	}
	if rev.calls != 1 || coder.calls != 0 || len(gh.comments) != 1 || len(gh.labels) != 0 || len(gh.pushes) != 0 || gh.readies != 0 {
		t.Fatalf("reviewer calls %d, fix calls %d, comments %d, labels %v, pushes %v", rev.calls, coder.calls, len(gh.comments), gh.labels, gh.pushes)
	}
}

func TestMergeWaitEndsOnFirstStep(t *testing.T) {
	head := publishedSHA(0)
	s := &scriptedMonitor{snaps: []github.PRSnapshot{snap("MERGEABLE", "OPEN", head)}}
	m := s.monitor(head)
	m.sleep = sleepCtx
	read := make(chan struct{}, 1)
	snapshot := m.snapshot
	m.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		defer func() { read <- struct{}{} }()
		return snapshot(ctx, repo, url)
	}
	c := shutdown.New(context.Background())
	done := make(chan monitorOutcome)
	go func() { done <- m.run(c.Execution()) }()
	<-read
	c.Stop()
	select {
	case got := <-done:
		if got != monitorCanceled || s.reads != 1 || len(s.reports) != 0 {
			t.Fatalf("outcome = %v after %d reads, reports %v", got, s.reads, s.reports)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("merge wait did not end on the first step")
	}
}

func TestRefusedArchiveTurnStartsNoCoder(t *testing.T) {
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	gate := newProviderGate(runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()}), nil, false, "claude", discardLogger())
	loop := archiveCoderLoop{gate: gate, coder: gatedCoder{gate: gate, inner: coder, provider: "claude", role: roleArchive},
		provider: "claude", dir: t.TempDir(), logger: discardLogger(), build: func([]string) (archiveRender, error) { return archiveRender{prompt: "p"}, nil }}
	_, err := loop.run(stoppedExecution(), []string{"graceful-agent-shutdown"})
	assertStopped(t, "archive", err)
	if coder.calls() != 0 || gate.pauses.Status("claude").Paused {
		t.Fatalf("refused archive ran the coder %d times or paused the provider", coder.calls())
	}
}

func TestRefusedResumeTurnSpendsNoCall(t *testing.T) {
	in := ResumeStepInput{Authorize: func(context.Context) (ResumeDecision, error) { return ResumeDecision{}, nil }}
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	res := &ResumeStepResult{}
	step := &ResumeStep{}
	ok := step.harness(stoppedExecution(), discardLogger(), in, res, func() string { return "claude" }, roleFix, func(ctx context.Context, _ bool) error {
		_, err := gatedCoder{inner: coder, provider: "claude", role: roleFix}.Run(ctx, "p", t.TempDir())
		return err
	}, nil)
	if ok || res.Outcome != ResumeStepCanceled || res.Reason != ResumeStepStopRequested || res.Calls != 0 || res.writersMayRun || coder.calls() != 0 {
		t.Fatalf("refused resume turn = %+v, coder calls %d", res, coder.calls())
	}
}

func TestMergeCheckRetryEndsOnFirstStep(t *testing.T) {
	c := shutdown.New(context.Background())
	e := newRepairEnv(publishedSHA(0))
	r := e.repairer(testPRURL)
	r.sleep = nil
	r.retryDelay = time.Hour
	r.check = func(context.Context, string, string, string) (git.MergeCheck, error) {
		e.checks++
		c.Stop()
		return git.MergeCheck{}, git.ErrMergeCheck
	}
	done := make(chan gateResult, 1)
	go func() {
		_, res := r.checkWithRetry(c.Execution())
		done <- res
	}()
	select {
	case got := <-done:
		if got != gateCanceled || e.checks != 1 || r.failure != "" || c.Execution().Err() != nil {
			t.Fatalf("gate = %v after %d checks, failure %q, execution %v", got, e.checks, r.failure, c.Execution().Err())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("merge check retry did not end on the first step")
	}
}

func TestUnknownMergeabilityRetryEndsOnFirstStep(t *testing.T) {
	c := shutdown.New(context.Background())
	pr := trackedPR(10, publishedSHA(0))
	reads := 0
	r := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(), unknownRetry: time.Hour,
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
			reads++
			c.Stop()
			return idleSnapshot(pr, "UNKNOWN"), nil
		},
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.settledSnapshot(c.Execution(), discardLogger(), pr, r.observer(pr, &prRepairState{}))
		done <- err
	}()
	select {
	case err := <-done:
		if !shutdown.IsStopped(err) || reads != 1 || c.Execution().Err() != nil {
			t.Fatalf("settled snapshot = %v after %d reads, execution %v", err, reads, c.Execution().Err())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("unknown mergeability retry did not end on the first step")
	}
}

func TestAdmittedDeliveryRetryOutlivesFirstStep(t *testing.T) {
	c := shutdown.New(context.Background())
	c.Stop()
	reads := 0
	read := func(context.Context, string, string) (github.PRSnapshot, error) {
		reads++
		if reads == 1 {
			return github.PRSnapshot{}, errors.New("gh: 502")
		}
		return snap("MERGEABLE", "OPEN", publishedSHA(0)), nil
	}
	pr := publishedPR{repo: "o/r", url: testPRURL}
	sleep := func(ctx context.Context, d time.Duration) error {
		if d != time.Second {
			t.Fatalf("first retry = %v, want 1s", d)
		}
		return sleepCtx(ctx, time.Millisecond)
	}
	if _, err := readPRBeforeWrite(c.Execution(), discardLogger(), pr, read, &readRetries{}, sleep); err != nil || reads != 2 {
		t.Fatalf("delivery read = %v after %d reads, want success after a retry", err, reads)
	}
}
