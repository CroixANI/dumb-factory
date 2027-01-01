package delivery

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

func (c *liveCoder) change(role config.AgentRole, effort string) {
	c.t.Helper()
	if _, err := c.live.Switch(role, config.AgentChange{Effort: &effort}); err != nil {
		c.t.Error(err)
	}
}

func (c *liveCoder) awayAndBack() {
	c.t.Helper()
	c.change(config.AgentCoder, "low")
	c.change(config.AgentCoder, "")
}

func TestSwitchingAwayAndBackEndsTheIdleSession(t *testing.T) {
	f := newLiveFix(t, acpCoder())
	branch := f.loop.branch
	verify := func(context.Context) error { return nil }
	f.plan("agy", liveEdit, liveHold)
	turn := f.gate.coderTurn(f.ctx)
	session := f.loop.openSession(f.ctx, turn.agent, branch, f.head)
	if _, err := session.run(turn.enter(f.ctx), stepCheckRepair, matrixIssue, f.dir, branch, f.head, "repair", verify); err != nil {
		t.Fatal(err)
	}
	first := session.head
	done := make(chan error, 1)
	go func() {
		_, err := session.run(turn.enter(f.ctx), stepFix, matrixIssue, f.dir, branch, first, "fix", verify)
		done <- err
	}()
	waitFor(t, "the fix to run", func() bool { return testcmd.Exists(filepath.Join(f.liveCoder.bin, "holding")) })
	f.awayAndBack()
	testcmd.Write(filepath.Join(f.liveCoder.bin, "release"), "")
	if err := <-done; err != nil {
		t.Fatalf("the started call did not keep its coder: %v", err)
	}
	f.wantCalls("agy")
	if message := gitFixture(t, f.dir, "log", "-1", "--format=%P%n%B"); !strings.HasPrefix(message, first) || !strings.Contains(message, "Co-Authored-By: Antigravity") {
		t.Errorf("commit = %s", message)
	}
	waitFor(t, "the idle session to close", func() bool { return testcmd.Exists(filepath.Join(f.liveCoder.bin, "closed")) })
	next, err := selectSession(f.ctx, session, f.gate.coderTurn(f.ctx), f.loop.openSession, branch, session.head)
	if err != nil || next == session || next.agent != session.agent || next.head != session.head {
		t.Fatalf("next session = %+v, %v", next, err)
	}
}

func TestReviewFixStartsAFreshSessionOnlyForAChangedCoder(t *testing.T) {
	reviewer := func(c *liveCoder) { c.change(config.AgentReviewer, "low") }
	same := func(c *liveCoder) { c.change(config.AgentCoder, "") }
	for _, tc := range []struct {
		name   string
		change func(*liveCoder)
		launch bool
		pinned bool
		fresh  bool
	}{
		{"away and back while idle", (*liveCoder).awayAndBack, false, false, true},
		{"away and back during authorization", (*liveCoder).awayAndBack, true, false, true},
		{"reviewer while idle", reviewer, false, false, false},
		{"reviewer during authorization", reviewer, true, false, false},
		{"same settings while idle", same, false, false, false},
		{"same settings during authorization", same, true, false, false},
		{"pinned coder while idle", (*liveCoder).awayAndBack, false, true, false},
		{"pinned coder during authorization", (*liveCoder).awayAndBack, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFix(t, acpCoder())
			if tc.pinned {
				agent := f.cfg.Coder.ResolvedCoder()
				f.ctx = withPinnedCoder(f.ctx, &agent)
			}
			turn := f.gate.coderTurn(f.ctx)
			session := f.loop.openSession(f.ctx, turn.agent, f.loop.branch, f.head)
			if _, err := session.run(turn.enter(f.ctx), stepCheckRepair, matrixIssue, f.dir, f.loop.branch, f.head, "repair", func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
			implemented := session.head
			f.loop.session, f.world.gh.initialHead = session, implemented
			authorized := 0
			f.gate.authorize = func(context.Context, github.Issue) error {
				if authorized++; authorized == 1 && tc.launch {
					tc.change(f.liveCoder)
				}
				return nil
			}
			f.rev.onCall = func() {
				if f.rev.calls == 1 && !tc.launch {
					tc.change(f.liveCoder)
				}
			}
			f.review()
			f.want(reviewApproved)
			calls, admissions := []string{"agy"}, 1
			if tc.fresh {
				calls = append(calls, "agy")
				if tc.launch {
					admissions++
				}
			}
			f.wantCalls(calls...)
			if authorized != admissions || f.rev.calls != 2 || len(f.world.gh.pushes) != 1 {
				t.Errorf("admissions = %d, want %d; reviews = %d, pushes = %v", authorized, admissions, f.rev.calls, f.world.gh.pushes)
			}
			show := gitFixture(t, f.dir, "show", "-s", "--format=%P%n%B", "HEAD")
			if !strings.HasPrefix(show, implemented) || !strings.Contains(show, "Co-Authored-By: Antigravity") {
				t.Errorf("fix commit = %s", show)
			}
		})
	}
}

func TestReviewFixPassesItsCurrentEditsAfterASecondSwitch(t *testing.T) {
	const section = "## Resuming after a provider quota pause"
	for _, moved := range []bool{false, true} {
		name := "added edit"
		if moved {
			name = "moved HEAD"
		}
		t.Run(name, func(t *testing.T) {
			f := newLiveFix(t, config.AgentConfig{Provider: "claude"})
			before := ""
			f.loop.newCoder = func(int) runner.Coder {
				return f.w.newReviewFixCoder("fix", onCoderStart(discardLogger(), 2, func() {
					writeFixture(t, f.dir, "late.txt", "late\n")
					if moved {
						checkoutChanges()["moved HEAD"](t, f.dir)
						before = checkoutState(t, f.dir)
					}
					f.use("codex", "", "next")
				}))
			}
			f.plan("claude", liveEditQuota)
			f.review()
			f.asleep()
			f.use("codex", "", "")
			if moved {
				f.want(reviewEscalated)
				f.wantCalls("claude")
				f.wantKept(f.dir, before)
				return
			}
			f.want(reviewApproved)
			f.wantCalls("claude", "codex")
			prompt := testcmd.Read(filepath.Join(f.liveCoder.bin, "codex.prompt"))
			for _, want := range []string{section, `"??" "claude.txt"`, `"??" "late.txt"`} {
				if strings.Count(prompt, want) != 1 {
					t.Errorf("the prompt has %d of %q, want 1:\n%s", strings.Count(prompt, want), want, prompt)
				}
			}
			if f.rev.calls != 2 || len(f.world.gh.pushes) != 1 || len(f.world.posts) != 2 {
				t.Errorf("reviews = %d, pushes = %v, comments = %d", f.rev.calls, f.world.gh.pushes, len(f.world.posts))
			}
			files := gitFixture(t, f.dir, "show", "--name-only", "--format=%P", "HEAD")
			if !strings.HasPrefix(files, f.head) || !strings.Contains(files, "claude.txt") || !strings.Contains(files, "late.txt") {
				t.Errorf("fix commit = %s", files)
			}
		})
	}
}
