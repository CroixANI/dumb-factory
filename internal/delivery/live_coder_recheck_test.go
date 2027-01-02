package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

func acpCoder() config.AgentConfig { return config.AgentConfig{Provider: "agy", Transport: "acp"} }

func (c *liveCoder) pauseCoder(provider string) {
	c.t.Helper()
	permit, ok := c.gate.pauses.TryAcquire(provider, roleImplementation)
	if !ok {
		c.t.Fatalf("%s is not available", provider)
	}
	permit.Done(&runner.QuotaError{Provider: provider, Reason: runner.QuotaReasonUsageLimit, ResetAt: c.clock.Now().Add(time.Hour)})
}

func checkoutChanges() map[string]func(*testing.T, string) {
	return map[string]func(*testing.T, string){
		"other branch": func(t *testing.T, dir string) { gitFixture(t, dir, "checkout", "-q", "-b", "someone/else") },
		"moved HEAD": func(t *testing.T, dir string) {
			gitFixture(t, dir, "commit", "-q", "--allow-empty", "-m", "someone else")
		},
		"pending merge": startMerge,
		"new file":      func(t *testing.T, dir string) { writeFixture(t, dir, "foreign.txt", "keep\n") },
	}
}

func startMerge(t *testing.T, dir string) {
	t.Helper()
	before := gitFixture(t, dir, "status", "--porcelain")
	other := gitFixture(t, dir, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "someone else")
	gitFixture(t, dir, "merge", "-q", "--no-ff", "--no-commit", other)
	if status := gitFixture(t, dir, "status", "--porcelain"); status != before {
		t.Fatalf("the merge changed the tree: %s", status)
	}
}

func checkoutState(t *testing.T, dir string) string {
	t.Helper()
	merge, _ := gitFixtureErr(dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return merge + "\n" + gitFixture(t, dir, "rev-parse", "--symbolic-full-name", "HEAD") + " " + gitFixture(t, dir, "rev-parse", "HEAD") + "\n" +
		gitFixture(t, dir, "status", "--porcelain", "--untracked-files=all")
}

func (l *liveIssue) wantKept(dir, before string) {
	t := l.setupEnv.t
	t.Helper()
	if err := l.wm.Cleanup(matrixIssue); !errors.Is(err, git.ErrWorktreeRetained) {
		t.Fatalf("cleanup = %v", err)
	}
	if _, _, err := l.wm.PrepareIssue(context.Background(), matrixIssue); err == nil {
		t.Fatal("the held worktree was prepared again")
	}
	if after := checkoutState(t, dir); after != before {
		t.Fatalf("held checkout changed\nbefore %s\nafter %s", before, after)
	}
}

func TestFreshHeadlessFixVerifiesTheCheckoutAfterAnACPPause(t *testing.T) {
	for name, change := range checkoutChanges() {
		t.Run(name, func(t *testing.T) {
			f := newLiveFix(t, acpCoder())
			f.pauseCoder("antigravity")
			f.review()
			f.asleep()
			change(t, f.dir)
			before := checkoutState(t, f.dir)
			f.use("claude", "", "")
			f.want(reviewEscalated)
			f.wantCalls()
			if len(f.world.gh.pushes) != 0 || f.rev.calls != 1 {
				t.Fatalf("pushes = %v, reviews = %d", f.world.gh.pushes, f.rev.calls)
			}
			if last := f.world.posts[len(f.world.posts)-1]; !strings.Contains(last, string(coderHandoffRefused)) {
				t.Errorf("handoff comment = %q", last)
			}
			f.wantKept(f.dir, before)
		})
	}
}

func TestInterruptedHeadlessFixVerifiesItsRetainedEdits(t *testing.T) {
	for _, name := range []string{"other branch", "moved HEAD", "pending merge"} {
		t.Run(name, func(t *testing.T) {
			f := newLiveFix(t, config.AgentConfig{Provider: "claude"})
			f.plan("claude", liveEditQuota)
			f.review()
			f.asleep()
			checkoutChanges()[name](t, f.dir)
			before := checkoutState(t, f.dir)
			f.use("codex", "", "")
			f.want(reviewEscalated)
			f.wantCalls("claude")
			if len(f.world.gh.pushes) != 0 || !strings.Contains(before, "claude.txt") {
				t.Fatalf("pushes = %v, checkout = %s", f.world.gh.pushes, before)
			}
			f.wantKept(f.dir, before)
		})
	}
}

func TestFirstHeadlessImplementationVerifiesTheBaseAfterAnACPPause(t *testing.T) {
	for name, change := range checkoutChanges() {
		t.Run(name, func(t *testing.T) {
			l := newLiveIssue(t, acpCoder())
			l.pauseCoder("antigravity")
			l.start()
			l.asleep()
			dir := l.wm.WorktreePath(matrixIssue)
			change(t, dir)
			before := checkoutState(t, dir)
			l.use("claude", "", "")
			l.finish(ResultHeld)
			l.wantCalls()
			if l.created() != "" {
				t.Fatal("published work from a changed base")
			}
			l.wantKept(dir, before)
		})
	}
}

func TestACPImplementationQuotaKeepsTheStep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		next    string
		trailer string
	}{
		{"recovered provider", "", "Antigravity"},
		{"headless coder", "claude", "Claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLiveIssue(t, acpCoder())
			l.plan("agy", liveQuota)
			l.start()
			l.asleep()
			if dir := l.wm.WorktreePath(matrixIssue); !testcmd.Exists(dir) {
				t.Fatal("the worktree is gone during the wait")
			}
			if tc.next == "" {
				l.clock.advance(l.clock.Now().Add(2 * time.Hour))
				l.finish(ResultCanceled)
				l.wantCalls("agy", "agy")
			} else {
				l.use(tc.next, "", "")
				l.finish(ResultCanceled)
				l.wantCalls("agy", tc.next)
			}
			head := l.published()
			if message := gitFixture(t, l.repo, "log", "-1", "--format=%B", head); !strings.Contains(message, "Co-Authored-By: "+tc.trailer) {
				t.Errorf("commit = %s", message)
			}
			if n := gitFixture(t, l.repo, "rev-list", "--count", "origin/main.."+head); n != "1" || l.revalidated != 1 {
				t.Errorf("commits = %s, revalidations = %d", n, l.revalidated)
			}
		})
	}
}

func TestACPImplementationQuotaRefusesAChangedCheckout(t *testing.T) {
	for name, change := range checkoutChanges() {
		for _, next := range []string{"claude", ""} {
			t.Run(name+"/"+next, func(t *testing.T) {
				l := newLiveIssue(t, acpCoder())
				l.plan("agy", liveQuota)
				l.start()
				l.asleep()
				dir := l.wm.WorktreePath(matrixIssue)
				change(t, dir)
				before := checkoutState(t, dir)
				if next == "" {
					l.clock.advance(l.clock.Now().Add(2 * time.Hour))
				} else {
					l.use(next, "", "")
				}
				l.finish(ResultHeld)
				l.wantCalls("agy")
				l.wantKept(dir, before)
			})
		}
	}
}

func ownPRClaim(context.Context, int) error {
	return fmt.Errorf("%w: issue #%d is claimed by %s", errImplementationStale, matrixIssue, testPRURL)
}

func newLiveFixChecks(t *testing.T, coder config.AgentConfig, claimed *atomic.Int64) *liveFix {
	t.Helper()
	f := newLiveFix(t, coder)
	c := &checkEnv{setupEnv: f.setupEnv}
	c.checks(c.check("first", "fail-once"))
	claimed.Store(matrixIssue)
	f.w.revalidate = ownPRClaim
	f.w.claim = func(_ context.Context, repo string, number int, head string) (github.PRIssueClaim, error) {
		return github.PRIssueClaim{Repo: repo, PRNumber: number, PRURL: testPRURL, HeadRef: f.loop.branch, HeadSHA: head, IssueNumber: int(claimed.Load())}, nil
	}
	production := f.w.newReviewLoop(f.loop.issue, testTask("fix"), f.dir, f.loop.branch, testPRURL, f.loop.logger)
	f.loop.newChecks, f.loop.verifyClaim = production.newChecks, production.verifyClaim
	if f.loop.newChecks == nil || f.loop.verifyClaim == nil {
		t.Fatal("the review loop has no host checks or claim check")
	}
	return f
}

func TestReviewCheckRepairRevalidatesItsPublishedPR(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*liveFix, *atomic.Int64, *atomic.Value)
		want   reviewOutcome
	}{
		{"unchanged", func(*liveFix, *atomic.Int64, *atomic.Value) {}, reviewApproved},
		{"closed", func(_ *liveFix, _ *atomic.Int64, pr *atomic.Value) {
			pr.Store(func(s *github.PRSnapshot) { s.State = "CLOSED" })
		}, reviewClosed},
		{"held", func(_ *liveFix, _ *atomic.Int64, pr *atomic.Value) {
			pr.Store(func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} })
		}, reviewEscalated},
		{"moved head", func(_ *liveFix, _ *atomic.Int64, pr *atomic.Value) {
			pr.Store(func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(5) })
		}, reviewEscalated},
		{"other claim", func(_ *liveFix, claimed *atomic.Int64, _ *atomic.Value) { claimed.Store(8) }, reviewEscalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var claimed atomic.Int64
			var pr atomic.Value
			pr.Store(func(*github.PRSnapshot) {})
			f := newLiveFixChecks(t, config.AgentConfig{Provider: "claude"}, &claimed)
			read := f.loop.snapshot
			f.loop.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				s, err := read(ctx, repo, url)
				pr.Load().(func(*github.PRSnapshot))(&s)
				return s, err
			}
			f.plan("claude", liveEdit, liveQuota)
			f.review()
			f.asleep()
			tc.change(f, &claimed, &pr)
			f.use("codex", "", "")
			f.want(tc.want)
			if tc.want == reviewApproved {
				f.wantCalls("claude", "claude", "codex")
				if len(f.world.gh.pushes) != 1 {
					t.Fatalf("pushes = %v", f.world.gh.pushes)
				}
				return
			}
			f.wantCalls("claude", "claude")
			if len(f.world.gh.pushes) != 0 {
				t.Fatalf("pushes = %v", f.world.gh.pushes)
			}
		})
	}
}

func TestAdmittedResumeCheckRepairUsesItsAuthorization(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			r := newResumeFixChecks(t, "fail-once")
			k := r.ckEnv
			cfg := k.f.step.Config
			cfg.Coder = config.AgentConfig{Provider: "claude"}
			l := newLiveCoder(t, cfg)
			w := &issueWorker{cfg: cfg, repoRoot: k.f.clone, wm: k.f.wm, gate: l.gate, logger: discardLogger(), revalidate: ownPRClaim}
			k.f.step = w.resumeStep(discardLogger())
			authorize, revoked := k.f.in.Authorize, atomic.Bool{}
			k.f.in.Authorize = func(ctx context.Context) (ResumeDecision, error) {
				d, err := authorize(ctx)
				if revoked.Load() {
					d.HeadSHA = publishedSHA(5)
				}
				return d, err
			}
			l.plan("claude", liveEdit, liveQuota)
			done := make(chan ResumeStepResult, 1)
			go func() { done <- k.f.run(context.Background()) }()
			l.asleep()
			revoked.Store(refused)
			l.use("codex", "", "")
			res := <-done
			k.f.assertNothingPublished()
			if refused {
				wantOutcome(t, res, ResumeStepRefused, ResumeStepDrift)
				l.wantCalls("claude", "claude")
				return
			}
			wantOutcome(t, res, ResumeStepDone, "")
			l.wantCalls("claude", "claude", "codex")
			r.wantSaved(res)
		})
	}
}

func TestHeadlessCheckRepairEditsAreHeld(t *testing.T) {
	l := newLiveChecks(t, config.AgentConfig{Provider: "claude"})
	l.plan("claude", liveEdit, liveEditQuota)
	l.start()
	l.asleep()
	dir := l.wm.WorktreePath(matrixIssue)
	before := checkoutState(t, dir)
	l.use("codex", "", "")
	l.finish(ResultHeld)
	l.wantCalls("claude", "claude")
	if l.created() != "" {
		t.Fatal("published before the checks passed")
	}
	l.wantKept(dir, before)
	l.requireLog("stay for inspection")
}

func TestHeadlessCheckRepairRefusalKeepsTheRepairBudget(t *testing.T) {
	f := newLiveFix(t, config.AgentConfig{Provider: "claude"})
	f.cfg.Repository.Checks = []config.Check{(&checkEnv{setupEnv: f.setupEnv}).check("first", "fail")}
	f.plan("claude", liveEditQuota)
	writeFixture(t, f.dir, "claude.txt", "committed\n")
	gitFixture(t, f.dir, "add", "claude.txt")
	gitFixture(t, f.dir, "commit", "-q", "-m", "fix")
	head := f.headLocal()
	checks := f.w.newReviewChecks(discardLogger(), f.loop.issue, "fix", f.dir, f.loop.branch, nil, 1)
	checks.recheckPublished = func(context.Context) error { return nil }
	done := make(chan error, 1)
	go func() {
		_, err := checks.checkHead(f.ctx, head, "")
		done <- err
	}()
	f.asleep()
	f.use("codex", "", "")
	if err := <-done; !errors.Is(err, errCoderHandoff) || checks.repairs != 0 {
		t.Fatalf("check repair = %v, repairs %d", err, checks.repairs)
	}
	f.wantCalls("claude")
}

type liveCI struct {
	*ciCheckFixture
	*liveCoder
	dir         string
	quarantined []error
	done        chan readypr.Outcome
	pr          atomic.Value
	current     atomic.Value
}

func newLiveCI(t *testing.T, checks ...[2]string) *liveCI {
	t.Helper()
	e := newCICheckFixture(t, checks...)
	e.step.Config.Coder = config.AgentConfig{Provider: "claude"}
	return newLiveCIOn(t, e, newLiveCoder(t, e.step.Config))
}

func newLiveCIOn(t *testing.T, e *ciCheckFixture, l *liveCoder) *liveCI {
	t.Helper()
	cfg := e.step.Config
	c := &liveCI{ciCheckFixture: e, liveCoder: l, dir: e.wm.NamedWorktreePath("repair-pr-116"), done: make(chan readypr.Outcome, 1)}
	repair := newPublishedRepair(cfg, "o", "r", e.clone, t.TempDir(), 2, e.wm, discardLogger(), c.gate, nil)
	repair.issue, repair.reviewEnabled = e.worker.issue, false
	e.worker.publishedRepair = repair
	c.pr.Store(func(*github.PRSnapshot) {})
	c.current.Store(e.failedRuns)
	e.runs = func() string { return c.current.Load().(string) }
	e.pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := e.snapshot
		c.pr.Load().(func(*github.PRSnapshot))(&s)
		return s, nil
	}
	return c
}

func (c *liveCI) start() { c.startWith(context.Background()) }

func (c *liveCI) startWith(ctx context.Context) {
	ctx = readypr.WithHandoff(ctx, &readypr.Handoff{Quarantine: func(err error) { c.quarantined = append(c.quarantined, err) }})
	c.pending.repair = c.worker.run
	go func() { c.done <- c.pending.Repair(ctx, 2, c.request()) }()
}

func (c *liveCI) want(want readypr.Outcome, attempts int, reason escalationReason) {
	t := c.t
	t.Helper()
	select {
	case got := <-c.done:
		if got != want {
			t.Fatalf("outcome = %q, want %q", got, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the CI repair did not finish")
	}
	if b := c.budget(c.path); b.Attempts != attempts || b.Handoff != reason {
		t.Fatalf("CI state = %+v, want %d attempts and handoff %q", b, attempts, reason)
	}
}

func (c *liveCI) wantQuarantined(before string) {
	t := c.t
	t.Helper()
	if len(c.quarantined) != 1 || !errors.Is(c.quarantined[0], git.ErrWorktreeRetained) {
		t.Fatalf("quarantined = %v", c.quarantined)
	}
	if _, err := c.wm.PrepareVerifiedBranch(context.Background(), "repair-pr-116", rsBranch, c.head); err == nil {
		t.Fatal("the held worktree was prepared again")
	}
	if err := c.wm.Close(); err == nil || !strings.Contains(err.Error(), c.dir) {
		t.Fatalf("close = %v, want the held path", err)
	}
	if after := checkoutState(t, c.dir); after != before {
		t.Fatalf("held checkout changed\nbefore %s\nafter %s", before, after)
	}
	if c.remoteHead() != c.head {
		t.Fatal("the held work was pushed")
	}
}

func TestInterruptedCIRepairContinuesInItsReservation(t *testing.T) {
	for _, next := range []string{"codex", ""} {
		t.Run("next="+next, func(t *testing.T) {
			c := newLiveCI(t)
			spent := ciBudget{PR: rsPR, Head: c.head, Run: 7, Attempt: 2, Attempts: maxCIAttempts - 1}
			if err := spent.save(c.path); err != nil {
				t.Fatal(err)
			}
			c.plan("claude", liveEditQuota)
			c.start()
			c.asleep()
			if b := c.budget(c.path); b.Attempts != maxCIAttempts {
				t.Fatalf("reserved CI state = %+v", b)
			}
			want := next
			if next == "" {
				want = "claude"
				c.clock.advance(c.gate.pauses.Status("claude").NextAttempt.Add(time.Second))
			} else {
				c.use(next, "", "")
			}
			c.want("", maxCIAttempts, "")
			c.wantCalls("claude", want)
			files := gitFixture(t, c.clone, "show", "--name-only", "--format=%P", c.remoteHead())
			if !strings.HasPrefix(files, c.head) || !strings.Contains(files, "claude.txt") || !strings.Contains(files, want+".txt") {
				t.Errorf("pushed fix = %s", files)
			}
			if prompt := testcmd.Read(filepath.Join(c.bin, want+".prompt")); !strings.Contains(prompt, "A previous run of this CI repair was interrupted") || !strings.Contains(prompt, `"??" "claude.txt"`) {
				t.Errorf("continuation prompt = %s", prompt)
			}
		})
	}
}

func TestInterruptedCIRepairStopsWhenItIsObsolete(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*liveCI)
		want   readypr.Outcome
	}{
		{"other run", func(c *liveCI) {
			c.current.Store(strings.ReplaceAll(c.failedRuns, `"failure"`, `"success"`))
		}, ""},
		{"conflict", func(c *liveCI) {
			c.pr.Store(func(s *github.PRSnapshot) { s.Mergeable = "CONFLICTING" })
		}, ""},
		{"hold", func(c *liveCI) {
			c.pr.Store(func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} })
		}, ""},
		{"closed", func(c *liveCI) { c.pr.Store(func(s *github.PRSnapshot) { s.State = "CLOSED" }) }, readypr.Closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLiveCI(t)
			c.plan("claude", liveQuota)
			c.start()
			c.asleep()
			tc.change(c)
			c.use("codex", "", "")
			c.want(tc.want, 0, "")
			c.wantCalls("claude")
			c.assertGone(c.dir)
			if c.remoteHead() != c.head || len(c.quarantined) != 0 {
				t.Fatalf("remote = %s, quarantined = %v", c.remoteHead(), c.quarantined)
			}
		})
	}
}

func TestInterruptedCIRepairKeepsUncertainWork(t *testing.T) {
	changes := checkoutChanges()
	for name, change := range map[string]func(*testing.T, *liveCI){
		"other branch":  func(t *testing.T, c *liveCI) { changes["other branch"](t, c.dir) },
		"moved HEAD":    func(t *testing.T, c *liveCI) { changes["moved HEAD"](t, c.dir) },
		"pending merge": func(t *testing.T, c *liveCI) { changes["pending merge"](t, c.dir) },
		"edits of an obsolete repair": func(_ *testing.T, c *liveCI) {
			c.current.Store(strings.ReplaceAll(c.failedRuns, `"failure"`, `"success"`))
		},
	} {
		for _, action := range []string{liveQuota, liveEditQuota} {
			if name == "edits of an obsolete repair" && action == liveQuota {
				continue
			}
			t.Run(name+"/"+action, func(t *testing.T) {
				recordReadyReportWrites(t)
				c := newLiveCI(t)
				c.plan("claude", action)
				c.start()
				c.asleep()
				change(t, c)
				before := checkoutState(t, c.dir)
				c.use("codex", "", "")
				c.want(readypr.Escalated, 0, ciUnsafe)
				c.wantCalls("claude")
				c.wantQuarantined(before)
			})
		}
	}
}

func TestReadyCheckRepairRevalidatesItsPublishedPR(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*github.PRSnapshot)
		want   readypr.Outcome
		reason escalationReason
	}{
		{"unchanged", func(*github.PRSnapshot) {}, "", ""},
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, readypr.Closed, ""},
		{"held", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }, readypr.Escalated, ciUnsafe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recordReadyReportWrites(t)
			c := newLiveCI(t, [2]string{"test", "fail-once"})
			c.plan("claude", liveEdit, liveQuota)
			c.start()
			c.asleep()
			c.pr.Store(tc.change)
			c.use("codex", "", "")
			c.want(tc.want, 1, tc.reason)
			if tc.want == "" {
				c.wantCalls("claude", "claude", "codex")
				if n := gitFixture(t, c.clone, "rev-list", "--count", c.head+".."+c.remoteHead()); n != "2" {
					t.Errorf("pushed commits = %s, want the CI fix and its repair", n)
				}
				return
			}
			c.wantCalls("claude", "claude")
			if c.remoteHead() != c.head {
				t.Error("the CI fix was pushed")
			}
		})
	}
}

func TestReadyCheckRepairEditsAreHeld(t *testing.T) {
	recordReadyReportWrites(t)
	c := newLiveCI(t, [2]string{"test", "fail-once"})
	c.plan("claude", liveEdit, liveEditQuota)
	c.start()
	c.asleep()
	before := checkoutState(t, c.dir)
	c.use("codex", "", "")
	c.want(readypr.Escalated, 1, ciUnsafe)
	c.wantCalls("claude", "claude")
	c.wantQuarantined(before)
}

func TestLabelledAssignmentKeepsItsCoderInAReadyRepair(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude", Transport: "headless", Model: "sonnet", Effort: "medium"})
	l.cfg.CoderLabelPairs = []config.CoderPair{{Model: "sonnet", Effort: "medium"}, {Model: "opus", Effort: "high"}}
	updates := newFakeUpdates(t)
	updates.strict = false
	l.w.updates = updates.updater()
	repair := newPublishedRepair(l.cfg, "o", "r", l.repo, t.TempDir(), 1, l.wm, discardLogger(), l.gate, nil)
	repair.issue = func(context.Context, int) (*github.Issue, error) { return l.issue(), nil }
	var agents []config.AgentConfig
	build := repair.newRepairer
	repair.newRepairer = func(dir, branch, url, subject string, task taskPrompts, logger *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, task, logger)
		turn := r.coderTurn
		r.coderTurn = func(ctx context.Context) *agentTurn {
			got := turn(ctx)
			agents = append(agents, got.agent)
			return got
		}
		return r
	}
	var failedRuns string
	path := filepath.Join(t.TempDir(), "ci.json")
	slotWorker := readyRepairWorker{publishedRepair: repair, worktrees: l.wm,
		client: github.NewClient(func(_ context.Context, args ...string) (string, error) {
			call := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(call, "api repos/o/r/actions/runs?"):
				return failedRuns, nil
			case strings.Contains(call, "/attempts/2/jobs?"):
				return ciFailedJobs, nil
			}
			return "test failed", nil
		}),
		ciPath: func(string, int) (string, error) { return path, nil },
		claim: func(_ context.Context, repo string, number int, head string) (github.PRIssueClaim, error) {
			return github.PRIssueClaim{Repo: repo, PRNumber: number, PRURL: testPRURL, HeadRef: strings.TrimSpace(l.read(l.events + ".branch")), HeadSHA: head, IssueNumber: matrixIssue}, nil
		},
		authorize: func(context.Context, github.Issue) error { return nil },
	}
	l.w.repairReady = slotWorker.run
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	handoff := &readypr.Handoff{
		Accept:     func(readypr.Identity) bool { return true },
		Quarantine: func(err error) { t.Errorf("quarantine: %v", err) },
	}
	issue := *l.issue()
	issue.Labels = issueWithLabels(1, "model:opus", "effort:high").Labels
	if got := l.w.run(readypr.WithHandoff(ctx, handoff), 1, issue); got != ResultTransferred {
		t.Fatalf("result = %v\n%s", got, logText(l.logs))
	}
	l.wantCalls("claude")
	l.use("codex", "", "gpt")

	pending := handoff.Monitor.(*PendingReadyPR)
	branch := strings.TrimSpace(l.read(l.events + ".branch"))
	head := gitFixture(t, l.remote, "rev-parse", "refs/heads/"+branch)
	failedRuns = strings.NewReplacer(publishedSHA(0), head, "feat/issue-7-x", branch).Replace(observedRunsJSON)
	pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := snap("MERGEABLE", "OPEN", gitFixture(t, l.remote, "rev-parse", "refs/heads/"+branch))
		s.HeadRefName = branch
		return s, nil
	}
	if got := pending.Repair(ctx, 1, readypr.Repair{Head: head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}}); got != "" {
		t.Fatalf("Ready repair = %q", got)
	}
	l.wantCalls("claude", "claude")
	if len(agents) == 0 {
		t.Fatal("the Ready repair selected no coder")
	}
	for _, agent := range agents {
		got := []string{agent.Provider, agent.Binary, agent.Transport, agent.Model, agent.Effort}
		if want := []string{"claude", "claude", "headless", "opus", "high"}; !slices.Equal(got, want) {
			t.Errorf("Ready repair coder = %q, want %q", got, want)
		}
	}
	if fixed := gitFixture(t, l.remote, "rev-parse", "refs/heads/"+branch); fixed == head {
		t.Error("the Ready repair published no fix")
	}
}
