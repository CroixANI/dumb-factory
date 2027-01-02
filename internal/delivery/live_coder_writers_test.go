package delivery

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

const (
	liveWriterQuota = "edit then quota with a running child"
	lateWriterArg   = "late-writer"
	lateFile        = "late.txt"
)

func startLateWriter(c testcmd.Command) {
	dir, err := os.Getwd()
	testcmd.Must(err)
	child := exec.Command(c.Path, lateWriterArg, filepath.Join(dir, lateFile))
	child.Dir = filepath.Dir(c.Path)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	testcmd.Must(child.Start())
	testcmd.Must(child.Process.Release())
	waitForWriterFile(c.File("writer"))
	waitForWriterFile(c.File("allow-coder-exit"))
}

func waitForWriterFile(path string) {
	for deadline := time.Now().Add(time.Minute); !testcmd.Exists(path); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			panic("timed out waiting for " + path)
		}
	}
}

func runLateWriter(c testcmd.Command) int {
	testcmd.Write(c.File("writer"), "")
	waitForWriterFile(c.File("release"))
	testcmd.Write(c.Arg(1), "late\n")
	testcmd.Write(c.File("late"), "")
	return 0
}

func (c *liveCoder) planWriter(before ...string) {
	c.gate.coderWaitDelay = 200 * time.Millisecond
	c.plan("claude", append(before, liveWriterQuota)...)
	c.t.Cleanup(c.releaseWriter)
}

func (c *liveCoder) allowCoderExit() {
	testcmd.Write(filepath.Join(c.bin, "allow-coder-exit"), "")
}

func (c *liveCoder) releaseWriter() {
	c.t.Helper()
	if !testcmd.Exists(filepath.Join(c.bin, "writer")) {
		return
	}
	testcmd.Write(filepath.Join(c.bin, "release"), "")
	if runtime.GOOS != "windows" {
		testcmd.AwaitFile(c.t, filepath.Join(c.bin, "late"))
	}
}

func (c *liveCoder) switchWhileWriterRuns() {
	c.t.Helper()
	testcmd.AwaitFile(c.t, filepath.Join(c.bin, "writer"))
	c.use("codex", "", "")
	c.allowCoderExit()
}

func (c *liveCoder) lateState(dir string) string {
	c.t.Helper()
	before := checkoutState(c.t, dir)
	c.releaseWriter()
	after := checkoutState(c.t, dir)
	if runtime.GOOS != "windows" && (after == before || !strings.Contains(after, "?? "+lateFile)) {
		c.t.Fatalf("the child did not write to the kept checkout\nbefore %s\nafter %s", before, after)
	}
	return after
}

func (l *liveIssue) conflictAfter(message string) {
	t := l.setupEnv.t
	l.w.logger = slog.New(loggedHook{Handler: l.w.logger.Handler(), message: message, run: func() {
		blob := filepath.Join(t.TempDir(), "main.txt")
		testcmd.Write(blob, "main\n")
		object := gitFixture(t, l.remote, "hash-object", "-w", blob)
		index := "GIT_INDEX_FILE=" + filepath.Join(filepath.Dir(blob), "index")
		git := func(args ...string) string {
			cmd := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com", "-C", l.remote}, args...)...)
			cmd.Env = append(os.Environ(), index)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("git %v: %v\n%s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		git("read-tree", "main")
		git("update-index", "--add", "--cacheinfo", "100644,"+object+",claude.txt")
		git("update-ref", "refs/heads/main", git("commit-tree", git("write-tree"), "-p", "main", "-m", "change on main"))
	}})
}

var headlessClaude = config.AgentConfig{Provider: "claude"}

func requireHeldIssue(l *liveIssue, calls ...string) {
	t := l.setupEnv.t
	t.Helper()
	l.start()
	l.switchWhileWriterRuns()
	l.finish(ResultHeld)
	l.wantCalls(calls...)
	dir := l.wm.WorktreePath(matrixIssue)
	l.wantKept(dir, l.lateState(dir))
	if l.created() != "" {
		t.Fatal("the unfinished work was published")
	}
	l.requireLog(dir, "stay for inspection", errWritersMayRun.Error())
	if err := l.wm.Close(); err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("close = %v, want the held path", err)
	}
}

func TestHeadlessIssueCoderWithARunningChildKeepsTheCheckout(t *testing.T) {
	t.Run("implementation", func(t *testing.T) {
		l := newLiveIssue(t, headlessClaude)
		l.planWriter()
		requireHeldIssue(l, "claude")
	})
	t.Run("check repair", func(t *testing.T) {
		l := newLiveChecks(t, headlessClaude)
		l.planWriter(liveEdit)
		requireHeldIssue(l, "claude", "claude")
	})
	t.Run("conflict repair", func(t *testing.T) {
		l := newLiveIssue(t, headlessClaude)
		l.conflictAfter("coder finished")
		l.planWriter(liveEdit)
		requireHeldIssue(l, "claude", "claude")
		gitFixture(t, l.wm.WorktreePath(matrixIssue), "rev-parse", "-q", "--verify", "MERGE_HEAD")
	})
}

func TestHeadlessReviewCoderWithARunningChildKeepsTheCheckout(t *testing.T) {
	t.Run("review fix", func(t *testing.T) {
		f := newLiveFix(t, headlessClaude)
		f.planWriter()
		f.review()
		f.switchWhileWriterRuns()
		f.want(reviewEscalated)
		f.wantCalls("claude")
		f.wantRefused("claude.txt")
		f.wantKept(f.dir, f.lateState(f.dir))
	})
	t.Run("admitted resume", func(t *testing.T) {
		r := newLiveResume(t, headlessClaude, discardLogger())
		r.planWriter()
		r.start()
		r.switchWhileWriterRuns()
		res := <-r.done
		r.wantCalls("claude")
		r.f.assertNothingPublished()
		if res.FixSHA != "" || res.Retained == nil || res.Retained.Path != r.dir() {
			t.Fatalf("resume = %+v", res)
		}
		state := r.lateState(r.dir())
		if err := r.f.wm.Close(); err == nil || !strings.Contains(err.Error(), r.dir()) || checkoutState(t, r.dir()) != state {
			t.Fatalf("close = %v, want the retained path", err)
		}
	})
}

func TestHeadlessArchiveCoderWithARunningChildKeepsTheCheckout(t *testing.T) {
	t.Run("archive", func(t *testing.T) {
		a := newLiveArchive(t)
		a.planWriter()
		a.start(context.Background())
		a.switchWhileWriterRuns()
		if got := <-a.done; !errors.Is(got.err, errCoderHandoff) || !errors.Is(got.err, errWritersMayRun) {
			t.Fatalf("archive = %+v, %v", got.pr, got.err)
		}
		a.wantCalls("claude")
		a.wantKept(a.lateState(a.dir))
	})
	t.Run("archive conflict repair", func(t *testing.T) {
		a := newLiveArchive(t)
		a.conflictAfter("archive coder finished")
		a.runner.logger = a.w.logger
		a.planWriter(liveEdit)
		a.start(context.Background())
		a.switchWhileWriterRuns()
		if got := <-a.done; got.err == nil || !strings.Contains(got.err.Error(), string(coderHandoffRefused)) {
			t.Fatalf("archive = %+v, %v", got.pr, got.err)
		}
		a.wantCalls("claude", "claude")
		a.wantKept(a.lateState(a.dir))
	})
	t.Run("Feature archive", func(t *testing.T) {
		a := newLiveArchive(t)
		a.planWriter()
		a.allowCoderExit()
		t.Setenv("FIXTURE_BRANCH", github.FeatureArchiveBranchName(9))
		_, err := a.runner.runFeature(context.Background(), FeatureArchiveAssignment{
			Feature: 9, Changes: []string{"alpha"},
			Authorize:     func(context.Context) error { return nil },
			BeforePublish: func(context.Context, string) error { return errors.New("published") },
		})
		if !errors.Is(err, ErrFeatureArchiveQuota) || !errors.Is(err, errCoderHandoff) {
			t.Fatalf("Feature archive = %v", err)
		}
		dir := a.wm.NamedWorktreePath(featureArchiveWorktreeName(9))
		state := a.lateState(dir)
		if _, err := a.wm.PrepareNamed(context.Background(), featureArchiveWorktreeName(9)); !errors.Is(err, git.ErrWorktreeRetained) {
			t.Fatalf("prepare = %v", err)
		}
		if err := a.wm.Close(); err == nil || !strings.Contains(err.Error(), dir) || checkoutState(t, dir) != state {
			t.Fatalf("close = %v, want the held path", err)
		}
	})
}

func TestHeadlessCIRepairCoderWithARunningChildKeepsTheCheckout(t *testing.T) {
	recordReadyReportWrites(t)
	c := newLiveCI(t)
	c.planWriter()
	c.start()
	c.switchWhileWriterRuns()
	c.want(readypr.Escalated, 0, ciUnsafe)
	c.wantCalls("claude")
	c.wantQuarantined(c.lateState(c.dir))
}

func TestStoppedImplementationWithARunningChildKeepsTheCheckout(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude"})
	l.planWriter()
	l.allowCoderExit()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.w.logger = slog.New(loggedHook{Handler: l.w.logger.Handler(), message: "coder quota reached", run: cancel})
	go func() { l.done <- l.w.run(ctx, 1, *l.issue()) }()
	l.finish(ResultHeld)
	l.wantCalls("claude")
	dir := l.wm.WorktreePath(matrixIssue)
	l.wantKept(dir, l.lateState(dir))
}

func unreapedQuota(l *liveCoder) error {
	return &runner.QuotaError{Provider: "claude", Role: "coder", Reason: runner.QuotaReasonUsageLimit, ResetAt: l.clock.Now().Add(time.Hour), Unreaped: true}
}

func TestStoppedReviewFixWithARunningChildKeepsTheCheckout(t *testing.T) {
	f := newLiveFix(t, config.AgentConfig{Provider: "claude"})
	ctx, cancel := context.WithCancel(f.ctx)
	f.ctx = ctx
	f.loop.newCoder = func(int) runner.Coder {
		return gatedCoder{gate: f.gate, provider: "claude", role: roleFix, inner: turnCoder(func(context.Context, string, string) (*runner.CoderResult, error) {
			cancel()
			return nil, unreapedQuota(f.liveCoder)
		})}
	}
	before := checkoutState(t, f.dir)
	f.review()
	f.want(reviewCanceled)
	f.wantKept(f.dir, before)
}

type recordedGuard struct {
	handoffGuard
	held []error
}

func (g *recordedGuard) refuseHandoff(_ *slog.Logger, _ string, cause error) error {
	g.held = append(g.held, cause)
	return errCoderHandoff
}

func TestConflictRepairWithARunningChildKeepsTheMerge(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		name, want := "running factory", gateFailed
		if stopped {
			name, want = "stopped factory", gateCanceled
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, r, dir, pushes, providers := liveConflict(t, func(l *liveCoder, _ int, _, _ string) (*runner.CoderResult, error) {
				if stopped {
					cancel()
				}
				l.use("codex", "", "")
				return nil, unreapedQuota(l)
			})
			guard := &recordedGuard{}
			r.handoff = guard
			head := gitFixture(t, dir, "rev-parse", "HEAD")
			if got := r.ensureClean(ctx, nil); got != want {
				t.Fatalf("gate = %v (%s), want %v", got, r.failure, want)
			}
			if !stopped && r.failure != coderHandoffRefused {
				t.Errorf("failure = %q", r.failure)
			}
			if len(guard.held) != 1 || !errors.Is(guard.held[0], errWritersMayRun) || r.repairs != 0 || len(*pushes) != 0 || !slices.Equal(*providers, []string{"claude"}) {
				t.Errorf("held = %v, repairs = %d, pushes = %v, providers = %v", guard.held, r.repairs, *pushes, *providers)
			}
			gitFixture(t, dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
			if got := gitFixture(t, dir, "rev-parse", "HEAD"); got != head {
				t.Errorf("head = %s, want %s", got, head)
			}
		})
	}
}

func TestReadyCheckRepairStopsWhenTheFailedRunIsObsolete(t *testing.T) {
	success := func(c *liveCI) string { return strings.ReplaceAll(c.failedRuns, `"failure"`, `"success"`) }
	for _, action := range []string{liveQuota, liveEditQuota} {
		t.Run(action, func(t *testing.T) {
			recordReadyReportWrites(t)
			c := newLiveCI(t, [2]string{"test", "fail-once"})
			c.plan("claude", liveEdit, action)
			c.start()
			c.asleep()
			fix, before := gitFixture(t, c.dir, "rev-parse", "HEAD"), checkoutState(t, c.dir)
			if fix == c.head {
				t.Fatal("the CI fix was not committed")
			}
			c.current.Store(success(c))
			c.use("codex", "", "")
			c.want(readypr.Escalated, 0, "")
			c.wantCalls("claude", "claude")
			if action == liveEditQuota {
				c.wantQuarantined(before)
				return
			}
			if c.remoteHead() != c.head || !strings.Contains(c.preserved(), fix) {
				t.Fatalf("remote = %s, preserved = %q, want %s", c.remoteHead(), c.preserved(), fix)
			}
		})
	}
	t.Run("unreadable once", func(t *testing.T) {
		recordReadyReportWrites(t)
		c := newLiveCI(t, [2]string{"test", "fail-once"})
		c.plan("claude", liveEdit, liveQuota)
		c.start()
		c.asleep()
		reads := 0
		c.runs = func() string {
			if reads++; reads == 1 {
				return "unreadable"
			}
			return c.failedRuns
		}
		c.use("codex", "", "")
		c.want("", 1, "")
		c.wantCalls("claude", "claude", "codex")
		if reads != 3 || c.remoteHead() == c.head {
			t.Fatalf("run reads = %d, remote = %s", reads, c.remoteHead())
		}
	})
}

func TestImplementationVerifiesTheCheckoutBeforeWaitingForAPausedCoder(t *testing.T) {
	newWait := func(t *testing.T, interrupted bool) (*liveIssue, chan struct{}, []string) {
		l := newLiveIssue(t, config.AgentConfig{Provider: "claude"})
		l.pauseCoder("codex")
		waits := make(chan struct{}, 4)
		l.w.logger = slog.New(loggedHook{Handler: l.w.logger.Handler(), message: "implementation waiting for provider quota pause; keeping slot, claim and worktree",
			run: func() { waits <- struct{}{} }})
		var calls []string
		if interrupted {
			l.plan("claude", liveEditQuota)
			calls = []string{"claude"}
		} else {
			l.pauseCoder("claude")
		}
		l.start()
		if !interrupted {
			<-waits
		}
		l.asleep()
		return l, waits, calls
	}
	wantHeld := func(t *testing.T, l *liveIssue, before string, calls []string) {
		t.Helper()
		l.finish(ResultHeld)
		l.wantCalls(calls...)
		if st := l.gate.pauses.Status("codex"); !st.Paused || st.Probing {
			t.Errorf("codex = %+v, want an unused pause", st)
		}
		l.wantKept(l.wm.WorktreePath(matrixIssue), before)
	}
	for _, interrupted := range []bool{false, true} {
		name := "waiting"
		if interrupted {
			name = "interrupted"
		}
		t.Run(name+"/changed during the first wait", func(t *testing.T) {
			l, waits, calls := newWait(t, interrupted)
			dir := l.wm.WorktreePath(matrixIssue)
			startMerge(t, dir)
			before := checkoutState(t, dir)
			now := l.clock.Now()
			l.use("codex", "", "")
			wantHeld(t, l, before, calls)
			if len(waits) != 0 || !l.clock.Now().Equal(now) {
				t.Error("the refused implementation waited for the new coder")
			}
		})
		for _, changed := range []bool{false, true} {
			outcome := "unchanged"
			if changed {
				outcome = "changed during the second wait"
			}
			t.Run(name+"/"+outcome, func(t *testing.T) {
				l, waits, calls := newWait(t, interrupted)
				l.use("codex", "", "")
				select {
				case <-waits:
				case <-time.After(30 * time.Second):
					t.Fatal("the implementation did not wait for the new coder")
				}
				l.asleep()
				l.wantCalls(calls...)
				dir := l.wm.WorktreePath(matrixIssue)
				if changed {
					startMerge(t, dir)
				}
				before := checkoutState(t, dir)
				l.clock.advance(l.clock.Now().Add(2 * time.Hour))
				if changed {
					l.finish(ResultHeld)
					l.wantCalls(calls...)
					l.wantKept(dir, before)
					return
				}
				l.finish(ResultCanceled)
				l.wantCalls(append(calls, "codex")...)
				files := gitFixture(t, l.repo, "show", "--name-only", "--format=", l.published())
				if !strings.Contains(files, "codex.txt") || strings.Contains(files, "claude.txt") != interrupted {
					t.Errorf("published files = %s", files)
				}
			})
		}
	}
}
