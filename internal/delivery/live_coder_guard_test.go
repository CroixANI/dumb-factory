package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
)

type liveResume struct {
	*ckEnv
	*liveCoder
	done chan ResumeStepResult
}

func newLiveResume(t *testing.T, coder config.AgentConfig, logger *slog.Logger) *liveResume {
	t.Helper()
	k := newCkEnv(t, verdictRow, 2)
	useResumePushTransport(t, k.f)
	k.e.cfg.Coder = coder
	r := &liveResume{ckEnv: k, liveCoder: newLiveCoder(t, k.e.cfg), done: make(chan ResumeStepResult, 1)}
	w := &issueWorker{cfg: k.e.cfg, repoRoot: k.f.clone, wm: k.f.wm, gate: r.gate, logger: logger}
	if coder.Transport == "acp" {
		w.coderACP = acp.NativeCommand
	}
	k.f.step = w.resumeStep(logger)
	return r
}

func (r *liveResume) start() { go func() { r.done <- r.f.run(context.Background()) }() }

func (r *liveResume) dir() string {
	return r.f.wm.NamedWorktreePath(fmt.Sprintf("resume-pr-%d", handoffPR))
}

func (r *liveResume) wantRetained(before string) {
	t := r.liveCoder.t
	t.Helper()
	res := <-r.done
	wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
	r.f.assertNothingPublished()
	if res.FixSHA != "" || res.Retained == nil || res.Retained.Path != r.dir() || !errors.Is(res.Err, errCoderHandoff) {
		t.Fatalf("refused resume = %+v", res)
	}
	if err := r.f.wm.Close(); err == nil || !strings.Contains(err.Error(), r.dir()) {
		t.Fatalf("close = %v, want the retained path", err)
	}
	if after := checkoutState(t, r.dir()); after != before {
		t.Fatalf("retained checkout changed\nbefore %s\nafter %s", before, after)
	}
}

func TestAdmittedResumeVerifiesTheCheckoutBeforeItsFirstCall(t *testing.T) {
	for _, from := range []config.AgentConfig{{Provider: "claude"}, acpCoder()} {
		for name, change := range checkoutChanges() {
			t.Run(from.Provider+"/"+name, func(t *testing.T) {
				r := newLiveResume(t, from, discardLogger())
				r.pauseCoder(from.ResolvedCoder().Provider)
				r.start()
				r.asleep()
				change(t, r.dir())
				before := checkoutState(t, r.dir())
				r.use("codex", "", "")
				r.wantRetained(before)
				r.wantCalls()
			})
		}
	}
}

func TestAdmittedResumeVerifiesItsInterruptedEdits(t *testing.T) {
	for _, name := range []string{"other branch", "moved HEAD", "pending merge"} {
		for _, action := range []string{liveQuota, liveEditQuota} {
			t.Run(name+"/"+action, func(t *testing.T) {
				r := newLiveResume(t, config.AgentConfig{Provider: "claude"}, discardLogger())
				r.plan("claude", action)
				r.start()
				r.asleep()
				checkoutChanges()[name](t, r.dir())
				before := checkoutState(t, r.dir())
				r.use("codex", "", "")
				r.wantRetained(before)
				r.wantCalls("claude")
			})
		}
	}
}

func TestPreparedFixThatNeverStartedIsNotAnInterruptedEdit(t *testing.T) {
	changeOnStart := func(logger *slog.Logger, change func()) *slog.Logger {
		starts := 0
		return slog.New(loggedHook{Handler: logger.Handler(), message: "starting coder subprocess", run: func() {
			if starts++; starts == 1 {
				change()
			}
		}})
	}
	t.Run("admitted resume", func(t *testing.T) {
		var r *liveResume
		var before string
		r = newLiveResume(t, config.AgentConfig{Provider: "claude"}, changeOnStart(discardLogger(), func() {
			writeFixture(t, r.dir(), "foreign.txt", "keep\n")
			before = checkoutState(t, r.dir())
			r.use("codex", "", "")
		}))
		r.start()
		res := <-r.done
		r.done <- res
		r.wantRetained(before)
		r.wantCalls()
	})
	t.Run("review fix", func(t *testing.T) {
		f := newLiveFix(t, acpCoder())
		var before string
		logger := changeOnStart(discardLogger(), func() {
			writeFixture(t, f.dir, "foreign.txt", "keep\n")
			before = checkoutState(t, f.dir)
			f.use("codex", "", "")
		})
		f.loop.newCoder = func(int) runner.Coder { return f.w.newReviewFixCoder("fix", logger) }
		f.plan("agy", liveQuota)
		f.review()
		f.asleep()
		f.use("claude", "", "")
		f.want(reviewEscalated)
		f.wantCalls("agy")
		f.wantKept(f.dir, before)
	})
}

type archiveResult struct {
	pr  github.ArchivePR
	err error
}

type liveArchive struct {
	*liveIssue
	runner archiveRunner
	dir    string
	plan   ArchiveResumePlan
	done   chan archiveResult
}

func newLiveArchive(t *testing.T) *liveArchive {
	t.Helper()
	return newLiveArchiveOn(t, newLiveIssue(t, config.AgentConfig{Provider: "claude"}))
}

func newLiveArchiveOn(t *testing.T, l *liveIssue) *liveArchive {
	t.Helper()
	t.Setenv("FIXTURE_BRANCH", github.ArchiveBranchName(matrixMilestone))
	t.Setenv("FIXTURE_MILESTONE", fmt.Sprintf(`{"number":%d}`, matrixMilestone))
	return &liveArchive{
		liveIssue: l, dir: l.wm.NamedWorktreePath(archiveWorktreeName(matrixMilestone)),
		runner: archiveRunner{cfg: l.cfg, repoRoot: l.repo, logDir: l.logDir, wm: l.wm, logger: l.w.logger, registry: l.registry, gate: l.gate},
		plan:   ArchiveResumePlan{Changes: []string{"alpha"}}, done: make(chan archiveResult, 1),
	}
}

func (a *liveArchive) start(ctx context.Context) {
	go func() {
		pr, err := a.runner.run(ctx, github.MilestoneInfo{Number: matrixMilestone, Title: "release/1.0.0"}, []string{"alpha"},
			func(context.Context) (ArchiveResumePlan, error) { return a.plan, nil })
		a.done <- archiveResult{pr, err}
	}()
}

func (a *liveArchive) wantKept(before string) {
	t := a.setupEnv.t
	t.Helper()
	if after := checkoutState(t, a.dir); after != before {
		t.Fatalf("held checkout changed\nbefore %s\nafter %s", before, after)
	}
	if pushed := gitFixture(t, a.remote, "for-each-ref", "refs/heads/"+github.ArchiveBranchName(matrixMilestone)); pushed != "" || a.created() != "" {
		t.Fatalf("published the archive: %q, %q", pushed, a.created())
	}
	a.requireLog(a.dir, "stay for inspection")
	if _, err := a.wm.PrepareNamed(context.Background(), archiveWorktreeName(matrixMilestone)); !errors.Is(err, git.ErrWorktreeRetained) {
		t.Fatalf("prepare = %v", err)
	}
	if err := a.wm.Close(); err == nil || !strings.Contains(err.Error(), a.dir) {
		t.Fatalf("close = %v, want the held path", err)
	}
	if after := checkoutState(t, a.dir); after != before {
		t.Fatalf("close changed the held checkout\nbefore %s\nafter %s", before, after)
	}
}

func TestArchiveHoldsACheckoutThatChangedDuringTheWait(t *testing.T) {
	for name, change := range checkoutChanges() {
		for _, action := range []string{"", liveQuota, liveEditQuota} {
			if name == "new file" && action != "" {
				continue
			}
			t.Run(name+"/"+action, func(t *testing.T) {
				a := newLiveArchive(t)
				var calls []string
				if action == "" {
					a.pauseCoder("claude")
				} else {
					a.liveCoder.plan("claude", action)
					calls = []string{"claude"}
				}
				a.start(context.Background())
				a.asleep()
				change(t, a.dir)
				before := checkoutState(t, a.dir)
				a.use("codex", "", "")
				if got := <-a.done; !errors.Is(got.err, errCoderHandoff) {
					t.Fatalf("archive = %+v, %v", got.pr, got.err)
				}
				a.wantCalls(calls...)
				a.wantKept(before)
			})
		}
	}
}

func TestStoppedArchiveWaitHoldsAChangedCheckout(t *testing.T) {
	for _, name := range []string{"moved HEAD", "pending merge"} {
		for _, stop := range []string{"canceled", "not needed"} {
			t.Run(name+"/"+stop, func(t *testing.T) {
				a := newLiveArchive(t)
				a.pauseCoder("claude")
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				a.start(ctx)
				a.asleep()
				checkoutChanges()[name](t, a.dir)
				before := checkoutState(t, a.dir)
				want := context.Canceled
				if stop == "canceled" {
					cancel()
				} else {
					want = ErrArchiveNotNeeded
					a.plan = ArchiveResumePlan{}
					a.use("codex", "", "")
				}
				if got := <-a.done; !errors.Is(got.err, want) {
					t.Fatalf("archive = %v, want %v", got.err, want)
				}
				a.wantCalls()
				a.wantKept(before)
			})
		}
	}
}

func TestArchiveWaitingForItsFirstCallUsesTheNewCoder(t *testing.T) {
	a := newLiveArchive(t)
	a.pauseCoder("claude")
	a.start(context.Background())
	a.asleep()
	a.use("codex", "", "")
	got := <-a.done
	if got.err != nil {
		t.Fatalf("archive = %v\n%s", got.err, logText(a.logs))
	}
	a.wantCalls("codex")
	if n := gitFixture(t, a.repo, "rev-list", "--count", "origin/main.."+got.pr.HeadSHA); n != "1" {
		t.Errorf("archive commits = %s", n)
	}
}

func TestStoppedImplementationWaitHoldsAChangedCheckout(t *testing.T) {
	for _, name := range []string{"moved HEAD", "pending merge"} {
		t.Run(name, func(t *testing.T) {
			l := newLiveIssue(t, acpCoder())
			l.pauseCoder("antigravity")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { l.done <- l.w.run(ctx, 1, *l.issue()) }()
			l.asleep()
			dir := l.wm.WorktreePath(matrixIssue)
			checkoutChanges()[name](t, dir)
			before := checkoutState(t, dir)
			cancel()
			l.finish(ResultCanceled)
			l.wantCalls()
			l.wantKept(dir, before)
		})
	}
}

func TestUnfinishedMergeStopsTheHostCommit(t *testing.T) {
	claude := config.AgentConfig{Provider: "claude"}
	wantMerge := func(t *testing.T, dir string) string {
		t.Helper()
		state := checkoutState(t, dir)
		if merge, _, _ := strings.Cut(state, "\n"); !git.IsFullCommitSHA(merge) || !strings.Contains(state, "?? claude.txt") {
			t.Fatalf("held checkout = %s", state)
		}
		return state
	}
	t.Run("implementation", func(t *testing.T) {
		l := newLiveIssue(t, claude)
		l.plan("claude", liveEditMerge)
		l.start()
		l.finish(ResultHeld)
		dir := l.wm.WorktreePath(matrixIssue)
		l.wantKept(dir, wantMerge(t, dir))
		if l.created() != "" {
			t.Fatal("published the merge")
		}
	})
	t.Run("check repair", func(t *testing.T) {
		l := newLiveChecks(t, claude)
		l.plan("claude", liveEdit, liveEditMerge)
		l.start()
		l.finish(ResultHeld)
		dir := l.wm.WorktreePath(matrixIssue)
		state := checkoutState(t, dir)
		if merge, _, _ := strings.Cut(state, "\n"); !git.IsFullCommitSHA(merge) || l.created() != "" {
			t.Fatalf("held checkout = %s", state)
		}
		l.wantKept(dir, state)
	})
	t.Run("review fix", func(t *testing.T) {
		f := newLiveFix(t, claude)
		f.plan("claude", liveEditMerge)
		f.review()
		f.want(reviewEscalated)
		if len(f.world.gh.pushes) != 0 {
			t.Fatalf("pushes = %v", f.world.gh.pushes)
		}
		f.wantKept(f.dir, wantMerge(t, f.dir))
	})
	t.Run("admitted resume", func(t *testing.T) {
		r := newLiveResume(t, claude, discardLogger())
		r.plan("claude", liveEditMerge)
		r.start()
		res := <-r.done
		r.done <- res
		r.wantRetained(wantMerge(t, r.dir()))
	})
	t.Run("archive", func(t *testing.T) {
		a := newLiveArchive(t)
		a.liveCoder.plan("claude", liveEditMerge)
		a.start(context.Background())
		if got := <-a.done; !errors.Is(got.err, errCoderHandoff) {
			t.Fatalf("archive = %+v, %v", got.pr, got.err)
		}
		a.wantKept(wantMerge(t, a.dir))
	})
	t.Run("CI repair", func(t *testing.T) {
		recordReadyReportWrites(t)
		c := newLiveCI(t)
		c.plan("claude", liveEditMerge)
		c.start()
		c.want(readypr.Escalated, 0, ciUnsafe)
		c.wantQuarantined(wantMerge(t, c.dir))
	})
}

func TestReviewFixRevalidatesItsCommentForEveryTransport(t *testing.T) {
	claude := config.AgentConfig{Provider: "claude"}
	for _, tc := range []struct {
		name            string
		from            config.AgentConfig
		next, transport string
		called          bool
		removed         bool
	}{
		{"waiting ACP to headless", acpCoder(), "claude", "", false, true},
		{"interrupted ACP to headless", acpCoder(), "claude", "", true, true},
		{"waiting headless to headless", claude, "codex", "", false, true},
		{"waiting headless to ACP", claude, "agy", "acp", false, true},
		{"unreadable once", acpCoder(), "claude", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFix(t, tc.from)
			var calls []string
			if tc.called {
				f.plan(tc.from.Provider, liveQuota)
				calls = []string{tc.from.Provider}
			} else {
				f.pauseCoder(tc.from.ResolvedCoder().Provider)
			}
			f.review()
			f.asleep()
			if tc.removed {
				f.world.comments = nil
			} else {
				reads := 0
				f.world.evidenceHook = func(context.Context) error {
					if reads++; reads == 1 {
						return errors.New("temporarily unreadable")
					}
					return nil
				}
			}
			f.use(tc.next, tc.transport, "")
			if !tc.removed {
				f.want(reviewApproved)
				f.wantCalls(tc.next)
				return
			}
			f.want(reviewEscalated)
			f.wantCalls(calls...)
			if len(f.world.gh.pushes) != 0 || f.rev.calls != 1 {
				t.Fatalf("pushes = %v, reviews = %d", f.world.gh.pushes, f.rev.calls)
			}
		})
	}
}

func TestReviewFixRevalidatesItsClaim(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action string
		from   config.AgentConfig
		lost   error
		want   reviewOutcome
	}{
		{"waiting", "", config.AgentConfig{Provider: "claude"}, github.ErrUnverifiedClaim, reviewEscalated},
		{"interrupted", liveEditQuota, config.AgentConfig{Provider: "claude"}, github.ErrUnverifiedClaim, reviewEscalated},
		{"waiting ACP", "", acpCoder(), github.ErrUnverifiedClaim, reviewEscalated},
		{"unreadable once", liveEditQuota, config.AgentConfig{Provider: "claude"}, errors.New("temporarily unreadable"), reviewApproved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFix(t, tc.from)
			var reads atomic.Int64
			f.w.claim = func(_ context.Context, repo string, number int, head string) (github.PRIssueClaim, error) {
				if reads.Add(1) == 1 {
					return github.PRIssueClaim{}, tc.lost
				}
				return github.PRIssueClaim{Repo: repo, PRNumber: number, PRURL: testPRURL, HeadRef: f.loop.branch, HeadSHA: head, IssueNumber: matrixIssue}, nil
			}
			f.loop.verifyClaim = f.w.claimCheck(f.loop.issue)
			var calls []string
			if tc.action == "" {
				f.pauseCoder(tc.from.ResolvedCoder().Provider)
			} else {
				f.plan("claude", tc.action)
				calls = []string{"claude"}
			}
			f.review()
			f.asleep()
			f.use("codex", "", "")
			f.want(tc.want)
			if tc.want == reviewApproved {
				f.wantCalls("claude", "codex")
				return
			}
			f.wantCalls(calls...)
			if len(f.world.gh.pushes) != 0 {
				t.Fatalf("pushes = %v", f.world.gh.pushes)
			}
			if tc.action == liveEditQuota {
				f.wantKept(f.dir, checkoutState(t, f.dir))
			}
		})
	}
}

func TestPublishedConflictRetryRevalidatesItsClaim(t *testing.T) {
	for _, tc := range []struct {
		name        string
		interrupted bool
		lost        error
		snapshot    bool
		want        gateResult
	}{
		{"waiting", false, github.ErrUnverifiedClaim, false, gateBlocked},
		{"interrupted", true, github.ErrUnverifiedClaim, false, gateBlocked},
		{"approval lost in the snapshot", true, github.ErrApprovalRefused, true, gateBlocked},
		{"unreadable once", true, errors.New("temporarily unreadable"), false, gateRepaired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, r, dir, pushes, providers := liveConflict(t, func(l *liveCoder, n int, _, dir string) (*runner.CoderResult, error) {
				if tc.interrupted && n == 1 {
					writeFixture(t, dir, fixtureTasks, "partial resolution\n")
					return nil, quotaErr(l.clock.Now().Add(time.Hour))
				}
				writeFixture(t, dir, fixtureTasks, fixtureTaskList("3.5", "3.6"))
				return &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-70-x")}, nil
			})
			r.retryDelay = time.Millisecond
			var waited atomic.Bool
			reads := 0
			lose := func() error {
				if !waited.Load() {
					return nil
				}
				if reads++; reads == 1 {
					return tc.lost
				}
				return nil
			}
			if tc.snapshot {
				read := r.snapshot
				r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
					if err := lose(); err != nil {
						return github.PRSnapshot{}, err
					}
					return read(ctx, repo, url)
				}
			} else {
				r.verifyClaim = func(context.Context, github.PRSnapshot) error { return lose() }
			}
			var want []string
			if tc.interrupted {
				want = []string{"claude"}
			} else {
				l.pauseCoder("claude")
			}
			head := gitFixture(t, dir, "rev-parse", "HEAD")
			done := make(chan gateResult, 1)
			go func() { done <- r.ensureClean(context.Background(), nil) }()
			l.asleep()
			waited.Store(true)
			l.use("codex", "", "")
			if got := <-done; got != tc.want {
				t.Fatalf("gate = %v (%s), want %v", got, r.failure, tc.want)
			}
			if tc.want == gateRepaired {
				want = append(want, "codex")
				if reads != 2 || len(*pushes) != 1 {
					t.Errorf("claim reads = %d, pushes = %v", reads, *pushes)
				}
			} else if len(*pushes) != 0 || gitFixture(t, dir, "rev-parse", "HEAD") != head || r.failure != prWriteBlocked {
				t.Errorf("pushes = %v, failure = %q", *pushes, r.failure)
			}
			if strings.Join(*providers, " ") != strings.Join(want, " ") {
				t.Errorf("providers = %v, want %v", *providers, want)
			}
		})
	}
}
