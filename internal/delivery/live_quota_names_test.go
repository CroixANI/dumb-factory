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
