package delivery

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

func (c *liveCoder) wantOneEarlyAttempt(provider string, before time.Time) {
	c.t.Helper()
	c.wantProbes(provider)
	if st := c.gate.pauses.Status(provider); !st.Paused || st.Probing || !st.NextAttempt.After(before) || !c.clock.Now().Equal(before) {
		c.t.Fatalf("pause = %+v at %v, want it intact since %v", st, c.clock.Now(), before)
	}
}

func TestEveryCoderStepUsesTheEarlyAttemptOfAModelSwitch(t *testing.T) {
	claude := config.AgentConfig{Provider: "claude", Model: "opus"}
	switchModel := func(c *liveCoder) time.Time {
		c.asleep()
		now := c.clock.Now()
		c.use("claude", "", "sonnet")
		return now
	}
	for name, run := range map[string]func(*testing.T){
		"implementation": func(t *testing.T) {
			l := newLiveIssue(t, claude)
			l.plan("claude", liveEditQuota)
			l.start()
			now := switchModel(l.liveCoder)
			l.finish(ResultCanceled)
			l.published()
			l.wantCalls("claude", "claude")
			l.wantStepProviders("claude opus", "claude sonnet")
			l.wantOneEarlyAttempt("claude", now)
		},
		"check repair": func(t *testing.T) {
			l := newLiveChecks(t, claude)
			l.plan("claude", liveEdit, liveQuota)
			l.start()
			now := switchModel(l.liveCoder)
			l.finish(ResultCanceled)
			l.published()
			l.wantCalls("claude", "claude", "claude")
			l.wantOneEarlyAttempt("claude", now)
		},
		"review fix": func(t *testing.T) {
			f := newLiveFix(t, claude)
			f.plan("claude", liveEditQuota)
			f.review()
			now := switchModel(f.liveCoder)
			f.want(reviewApproved)
			f.wantCalls("claude", "claude")
			f.wantOneEarlyAttempt("claude", now)
		},
		"conflict": func(t *testing.T) {
			l, r, _, pushes, providers := liveConflict(t, func(l *liveCoder, n int, _, dir string) (*runner.CoderResult, error) {
				if n == 1 {
					writeFixture(t, dir, fixtureTasks, "partial resolution\n")
					return nil, quotaErr(l.clock.Now().Add(time.Hour))
				}
				writeFixture(t, dir, fixtureTasks, fixtureTaskList("3.5", "3.6"))
				return &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-70-x")}, nil
			})
			done := make(chan gateResult, 1)
			go func() { done <- r.ensureClean(context.Background(), nil) }()
			now := switchModel(l)
			if got := receiveOutcome(t, done); got != gateRepaired || r.repairs != 1 || len(*pushes) != 1 || len(*providers) != 2 {
				t.Fatalf("gate = %v (%s), repairs = %d, pushes = %v, providers = %v", got, r.failure, r.repairs, *pushes, *providers)
			}
			l.wantOneEarlyAttempt("claude", now)
		},
		"CI": func(t *testing.T) {
			c := newLiveCI(t)
			c.plan("claude", liveEditQuota)
			c.start()
			now := switchModel(c.liveCoder)
			c.want("", 1, "")
			c.wantCalls("claude", "claude")
			c.wantOneEarlyAttempt("claude", now)
		},
		"archive": func(t *testing.T) {
			a := newLiveArchive(t)
			a.liveCoder.plan("claude", liveEditQuota)
			a.start(context.Background())
			now := switchModel(a.liveCoder)
			if got := receiveOutcome(t, a.done); got.err != nil {
				t.Fatalf("archive = %v", got.err)
			}
			a.wantCalls("claude", "claude")
			a.wantOneEarlyAttempt("claude", now)
		},
		"admitted resume": func(t *testing.T) {
			r := newLiveResume(t, claude, discardLogger())
			r.plan("claude", liveEditQuota)
			r.start()
			now := switchModel(r.liveCoder)
			wantOutcome(t, receiveOutcome(t, r.done), ResumeStepDone, "")
			r.wantCalls("claude", "claude")
			r.wantOneEarlyAttempt("claude", now)
		},
	} {
		t.Run(name, run)
	}
}

func TestEarlyACPAttemptAdmitsTheNextTaskOfItsSession(t *testing.T) {
	l := newLiveChecks(t, acpCoder())
	l.pauseCoder("antigravity")
	l.start()
	l.asleep()
	l.wantCalls()
	now := l.clock.Now()
	l.use("agy", "acp", "test")
	l.finish(ResultCanceled)
	l.published()
	l.wantCalls("agy")
	if turns := strings.Fields(testcmd.Read(filepath.Join(l.liveCoder.bin, "turns"))); len(turns) != 2 {
		t.Errorf("session turns = %q, want the implementation and one repair", turns)
	}
	l.wantOneEarlyAttempt("antigravity", now)
}

func TestRetainedSessionReleasesAProbeItDidNotSubmit(t *testing.T) {
	stale := errors.New("checkout changed")
	for _, tc := range []struct {
		name   string
		verify error
		want   error
	}{
		{"authorization refused", nil, stale},
		{"checkout refused", stale, stale},
		{"settings changed", nil, errCoderChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFix(t, acpCoder())
			turn := f.gate.coderTurn(f.ctx)
			session := f.loop.openSession(f.ctx, turn.agent, f.loop.branch, f.head)
			run := func(verify error) error {
				_, err := session.run(turn.enter(f.ctx), stepCheckRepair, matrixIssue, f.dir, f.loop.branch, session.head, "repair", func(context.Context) error { return verify })
				return err
			}
			if err := run(nil); err != nil {
				t.Fatal(err)
			}
			f.pauseCoder("antigravity")
			f.clock.advance(f.clock.Now().Add(time.Hour))
			authorize := f.gate.authorize
			switch tc.name {
			case "authorization refused":
				f.gate.authorize = func(context.Context, github.Issue) error { return stale }
			case "settings changed":
				f.gate.authorize = func(context.Context, github.Issue) error { f.awayAndBack(); return nil }
			}
			if err := run(tc.verify); !errors.Is(err, tc.want) {
				t.Fatalf("refused task = %v, want %v", err, tc.want)
			}
			f.gate.authorize = authorize
			if st := f.gate.pauses.Status("antigravity"); !st.Paused || st.Probing || !f.gate.pauses.Available("antigravity") {
				t.Fatalf("pause after the refusal = %+v", st)
			}
			if turns := strings.Fields(testcmd.Read(filepath.Join(f.liveCoder.bin, "turns"))); len(turns) != 1 {
				t.Errorf("session turns = %q, want none after the refusal", turns)
			}
		})
	}
}

func TestRefusedHandoffLeavesTheEarlyAttemptUnused(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "agy"})
	l.plan("agy", liveEditQuota)
	l.start()
	l.asleep()
	l.use("agy", "acp", "test")
	l.finish(ResultHeld)
	l.wantCalls("agy")
	l.wantHeld("agy.txt")
	l.wantProbes()
	if !l.gate.pauses.AvailableCall(runner.PauseCall{Provider: "antigravity", Agent: config.AgentCoder, Model: "test"}) {
		t.Error("the refused handoff used the early attempt")
	}
}

func TestSwitchDuringTheACPHandshakeUsesTheLatestSettings(t *testing.T) {
	for _, early := range []bool{false, true} {
		t.Run(fmt.Sprintf("early=%t", early), func(t *testing.T) {
			l := newLiveIssue(t, acpCoder())
			file := func(name string) string { return filepath.Join(l.liveCoder.bin, name) }
			testcmd.Write(file("hold-handshake"), "")
			now, probes := l.clock.Now(), []string(nil)
			if early {
				l.pauseCoder("antigravity")
				probes = []string{"antigravity", "antigravity"}
			}
			l.start()
			if early {
				l.asleep()
				l.use("agy", "acp", "test")
			}
			waitFor(t, "the handshake", func() bool { return testcmd.Exists(file("holding")) })
			l.change(config.AgentCoder, "low")
			testcmd.Write(file("release"), "")
			l.finish(ResultCanceled)
			l.published()
			l.wantCalls("agy", "agy")
			if turns := strings.Fields(testcmd.Read(file("turns"))); len(turns) != 1 {
				t.Errorf("prompts = %q, want one", turns)
			}
			steps := l.steps()
			if len(steps) != 1 || steps[0].Settings.Effort != "low" || steps[0].Attempt != 1 {
				t.Errorf("steps = %+v, want one with the latest effort", steps)
			}
			l.wantProbes(probes...)
			if early != l.gate.pauses.Status("antigravity").Paused || !l.clock.Now().Equal(now) {
				t.Errorf("pause = %+v", l.gate.pauses.Status("antigravity"))
			}
		})
	}
}

func TestLateQuotaDuringTheACPHandshakeWithholdsThePrompt(t *testing.T) {
	l := newLiveIssue(t, acpCoder())
	file := func(name string) string { return filepath.Join(l.liveCoder.bin, name) }
	testcmd.Write(file("hold-handshake"), "")
	late, ok := l.gate.pauses.TryAcquireCall(runner.PauseCall{Provider: "antigravity", Model: "test"})
	if !ok {
		t.Fatal("antigravity is not available")
	}
	l.pauseCoder("antigravity")
	l.start()
	l.asleep()
	l.use("agy", "acp", "test")
	waitFor(t, "the handshake", func() bool { return testcmd.Exists(file("holding")) })
	reset := l.clock.Now().Add(2 * time.Hour)
	late.Done(&runner.QuotaError{Provider: "antigravity", ResetAt: reset})
	testcmd.Write(file("release"), "")
	l.asleep()
	if testcmd.Exists(file("turns")) {
		t.Fatal("the withheld prompt reached the provider")
	}
	l.clock.advance(reset)
	l.finish(ResultCanceled)
	l.published()
	if turns := strings.Fields(testcmd.Read(file("turns"))); len(turns) != 1 || len(l.steps()) != 1 {
		t.Errorf("prompts = %q, steps = %+v", turns, l.steps())
	}
	l.wantCalls("agy", "agy")
}

func TestQuotaOfAnOmittedModelBlocksItsEarlyAttempt(t *testing.T) {
	for name, actions := range map[string][]string{"fresh session": {liveQuota}, "retained session": {liveEdit, liveQuota}} {
		actions := actions
		t.Run(name, func(t *testing.T) {
			l := newLiveChecks(t, acpCoder())
			l.plan("agy", actions...)
			l.start()
			l.asleep()
			calls := testcmd.Read(filepath.Join(l.liveCoder.bin, "calls"))
			l.use("agy", "acp", "test")
			time.Sleep(20 * time.Millisecond)
			l.asleep()
			l.wantProbes()
			if got := testcmd.Read(filepath.Join(l.liveCoder.bin, "calls")); got != calls {
				t.Fatalf("calls = %q, want %q", got, calls)
			}
			if l.gate.pauses.AvailableCall(runner.PauseCall{Provider: "antigravity", Agent: config.AgentCoder, Model: "test"}) {
				t.Fatal("the exhausted model got an early attempt")
			}
			l.clock.advance(l.clock.Now().Add(time.Hour))
			l.finish(ResultCanceled)
			l.published()
		})
	}
}

func (l *liveIssue) prompted() []string {
	path := filepath.Join(l.liveCoder.bin, "prompted-models")
	if !testcmd.Exists(path) {
		return nil
	}
	return strings.Fields(testcmd.Read(path))
}

func TestACPModelNamesShareOneQuota(t *testing.T) {
	const family, full, other = "gemini-4-neon", "gemini-4-neon-high", "gemini-4-other"
	for _, tc := range []struct {
		name, first, next string
		offered           []string
		sessions          int
		early             string
	}{
		{name: "family then full name", first: family, next: full, offered: []string{family, other}, sessions: 2},
		{name: "full name then family", first: full, next: family, offered: []string{family, other}, sessions: 1},
		{name: "full name offered as its own model", first: family, next: full, offered: []string{family, full}, sessions: 2, early: full},
		{name: "full name of another model", first: other, next: full, offered: []string{family, other}, sessions: 2, early: family},
	} {
		t.Run(tc.name, func(t *testing.T) {
			coder := acpCoder()
			coder.Model, coder.Effort = tc.first, "high"
			l := newLiveIssue(t, coder)
			testcmd.Write(filepath.Join(l.liveCoder.bin, "offered-models"), strings.Join(tc.offered, " "))
			l.plan("agy", liveQuota)
			l.start()
			l.asleep()
			deadline := l.gate.pauses.Status("antigravity").NextAttempt
			l.use("agy", "acp", tc.next)
			available := func(model string) bool {
				return l.gate.pauses.AvailableCall(runner.PauseCall{Provider: "antigravity", Agent: config.AgentCoder, Model: model, Transport: "acp"})
			}
			sessions := []string{"agy", "agy"}[:tc.sessions]
			if tc.early != "" {
				l.finish(ResultCanceled)
				l.published()
				l.wantCalls(sessions...)
				if got := l.prompted(); len(got) != 2 || got[1] != tc.early {
					t.Fatalf("prompted models = %q, want the early attempt on %s", got, tc.early)
				}
				if !available(tc.next) || !available(tc.early) || available(tc.first) {
					t.Fatalf("available: %s = %t, %s = %t, %s = %t", tc.next, available(tc.next), tc.early, available(tc.early), tc.first, available(tc.first))
				}
				return
			}
			waitFor(t, "the refused session", func() bool {
				return len(strings.Fields(testcmd.Read(filepath.Join(l.liveCoder.bin, "calls")))) == tc.sessions
			})
			l.asleep()
			time.Sleep(50 * time.Millisecond)
			l.asleep()
			l.wantCalls(sessions...)
			if got := l.prompted(); len(got) != 1 || available(tc.next) || available(tc.first) {
				t.Fatalf("prompted models = %q; the exhausted model is available as %s = %t, %s = %t", got, tc.next, available(tc.next), tc.first, available(tc.first))
			}
			if st := l.gate.pauses.Status("antigravity"); !st.Paused || st.Probing || !st.NextAttempt.Equal(deadline) {
				t.Fatalf("pause = %+v, want it until %v", st, deadline)
			}
			l.clock.advance(deadline)
			l.finish(ResultCanceled)
			l.published()
			l.wantCalls(append(slices.Clone(sessions), "agy")...)
			if got := l.prompted(); len(got) != 2 || len(l.steps()) != 2 {
				t.Fatalf("prompted models = %q, steps = %+v", got, l.steps())
			}
		})
	}
}

func TestRetainedSessionWaitsForTheResetOfItsVerifiedModel(t *testing.T) {
	coder := acpCoder()
	coder.Model, coder.Effort = "gemini-4-neon-high", "high"
	f := newLiveFix(t, coder)
	testcmd.Write(filepath.Join(f.liveCoder.bin, "offered-models"), "gemini-4-neon")
	turn := f.gate.coderTurn(f.ctx)
	session := f.loop.openSession(f.ctx, turn.agent, f.loop.branch, f.head)
	run := func() error {
		_, err := session.run(turn.enter(f.ctx), stepCheckRepair, matrixIssue, f.dir, f.loop.branch, session.head, "repair", func(context.Context) error { return nil })
		return err
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	pauses := f.gate.pauses
	call := func(model string, result error) {
		t.Helper()
		permit, ok := pauses.TryAcquireCall(runner.PauseCall{Provider: "antigravity", Agent: config.AgentReviewer, Model: model})
		if !ok {
			t.Fatalf("%s is not available", model)
		}
		permit.Done(result)
	}
	pauses.SelectModel(config.AgentReviewer, "antigravity", "other")
	f.pauseCoder("antigravity")
	pauses.SelectModel(config.AgentReviewer, "antigravity", "gemini-4-neon")
	reset := f.clock.Now().Add(3 * time.Hour)
	call("gemini-4-neon", &runner.QuotaError{Provider: "antigravity", ResetAt: reset})
	f.clock.advance(f.clock.Now().Add(time.Hour))
	call("other", nil)
	assigned := runner.PauseCall{Provider: "antigravity", Agent: config.AgentCoder, Model: coder.Model, Transport: "acp", Binary: coder.EffectiveBinary()}
	unverified := assigned
	unverified.Binary = "another"
	if !pauses.AvailableCall(unverified) {
		t.Fatal("the coder waits before its model is known to be exhausted")
	}
	if err := run(); !errors.Is(err, errProviderPaused) {
		t.Fatalf("task before the reset = %v", err)
	}
	if st := pauses.CallStatus(assigned); st.Available || !st.RetryAt.Equal(reset) {
		t.Fatalf("coder after the refusal = %+v, want it to wait for %v", st, reset)
	}
	if turns := strings.Fields(testcmd.Read(filepath.Join(f.liveCoder.bin, "turns"))); len(turns) != 1 {
		t.Errorf("session turns = %q, want none after the quota", turns)
	}
}

func TestBinaryChangeDoesNotPromptAnUnprovenModel(t *testing.T) {
	const family, full = "gemini-4-neon", "gemini-4-neon-high"
	coder := acpCoder()
	coder.Model, coder.Effort = "former", "high"
	f := newLiveFix(t, coder)
	second := filepath.Join(t.TempDir(), "agy")
	testcmd.Install(t, second, "live-coder", "agy")
	testcmd.Write(filepath.Join(f.liveCoder.bin, "offered-models"), strings.Join([]string{family, full}, " "))
	testcmd.Write(filepath.Join(filepath.Dir(second), "offered-models"), family)
	prompted := func(binary string) []string {
		path := filepath.Join(filepath.Dir(binary), "prompted-models")
		if !testcmd.Exists(path) {
			return nil
		}
		return strings.Fields(testcmd.Read(path))
	}
	f.pauseCoder("antigravity")
	before := f.gate.pauses.Status("antigravity")
	f.use("agy", "acp", full)
	head := f.head
	run := func() error {
		turn := f.gate.coderTurn(f.ctx)
		session := turn.bind(f.loop.openSession(f.ctx, turn.agent, f.loop.branch, head))
		_, err := session.run(turn.enter(f.ctx), stepCheckRepair, matrixIssue, f.dir, f.loop.branch, head, "repair", func(context.Context) error { return nil })
		head = session.head
		return err
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	reloaded := *f.cfg
	reloaded.Coder = f.live.Snapshot().Coder.Settings.AgentConfig()
	reloaded.Coder.Binary = second
	if _, err := f.live.Reload(&reloaded); err != nil {
		t.Fatal(err)
	}
	pauses := f.gate.pauses
	pauses.SelectModel(config.AgentReviewer, "antigravity", "other")
	pauses.SelectModel(config.AgentReviewer, "antigravity", family)
	probe, ok := pauses.TryAcquireCall(runner.PauseCall{Provider: "antigravity", Agent: config.AgentReviewer, Model: family})
	if !ok || !probe.Probe() {
		t.Fatalf("probe of the family = %+v", probe)
	}
	for i := 0; i < 2; i++ {
		if err := run(); !errors.Is(err, errProviderPaused) {
			t.Fatalf("task with the unproven model = %v", err)
		}
	}
	if got := prompted(second); len(got) != 0 {
		t.Fatalf("the second peer received %q during the probe", got)
	}
	if starts := strings.Fields(testcmd.Read(filepath.Join(filepath.Dir(second), "starts"))); len(starts) != 1 {
		t.Fatalf("sessions of the second peer = %q, want one", starts)
	}
	if ready, _, _ := f.gate.DispatchReady(); ready {
		t.Fatal("the scheduler does not wait for the unproven model")
	}
	waited := make(chan error, 1)
	go func() { waited <- f.gate.waitAvailable(f.gate.coderTurn(f.ctx).enter(f.ctx), "antigravity") }()
	probe.Done(nil)
	if err := receiveOutcome(t, waited); err != nil {
		t.Fatal(err)
	}
	if ready, _, _ := f.gate.DispatchReady(); !ready {
		t.Fatal("the scheduler waits after the success of the model")
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if a, b := prompted(filepath.Join(f.liveCoder.bin, "agy")), prompted(second); !slices.Equal(a, []string{full}) || !slices.Equal(b, []string{family}) {
		t.Fatalf("prompted models = %q and %q", a, b)
	}
	if after := pauses.Status("antigravity"); after != before {
		t.Fatalf("pause = %+v, want %+v", after, before)
	}
}
