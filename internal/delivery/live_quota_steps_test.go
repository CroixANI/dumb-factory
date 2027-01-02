package delivery

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
