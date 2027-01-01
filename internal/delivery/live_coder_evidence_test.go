package delivery

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
)

type fixStep struct {
	name            string
	from            config.AgentConfig
	plan            []string
	next, transport string
	calls           []string
	repair          bool
	representative  bool
}

func pausedFixSteps() []fixStep {
	claude := config.AgentConfig{Provider: "claude"}
	return []fixStep{
		{"fix headless to headless", claude, []string{liveQuota}, "codex", "", []string{"claude"}, false, false},
		{"fix headless to ACP", claude, []string{liveQuota}, "agy", "acp", []string{"claude"}, false, false},
		{"fix ACP to headless", acpCoder(), []string{liveQuota}, "claude", "", []string{"agy"}, false, true},
		{"check repair headless to headless", claude, []string{liveEdit, liveQuota}, "codex", "", []string{"claude", "claude"}, true, true},
		{"check repair headless to ACP", claude, []string{liveEdit, liveQuota}, "agy", "acp", []string{"claude", "claude"}, true, false},
		{"check repair ACP to headless", acpCoder(), []string{liveEdit, liveQuota}, "claude", "", []string{"agy"}, true, false},
	}
}

type pausedFix struct {
	*liveFix
	step          fixStep
	claimed       atomic.Int64
	publishedBase atomic.Value
	base          string
	before        string
	checks        *issueChecks
}

func newPausedFix(t *testing.T, step fixStep, pinned bool) *pausedFix {
	t.Helper()
	p := &pausedFix{step: step}
	p.liveFix = newLiveFixChecks(t, step.from, &p.claimed)
	p.base = gitFixture(t, p.dir, "rev-parse", reviewBaseRef)
	p.publishedBase.Store(p.base)
	if pinned {
		p.rev.results[0].BaseSHA = p.base
	}
	p.loop.retryDelay = time.Millisecond
	read, open := p.loop.snapshot, p.loop.newChecks
	p.loop.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := read(ctx, repo, url)
		s.BaseSHA = p.publishedBase.Load().(string)
		return s, err
	}
	p.loop.newChecks = func(session *issueCoderSession, round int) *issueChecks {
		p.checks = open(session, round)
		return p.checks
	}
	p.plan(step.from.Provider, step.plan...)
	return p
}

func (p *pausedFix) pauseStep() {
	t := p.setupEnv.t
	t.Helper()
	p.review()
	p.asleep()
	p.wantCalls(p.step.calls...)
	if committed := p.headLocal() != p.head; committed != p.step.repair {
		t.Fatalf("local fix committed = %t, want %t", committed, p.step.repair)
	}
	p.before = checkoutState(t, p.dir)
}

func (p *pausedFix) wantContinued() {
	t := p.setupEnv.t
	t.Helper()
	p.want(reviewApproved)
	if len(p.world.gh.pushes) != 1 || p.rev.calls != 2 {
		t.Fatalf("pushes = %v, reviews = %d", p.world.gh.pushes, p.rev.calls)
	}
}

func (p *pausedFix) wantWithheld(reason escalationReason) {
	t := p.setupEnv.t
	t.Helper()
	p.want(reviewEscalated)
	p.wantCalls(p.step.calls...)
	if len(p.world.gh.pushes) != 0 || p.rev.calls != 1 {
		t.Fatalf("pushes = %v, reviews = %d", p.world.gh.pushes, p.rev.calls)
	}
	if after := checkoutState(t, p.dir); after != p.before {
		t.Fatalf("checkout changed\nbefore %s\nafter %s", p.before, after)
	}
	if p.step.repair && p.checks.repairs != 0 {
		t.Errorf("check repairs = %d", p.checks.repairs)
	}
	if p.loop.escalation != reason {
		t.Errorf("escalation = %q, want %q", p.loop.escalation, reason)
	}
}

func (p *pausedFix) moveLocalBase() {
	t := p.setupEnv.t
	t.Helper()
	gitFixture(t, p.dir, "update-ref", reviewBaseRef, p.otherCommit())
}

func (p *pausedFix) otherCommit() string {
	return gitFixture(p.setupEnv.t, p.dir, "commit-tree", p.base+"^{tree}", "-p", p.base, "-m", "someone else")
}

func (p *pausedFix) whileUnreadable(change func()) {
	reads := 0
	p.world.evidenceHook = func(context.Context) error {
		if reads++; reads == 1 {
			change()
			return errors.New("temporarily unreadable")
		}
		return nil
	}
}

func TestPausedFixRevalidatesItsReviewEvidence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*pausedFix)
		refused bool
		comment bool
	}{
		{"unchanged", func(*pausedFix) {}, false, false},
		{"deleted comment", func(p *pausedFix) { p.world.comments = nil }, true, true},
		{"edited comment", func(p *pausedFix) { p.world.comments[0].Body += "\nedited" }, true, true},
		{"changed checkpoint", func(p *pausedFix) {
			rec, err := p.loop.checkpoint.records.Load(p.loop.checkpoint.pr)
			if err == nil {
				_, err = p.loop.checkpoint.records.Save(rec)
			}
			if err != nil {
				p.setupEnv.t.Error(err)
			}
		}, true, true},
		{"moved local base", (*pausedFix).moveLocalBase, true, false},
		{"moved published base", func(p *pausedFix) { p.publishedBase.Store(p.otherCommit()) }, true, false},
		{"unreadable comment", func(p *pausedFix) { p.whileUnreadable(func() {}) }, false, false},
		{"unreadable then deleted comment", func(p *pausedFix) { p.whileUnreadable(func() { p.world.comments = nil }) }, true, true},
		{"other claim during the comment retry", func(p *pausedFix) { p.whileUnreadable(func() { p.claimed.Store(8) }) }, true, false},
		{"local base moved during the comment retry", func(p *pausedFix) { p.whileUnreadable(p.moveLocalBase) }, true, false},
		{"published base moved during the comment retry", func(p *pausedFix) {
			next := p.otherCommit()
			p.whileUnreadable(func() { p.publishedBase.Store(next) })
		}, true, false},
	} {
		for _, step := range pausedFixSteps() {
			if !step.representative && !slices.Contains([]string{"unchanged", "deleted comment", "moved local base"}, tc.name) {
				continue
			}
			t.Run(tc.name+"/"+step.name, func(t *testing.T) {
				p := newPausedFix(t, step, true)
				p.pauseStep()
				tc.change(p)
				p.use(step.next, step.transport, "")
				if !tc.refused {
					p.wantContinued()
					return
				}
				reason := pauseHeadMoved
				switch {
				case tc.comment:
					reason = fixFailed
				case step.repair:
					reason = headChanged
				}
				p.wantWithheld(reason)
			})
		}
	}
}

func TestPausedFixDoesNotRequireEvidenceThatTheReviewDidNotRecord(t *testing.T) {
	for _, step := range pausedFixSteps() {
		if step.from.Transport == "acp" || step.transport == "acp" {
			continue
		}
		t.Run(step.name, func(t *testing.T) {
			p := newPausedFix(t, step, false)
			p.loop.checkpoint.reads = commentReads{}
			p.pauseStep()
			p.world.comments = nil
			p.moveLocalBase()
			p.publishedBase.Store(p.otherCommit())
			p.use(step.next, step.transport, "")
			p.wantContinued()
		})
	}
}
