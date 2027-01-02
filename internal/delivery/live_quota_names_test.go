package delivery

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

const otherModel = "gemini-4-other"

func newKnownNames(t *testing.T, offered ...string) *twoPeers {
	t.Helper()
	p := newTwoPeers(t, familyModel)
	p.offer(p.first(), append(offered, otherModel)...)
	for _, name := range []string{familyModel, fullModel} {
		p.use("agy", "acp", name)
		if err := p.runSession(); err != nil {
			t.Fatal(err)
		}
	}
	testcmd.Write(filepath.Join(filepath.Dir(p.first()), "prompted-models"), "")
	return p
}

func (p *twoPeers) planFirst(actions ...string) {
	testcmd.Write(filepath.Join(filepath.Dir(p.first()), "agy.plan"), strings.Join(actions, "\n")+"\n")
}

func (p *twoPeers) runHeadless() error {
	p.setupEnv.t.Helper()
	turn := p.gate.headlessCoderTurn(p.ctx)
	_, err := p.gate.gateCoder(p.w.newCoder("conflict", discardLogger()), roleConflict).Run(turn.enter(p.ctx), "repair", p.dir)
	gitFixture(p.setupEnv.t, p.dir, "reset", "-q", "--hard", p.head)
	return err
}

func (p *twoPeers) wantPrompted(want ...string) {
	p.setupEnv.t.Helper()
	if got := peerLines(p.first(), "prompted-models"); !slices.Equal(got, want) {
		p.setupEnv.t.Fatalf("prompted models = %q, want %q", got, want)
	}
}

func (p *twoPeers) quotaOfOther() {
	p.setupEnv.t.Helper()
	p.planFirst(liveQuota, liveIncomplete, liveIncomplete, liveIncomplete, liveIncomplete)
	if _, quota := runner.AsQuotaError(p.runSession()); !quota {
		p.setupEnv.t.Fatal("the other model did not reach its quota")
	}
	p.deadline = p.gate.pauses.Status("antigravity").NextAttempt
}

func TestAlternatingNamesOfOneModelGetOneEarlyAttempt(t *testing.T) {
	for name, tc := range map[string]struct{ offered, prompted []string }{
		"one model":  {[]string{familyModel}, []string{otherModel, familyModel}},
		"two models": {[]string{familyModel, fullModel}, []string{otherModel, familyModel, fullModel, familyModel, fullModel}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newKnownNames(t, tc.offered...)
			p.use("agy", "acp", otherModel)
			p.quotaOfOther()
			p.use("agy", "acp", fullModel)
			for i, next := range []string{familyModel, fullModel, familyModel, fullModel} {
				p.use("agy", "acp", next)
				admitted := i < len(tc.prompted)-1
				if ready, _, _ := p.gate.DispatchReady(); ready != admitted {
					t.Fatalf("dispatch after change %d = %t, want %t", i, ready, admitted)
				}
				if err := p.runSession(); err == nil || errors.Is(err, errProviderPaused) == admitted {
					t.Fatalf("attempt after change %d = %v, want admission %t", i, err, admitted)
				}
			}
			p.wantPrompted(tc.prompted...)
			p.wantNoCall()
		})
	}
}

func TestNewNameOfTheSameModelAfterAPinnedQuotaWaits(t *testing.T) {
	p := newKnownNames(t, familyModel)
	pin := p.live.Snapshot().Coder.Settings.AgentConfig()
	pin.Model = otherModel
	live := p.ctx
	p.ctx = withPinnedCoder(live, &pin)
	p.quotaOfOther()
	p.ctx = live
	p.planFirst(liveEdit)
	p.use("agy", "acp", familyModel)
	if ready, _, next := p.gate.DispatchReady(); ready || !next.Equal(p.deadline) {
		t.Fatalf("dispatch = %t at %v, want it at %v", ready, next, p.deadline)
	}
	if err := p.runSession(); !errors.Is(err, errProviderPaused) {
		t.Fatalf("attempt with another name of the same model = %v", err)
	}
	p.wantPrompted(otherModel)
	p.wantNoCall()
	p.clock.advance(p.deadline)
	if err := p.runSession(); err != nil {
		t.Fatalf("recovery = %v", err)
	}
	p.wantPrompted(otherModel, familyModel)
}

func TestAlternatingTransportsOfOneModelGetOneEarlyAttempt(t *testing.T) {
	type step struct{ transport, model string }
	session, repair := step{"acp", fullModel}, step{"headless", familyModel}
	for name, tc := range map[string]struct {
		offered  []string
		steps    []step
		sessions []string
		repairs  []string
	}{
		"ACP first":      {[]string{familyModel}, []step{session, repair}, []string{familyModel}, nil},
		"headless first": {[]string{familyModel}, []step{repair, session}, nil, []string{familyModel}},
		"two models": {[]string{familyModel, fullModel}, []step{session, repair},
			[]string{fullModel, fullModel, fullModel}, []string{familyModel, familyModel, familyModel}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newTwoPeers(t, fullModel)
			p.offer(p.first(), append(tc.offered, otherModel)...)
			if err := p.runSession(); err != nil {
				t.Fatal(err)
			}
			testcmd.Write(filepath.Join(filepath.Dir(p.first()), "prompted-models"), "")
			p.use("agy", "acp", otherModel)
			p.quotaOfOther()
			p.planFirst(liveIncomplete, liveIncomplete, liveIncomplete, liveIncomplete, liveIncomplete, liveIncomplete)
			for round := 0; round < 3; round++ {
				for _, next := range tc.steps {
					p.use("agy", next.transport, next.model)
					run := p.runSession
					if next.transport == "headless" {
						run = p.runHeadless
					}
					if err := run(); err == nil {
						t.Fatalf("attempt with %+v succeeded", next)
					}
				}
			}
			p.wantPrompted(append([]string{otherModel}, tc.sessions...)...)
			if got := peerLines(p.first(), "headless-models"); !slices.Equal(got, tc.repairs) {
				t.Fatalf("models of headless calls = %q, want %q", got, tc.repairs)
			}
			p.wantNoCall()
		})
	}
}

func TestKeptAttemptFollowsOnlyAnUnchangedDefault(t *testing.T) {
	known := func(t *testing.T) *twoPeers {
		p := newTwoPeers(t, "")
		p.offer(p.first(), familyModel, fullModel, otherModel)
		p.offer(p.second, fullModel, familyModel)
		for _, model := range []string{"", familyModel} {
			p.use("agy", "acp", model)
			if err := p.runSession(); err != nil {
				t.Fatal(err)
			}
		}
		p.reload(p.second, "")
		if err := p.runSession(); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{"calls", "prompted-models"} {
			testcmd.Write(filepath.Join(filepath.Dir(p.second), file), "")
		}
		testcmd.Write(filepath.Join(filepath.Dir(p.first()), "prompted-models"), "")
		p.reload("agy", otherModel)
		p.quotaOfOther()
		p.use("agy", "acp", familyModel)
		p.use("agy", "acp", "")
		return p
	}
	attempts := func(p *twoPeers, admitted bool) {
		p.setupEnv.t.Helper()
		for i := 0; i < 3; i++ {
			if err := p.runSession(); err == nil || errors.Is(err, errProviderPaused) == (admitted && i == 0) {
				p.setupEnv.t.Fatalf("attempt %d = %v", i, err)
			}
			if ready, _, next := p.gate.DispatchReady(); ready || !next.Equal(p.deadline) {
				p.setupEnv.t.Fatalf("dispatch after attempt %d = %t at %v, want it at %v", i, ready, next, p.deadline)
			}
		}
	}
	t.Run("unchanged", func(t *testing.T) {
		p := known(t)
		attempts(p, true)
		p.wantPrompted(otherModel, familyModel)
		p.wantNoCall()
	})
	t.Run("changed before the handshake", func(t *testing.T) {
		p := known(t)
		starts := len(peerLines(p.first(), "starts"))
		p.offer(p.first(), fullModel, familyModel, otherModel)
		attempts(p, false)
		p.wantPrompted(otherModel)
		if got := len(peerLines(p.first(), "starts")); got != starts+1 {
			t.Fatalf("handshakes = %d, want one", got-starts)
		}
		p.wantNoCall()
		p.use("agy", "acp", familyModel)
		if err := p.runSession(); err == nil || errors.Is(err, errProviderPaused) {
			t.Fatalf("attempt with the covered model = %v", err)
		}
		p.wantPrompted(otherModel, familyModel)
	})
	t.Run("another known default of another binary", func(t *testing.T) {
		p := known(t)
		p.reload(p.second, "")
		attempts(p, false)
		p.wantNoCall()
		p.reload("agy", "")
		attempts(p, true)
		p.wantPrompted(otherModel, familyModel)
	})
}
