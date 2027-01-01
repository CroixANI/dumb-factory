package delivery

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/testcmd"
)

func onCoderStart(logger *slog.Logger, number int, run func()) *slog.Logger {
	starts := 0
	return slog.New(loggedHook{Handler: logger.Handler(), message: "starting coder subprocess", run: func() {
		if starts++; starts == number {
			run()
		}
	}})
}

func TestInlineCIRepairVerifiesItsClaimOnEveryEntry(t *testing.T) {
	contended := &github.ClaimContendedError{Issue: 7, Numbers: []int{9, 12}}
	temporary := errors.New("temporarily unreadable")
	for _, tc := range []struct {
		name     string
		lost     error
		switched bool
	}{
		{"competing PR before the first entry", contended, false},
		{"closed issue before the first entry", github.ErrUnverifiedClaim, false},
		{"competing PR at the switch", contended, true},
		{"closed issue at the switch", github.ErrUnverifiedClaim, true},
		{"unreadable claim at the switch", temporary, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRepairEnv(publishedSHA(0))
			l := newLiveCoder(t, &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude"}})
			r := ciTestRepairer(e).resumeAfterPause(l.gate, nil)
			var claim error
			reads, launches, drafts := 0, 0, 0
			r.verifyClaim = func(context.Context, github.PRSnapshot) error { reads++; return claim }
			if !tc.switched {
				claim = tc.lost
			}
			var providers []string
			r.newCICoder = func(attempt int) runner.Coder {
				return gatedCoder{gate: l.gate, provider: "claude", role: roleConflict, inner: turnCoder(func(ctx context.Context, prompt, dir string) (*runner.CoderResult, error) {
					if launches++; launches == 1 && tc.switched {
						claim = tc.lost
						l.use("codex", "", "")
					}
					if err := agentTurnFrom(ctx).verifyLaunch(); err != nil {
						return nil, err
					}
					providers = append(providers, agentTurnFrom(ctx).agent.Provider)
					return r.newCoder(attempt).Run(ctx, prompt, dir)
				})}
			}
			path := filepath.Join(t.TempDir(), "ci.json")
			pass := func() (conflictAction, error) {
				draft := func(context.Context, string, string) error { drafts++; e.draft = true; return nil }
				return r.runCI(context.Background(), snap("MERGEABLE", "OPEN", e.head), &github.CIFailure{RunID: 7, Attempt: 1, Evidence: "TestBroken"}, path, true, draft,
					func() *reviewLoop { return nil }, nil)
			}
			for n := 1; n <= 2; n++ {
				if action, err := pass(); action != (conflictAction{}) || !errors.Is(err, tc.lost) {
					t.Fatalf("pass %d = %+v, %v", n, action, err)
				}
				if len(providers) != 0 || drafts != 0 || len(e.pushes) != 0 || reads < n {
					t.Fatalf("pass %d: providers = %v, drafts = %d, pushes = %v, claim reads = %d", n, providers, drafts, e.pushes, reads)
				}
				if b, err := loadCI(path, testPRURL); err != nil || b.Attempts != 0 {
					t.Fatalf("pass %d: CI state = %+v, %v", n, b, err)
				}
			}
			claim = nil
			if action, err := pass(); err != nil || action.head != publishedSHA(1) {
				t.Fatalf("confirmed claim = %+v, %v", action, err)
			}
			if b, err := loadCI(path, testPRURL); err != nil || b.Attempts != 1 || drafts != 1 || len(e.pushes) != 1 {
				t.Fatalf("CI state = %+v, %v, drafts = %d, pushes = %v", b, err, drafts, e.pushes)
			}
		})
	}
}

func TestIdleCIRepairVerifiesItsClaimAfterASwitch(t *testing.T) {
	c := newLiveCI(t)
	build := c.worker.newRepairer
	p, path := useIdleCI(t, c.ciCheckFixture, rsBranch)
	p.newRepairer = func(dir, branch, url, subject string, task taskPrompts, logger *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, task, logger)
		r.snapshot = c.pending.observer.snapshot
		return r
	}
	drafts, reads, lost := 0, 0, false
	p.reviewEnabled, p.draft = true, func(context.Context, string, string) error { drafts++; return nil }
	p.claimCheck = func(issue *github.Issue) claimCheck {
		return func(context.Context, github.PRSnapshot) error {
			reads++
			if lost {
				return &github.ClaimContendedError{Issue: issue.Number, Numbers: []int{116, 117}}
			}
			return nil
		}
	}
	p.logger = onCoderStart(discardLogger(), 1, func() {
		lost = true
		c.use("codex", "", "")
	})
	for n := 2; n <= 3; n++ {
		if action, err := p.repair(context.Background(), c.snapshot, &prRepairState{}); action != (conflictAction{}) || !errors.Is(err, github.ErrUnverifiedClaim) {
			t.Fatalf("idle repair = %+v, %v", action, err)
		}
		c.wantCalls()
		if b := c.budget(path); b.Attempts != 0 || b.Handoff != "" || reads != n || drafts != 0 || c.remoteHead() != c.head {
			t.Fatalf("CI state = %+v, claim reads = %d, drafts = %d, remote = %s", b, reads, drafts, c.remoteHead())
		}
	}
}

func TestReadyCIRepairReadsItsClaimOncePerSnapshot(t *testing.T) {
	c := newLiveCI(t)
	var snapshots, claims, lost atomic.Int64
	read := c.pending.observer.snapshot
	c.pending.observer.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		snapshots.Add(1)
		return read(ctx, repo, url)
	}
	c.worker.claim = func(_ context.Context, repo string, number int, head string) (github.PRIssueClaim, error) {
		claims.Add(1)
		if lost.Load() != 0 {
			return github.PRIssueClaim{}, &github.ClaimContendedError{Issue: 97, Numbers: []int{number, 117}}
		}
		return github.PRIssueClaim{Repo: repo, PRNumber: number, PRURL: rsPR, HeadRef: rsBranch, HeadSHA: head, IssueNumber: 97}, nil
	}
	c.worker.logger = onCoderStart(discardLogger(), 1, func() {
		lost.Store(1)
		c.use("codex", "", "")
	})
	c.start()
	c.want("", 0, "")
	c.wantCalls()
	if c.remoteHead() != c.head || claims.Load() != snapshots.Load() {
		t.Fatalf("remote = %s, claim reads = %d, snapshots = %d", c.remoteHead(), claims.Load(), snapshots.Load())
	}
}

type mergeability struct {
	value atomic.Value
	reads atomic.Int64
}

func (c *liveCI) watchMergeability() *mergeability {
	m := &mergeability{}
	m.value.Store("MERGEABLE")
	c.pr.Store(func(s *github.PRSnapshot) {
		s.Mergeable = m.value.Load().(string)
		m.reads.Add(1)
	})
	build := c.worker.newRepairer
	c.worker.newRepairer = func(dir, branch, url, subject string, task taskPrompts, logger *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, task, logger)
		r.retryDelay = time.Millisecond
		return r
	}
	return m
}

func (m *mergeability) set(value string) int64 {
	m.value.Store(value)
	return m.reads.Load()
}

func (c *liveCI) wantUnknownWait(m *mergeability, from int64, calls ...string) {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for m.reads.Load() < from+4 {
		select {
		case got := <-c.done:
			c.t.Fatalf("the repair ended with %q during unknown mergeability", got)
		default:
		}
		if time.Now().After(deadline) {
			c.t.Fatal("unknown mergeability was not read again")
		}
		time.Sleep(time.Millisecond)
	}
	c.wantCalls(calls...)
}

func TestInterruptedCIRepairWaitsForKnownMergeability(t *testing.T) {
	success := func(c *liveCI) { c.current.Store(strings.ReplaceAll(c.failedRuns, `"failure"`, `"success"`)) }
	for _, tc := range []struct {
		name     string
		settle   func(*liveCI, *mergeability, *shutdown.Controller)
		want     readypr.Outcome
		attempts int
		calls    []string
	}{
		{"mergeable", func(_ *liveCI, m *mergeability, _ *shutdown.Controller) { m.set("MERGEABLE") }, "", 1, []string{"claude", "codex"}},
		{"conflicting", func(_ *liveCI, m *mergeability, _ *shutdown.Controller) { m.set("CONFLICTING") }, "", 0, []string{"claude"}},
		{"other failed run", func(c *liveCI, m *mergeability, _ *shutdown.Controller) { success(c); m.set("MERGEABLE") }, "", 0, []string{"claude"}},
		{"stopped", func(_ *liveCI, _ *mergeability, s *shutdown.Controller) { s.Stop() }, readypr.Canceled, 0, []string{"claude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLiveCI(t)
			m := c.watchMergeability()
			c.plan("claude", liveQuota)
			controller := shutdown.New(context.Background())
			c.startWith(controller.Execution())
			c.asleep()
			from := m.set("UNKNOWN")
			c.use("codex", "", "")
			c.wantUnknownWait(m, from, "claude")
			tc.settle(c, m, controller)
			c.want(tc.want, tc.attempts, "")
			c.wantCalls(tc.calls...)
			if pushed := c.remoteHead() != c.head; pushed != (tc.attempts == 1) {
				t.Errorf("remote = %s, start = %s", c.remoteHead(), c.head)
			}
		})
	}
}

func TestCheckRepairOfACIFixYieldsToAConflict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		before   bool
		settled  string
		obsolete bool
		pushed   bool
	}{
		{"conflict before the start", true, "CONFLICTING", false, false},
		{"conflict after a quota", false, "CONFLICTING", false, false},
		{"unknown, then conflict", false, "UNKNOWN CONFLICTING", false, false},
		{"unknown, then another failed run", false, "UNKNOWN MERGEABLE", true, false},
		{"unknown, then mergeable", false, "UNKNOWN MERGEABLE", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := recordReadyReportWrites(t)
			c := newLiveCI(t, [2]string{"test", "fail-once"})
			m := c.watchMergeability()
			drafts := 0
			c.worker.draft = func(context.Context, string, string) error { drafts++; return nil }
			c.worker.reviewEnabled = !tc.pushed
			calls := []string{"claude"}
			if tc.before {
				c.worker.logger = onCoderStart(discardLogger(), 2, func() {
					m.set(tc.settled)
					c.use("codex", "", "")
				})
				c.start()
			} else {
				calls = append(calls, "claude")
				c.plan("claude", liveEdit, liveQuota)
				c.start()
				c.asleep()
				first, last, waits := strings.Cut(tc.settled, " ")
				from := m.set(first)
				c.use("codex", "", "")
				if waits {
					c.wantUnknownWait(m, from, calls...)
					if tc.obsolete {
						c.current.Store(strings.ReplaceAll(c.failedRuns, `"run_attempt": 2`, `"run_attempt": 3`))
					}
					m.set(last)
				}
			}
			if tc.pushed {
				c.want("", 1, "")
				c.wantCalls(append(calls, "codex")...)
				heads := c.checkedHeads()
				if len(heads) != 2 || c.remoteHead() != heads[1] {
					t.Fatalf("checked heads = %v, remote = %s", heads, c.remoteHead())
				}
				return
			}
			c.want(readypr.Escalated, 0, "")
			c.wantCalls(calls...)
			heads := c.checkedHeads()
			if len(heads) != 1 || c.remoteHead() != c.head || c.preserved() != heads[0] || drafts != 0 || len(c.quarantined) != 0 {
				t.Fatalf("checked heads = %v, remote = %s, preserved = %q, drafts = %d, quarantined = %v", heads, c.remoteHead(), c.preserved(), drafts, c.quarantined)
			}
			if testcmd.Exists(writes) {
				t.Fatalf("report writes = %q, want none", testcmd.Read(writes))
			}
		})
	}
}

func TestInterruptedCIRepairReportsEditsMadeDuringTheGitHubWait(t *testing.T) {
	for action, paths := range map[string][]string{liveQuota: {"foreign.txt"}, liveEditQuota: {"claude.txt", "foreign.txt"}} {
		t.Run(action, func(t *testing.T) {
			c := newLiveCI(t)
			m := c.watchMergeability()
			spent := ciBudget{PR: rsPR, Head: c.head, Run: 7, Attempt: 2, Attempts: maxCIAttempts - 1}
			if err := spent.save(c.path); err != nil {
				t.Fatal(err)
			}
			c.plan("claude", action)
			c.start()
			c.asleep()
			from := m.set("UNKNOWN")
			c.use("codex", "", "")
			c.wantUnknownWait(m, from, "claude")
			checkoutChanges()["new file"](t, c.dir)
			m.set("MERGEABLE")
			c.want("", maxCIAttempts, "")
			c.wantCalls("claude", "codex")
			prompt := testcmd.Read(filepath.Join(c.bin, "codex.prompt"))
			if strings.Contains(prompt, "The snapshot lists no changed paths.") || strings.Count(prompt, "### Verified Git state") != 1 {
				t.Errorf("continuation prompt has an outdated snapshot:\n%s", prompt)
			}
			files := gitFixture(t, c.clone, "show", "--name-only", "--format=%P", c.remoteHead())
			if !strings.HasPrefix(files, c.head) {
				t.Errorf("pushed fix = %s, want one commit on %s", files, c.head)
			}
			for _, path := range paths {
				if !strings.Contains(prompt, `"??" "`+path+`"`) || !strings.Contains(files, path) {
					t.Errorf("%s is missing from the continuation prompt or the pushed fix\n%s\n%s", path, prompt, files)
				}
			}
		})
	}
}

func TestInterruptedCIRepairKeepsUnsafeChangesMadeDuringTheGitHubWait(t *testing.T) {
	changes := checkoutChanges()
	for _, name := range []string{"other branch", "moved HEAD", "pending merge"} {
		t.Run(name, func(t *testing.T) {
			recordReadyReportWrites(t)
			c := newLiveCI(t)
			m := c.watchMergeability()
			c.plan("claude", liveQuota)
			c.start()
			c.asleep()
			from := m.set("UNKNOWN")
			c.use("codex", "", "")
			c.wantUnknownWait(m, from, "claude")
			changes[name](t, c.dir)
			before := checkoutState(t, c.dir)
			m.set("MERGEABLE")
			c.want(readypr.Escalated, 0, ciUnsafe)
			c.wantCalls("claude")
			c.wantQuarantined(before)
		})
	}
}
