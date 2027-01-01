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
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/testcmd"
)

type turnCoder func(ctx context.Context, prompt, dir string) (*runner.CoderResult, error)

func (f turnCoder) Run(ctx context.Context, prompt, dir string) (*runner.CoderResult, error) {
	return f(ctx, prompt, dir)
}

type liveFix struct {
	*liveIssue
	loop   *recordedLoop
	world  *commentWorld
	rev    *fakeReviewer
	head   string
	ctx    context.Context
	result chan reviewOutcome
}

func newLiveFix(t *testing.T, coder config.AgentConfig) *liveFix {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	l := newLiveIssue(t, coder)
	l.cfg.Reviewer = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex", Model: "m1"}, MaxRounds: 2}
	l.liveCoder = newLiveCoder(t, l.cfg)
	l.w.gate, l.w.logger = l.gate, discardLogger()
	const branch = "work/issue-7-fix"
	gitFixture(t, l.dir, "checkout", "-qb", branch)
	f := &liveFix{liveIssue: l, head: gitFixture(t, l.dir, "rev-parse", "HEAD"), ctx: ctx, result: make(chan reviewOutcome, 1)}
	f.rev = &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	f.loop, f.world = newMarkedLoopOn(t, 2, f.rev, successCoder(), &fakeGH{initialHead: f.head})
	loop, sessions := f.loop, &coderSessions{worker: l.w, issue: matrixIssue, dir: l.dir}
	t.Cleanup(func() {
		if err := sessions.close(); err != nil {
			t.Error(err)
		}
	})
	loop.agents, loop.workDir, loop.branch, loop.checkpoint.branch = l.live, l.dir, branch, branch
	loop.openSession, loop.admitHandoff = sessions.open, l.w.admitHandoff
	loop.newCoder = func(int) runner.Coder { return l.w.newReviewFixCoder("fix", discardLogger()) }
	loop.coderProvider, loop.waitProvider = coder.ResolvedCoder().Provider, l.gate.waitAvailable
	loop.checkoutHead = func(ctx context.Context, repo, dir, branch string) (string, error) {
		co, err := git.VerifyCheckout(ctx, dir, repo, branch)
		return co.HeadSHA, err
	}
	loop.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		snap, err := f.world.gh.snapshot(ctx, repo, url)
		snap.HeadRefName = branch
		return snap, err
	}
	return f
}

func (f *liveFix) review() {
	go func() { f.result <- f.loop.run(f.ctx) }()
}

func (f *liveFix) want(want reviewOutcome) {
	f.setupEnv.t.Helper()
	select {
	case got := <-f.result:
		if got != want {
			f.setupEnv.t.Fatalf("review outcome = %v, want %v\n%s", got, want, logText(f.loop.logs))
		}
	case <-time.After(30 * time.Second):
		f.setupEnv.t.Fatal("the review did not finish")
	}
}

func (f *liveFix) wantRefused(files ...string) {
	t := f.setupEnv.t
	t.Helper()
	if f.rev.calls != 1 || len(f.world.gh.pushes) != 0 || f.headLocal() != f.head {
		t.Fatalf("reviews = %d, pushes = %v, head = %s", f.rev.calls, f.world.gh.pushes, f.headLocal())
	}
	if last := f.world.posts[len(f.world.posts)-1]; !strings.Contains(last, string(coderHandoffRefused)) || strings.Contains(last, f.dir) {
		t.Errorf("handoff comment = %q", last)
	}
	if err := f.wm.Cleanup(matrixIssue); !errors.Is(err, git.ErrWorktreeRetained) {
		t.Fatalf("cleanup = %v", err)
	}
	for _, file := range files {
		testcmd.Read(filepath.Join(f.dir, file))
	}
	if branch := gitFixture(t, f.dir, "branch", "--show-current"); branch != f.loop.branch {
		t.Errorf("branch = %q", branch)
	}
}

func TestReviewFixContinuesWithTheNewCoder(t *testing.T) {
	agy, claude := config.AgentConfig{Provider: "agy", Transport: "acp"}, config.AgentConfig{Provider: "claude"}
	for _, tc := range []struct {
		name            string
		from            config.AgentConfig
		action          string
		provider        string
		transport       string
		trailer, prompt string
		files           []string
	}{
		{"headless edits to headless", claude, liveEditQuota, "codex", "", "Codex", `"??" "claude.txt"`, []string{"claude.txt", "codex.txt"}},
		{"clean headless to ACP", claude, liveQuota, "agy", "acp", "Antigravity", "", []string{"edit.txt"}},
		{"clean ACP to headless", agy, liveQuota, "claude", "", "Claude", "Resuming after a provider quota pause", []string{"claude.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFix(t, tc.from)
			f.plan(tc.from.Provider, tc.action)
			f.review()
			f.asleep()
			f.use(tc.provider, tc.transport, "")
			f.want(reviewApproved)
			f.wantCalls(tc.from.Provider, tc.provider)
			if f.rev.calls != 2 || len(f.world.gh.pushes) != 1 {
				t.Errorf("reviews = %d, pushes = %v", f.rev.calls, f.world.gh.pushes)
			}
			show := gitFixture(t, f.dir, "show", "--name-only", "--format=%P%n%B", "HEAD")
			if !strings.HasPrefix(show, f.head) || !strings.Contains(show, "Co-Authored-By: "+tc.trailer) {
				t.Errorf("fix commit = %s", show)
			}
			for _, file := range tc.files {
				if !strings.Contains(show, file) {
					t.Errorf("fix commit lacks %s: %s", file, show)
				}
			}
			if tc.prompt != "" {
				if prompt := testcmd.Read(filepath.Join(f.liveCoder.bin, tc.provider+".prompt")); !strings.Contains(prompt, tc.prompt) {
					t.Errorf("continuation prompt lacks %q:\n%s", tc.prompt, prompt)
				}
			}
		})
	}
}

func TestReviewFixWaitingForItsFirstCallUsesTheNewCoder(t *testing.T) {
	f := newLiveFix(t, config.AgentConfig{Provider: "claude"})
	f.pause("claude")
	f.review()
	f.asleep()
	f.use("agy", "acp", "")
	f.want(reviewApproved)
	f.wantCalls("agy")
}

func TestReviewFixRefusesUnsafeHandoff(t *testing.T) {
	t.Run("headless edits to ACP", func(t *testing.T) {
		f := newLiveFix(t, config.AgentConfig{Provider: "claude"})
		f.plan("claude", liveEditQuota)
		f.review()
		f.asleep()
		f.use("agy", "acp", "")
		f.want(reviewEscalated)
		f.wantCalls("claude")
		f.wantRefused("claude.txt")
	})
	t.Run("uncertain ACP edits", func(t *testing.T) {
		f := newLiveFix(t, config.AgentConfig{Provider: "agy", Transport: "acp"})
		f.plan("agy", liveEditQuota)
		f.review()
		f.want(reviewEscalated)
		f.wantCalls("agy")
		f.wantRefused("partial.txt")
	})
}

func newLiveChecks(t *testing.T, coder config.AgentConfig) *liveIssue {
	t.Helper()
	l := newLiveIssue(t, coder)
	c := &checkEnv{setupEnv: l.setupEnv}
	c.checks(c.check("first", "fail-once"))
	return l
}

func TestCheckRepairContinuesWithTheNewCoder(t *testing.T) {
	for _, tc := range []struct {
		name     string
		from     config.AgentConfig
		provider string
		next     string
	}{
		{"headless to headless", config.AgentConfig{Provider: "claude"}, "codex", ""},
		{"headless to ACP", config.AgentConfig{Provider: "claude"}, "agy", "acp"},
		{"ACP to headless", config.AgentConfig{Provider: "agy", Transport: "acp"}, "codex", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLiveChecks(t, tc.from)
			l.plan(tc.from.Provider, liveEdit, liveQuota)
			l.start()
			l.asleep()
			if l.created() != "" {
				t.Fatal("published before the checks passed")
			}
			l.use(tc.provider, tc.next, "")
			l.finish(ResultCanceled)
			head := l.published()
			if n := gitFixture(t, l.remote, "rev-list", "--count", "main.."+head); n != "2" {
				t.Errorf("commits = %s, want the implementation and one repair", n)
			}
			if calls := testcmd.Read(filepath.Join(l.liveCoder.bin, "calls")); !strings.HasSuffix(calls, tc.provider+"\n") {
				t.Errorf("calls = %q", calls)
			}
		})
	}
}

func TestCheckRepairRefusesUncertainACPEdits(t *testing.T) {
	l := newLiveChecks(t, config.AgentConfig{Provider: "agy", Transport: "acp"})
	l.plan("agy", liveEdit, liveEditQuota)
	l.start()
	l.finish(ResultHeld)
	if got := testcmd.Read(filepath.Join(l.wm.WorktreePath(matrixIssue), "partial.txt")); got != "unfinished" {
		t.Errorf("held edit = %q", got)
	}
	if err := l.wm.Cleanup(matrixIssue); !errors.Is(err, git.ErrWorktreeRetained) || l.created() != "" {
		t.Fatalf("cleanup = %v, pr create = %q", err, l.created())
	}
}

func TestCheckRepairRefusalKeepsTheRepairBudget(t *testing.T) {
	f := newLiveFix(t, config.AgentConfig{Provider: "agy", Transport: "acp"})
	f.cfg.Repository.Checks = []config.Check{(&checkEnv{setupEnv: f.setupEnv}).check("first", "fail")}
	f.plan("agy", liveEditQuota)
	sessions := &coderSessions{worker: f.w, issue: matrixIssue, dir: f.dir}
	defer func() { _ = sessions.close() }()
	checks := f.w.newReviewChecks(discardLogger(), f.loop.issue, "fix", f.dir, f.loop.branch, nil, 1)
	checks.openSession = sessions.open
	if repaired, err := checks.checkHead(context.Background(), f.head, ""); repaired || !errors.Is(err, errCoderHandoff) || checks.repairs != 0 {
		t.Fatalf("check repair = %t, %v, repairs %d", repaired, err, checks.repairs)
	}
}

func liveConflict(t *testing.T, run func(l *liveCoder, n int, provider, dir string) (*runner.CoderResult, error)) (*liveCoder, *conflictRepairer, string, *[]string, *[]string) {
	t.Helper()
	const branch = "feat/issue-70-x"
	dir, _, _ := newAdjacentTaskRepo(t, branch)
	l := newLiveCoder(t, &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude"}})
	var pushes, providers []string
	r := pausedRealRepairer(t, dir, branch, nil, &pushes)
	r.newCoder = func(int) runner.Coder {
		return gatedCoder{gate: l.gate, provider: "claude", role: roleConflict, inner: turnCoder(func(ctx context.Context, _, dir string) (*runner.CoderResult, error) {
			turn := agentTurnFrom(ctx)
			providers = append(providers, turn.agent.Provider)
			resp, err := run(l, len(providers), turn.agent.Provider, dir)
			if err == nil && turn.verifyLaunch() != nil && len(providers) == 1 {
				return nil, turn.verifyLaunch()
			}
			return resp, err
		})}
	}
	return l, r.resumeAfterPause(l.gate, nil), dir, &pushes, &providers
}

func TestConflictRepairContinuesWithTheNewCoder(t *testing.T) {
	resolved := func(dir string) (*runner.CoderResult, error) {
		writeFixture(t, dir, fixtureTasks, fixtureTaskList("3.5", "3.6"))
		return &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-70-x")}, nil
	}
	for _, mode := range []string{"quota", "changed before launch"} {
		t.Run(mode, func(t *testing.T) {
			l, r, dir, pushes, providers := liveConflict(t, func(l *liveCoder, n int, _, dir string) (*runner.CoderResult, error) {
				if n > 1 {
					gitFixture(t, dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
					return resolved(dir)
				}
				if mode == "quota" {
					writeFixture(t, dir, fixtureTasks, "partial resolution\n")
					return nil, quotaErr(l.clock.Now().Add(time.Hour))
				}
				l.use("codex", "", "")
				return &runner.CoderResult{}, nil
			})
			done := make(chan gateResult, 1)
			go func() { done <- r.ensureClean(context.Background(), nil) }()
			if mode == "quota" {
				l.asleep()
				l.use("codex", "", "")
			}
			if got := <-done; got != gateRepaired || r.repairs != 1 || len(*pushes) != 1 {
				t.Fatalf("gate = %v (%s), repairs %d, pushes %v", got, r.failure, r.repairs, *pushes)
			}
			if !slices.Equal(*providers, []string{"claude", "codex"}) {
				t.Errorf("providers = %v", *providers)
			}
			if msg := gitFixture(t, dir, "show", "-s", "--format=%B", "HEAD"); !strings.Contains(msg, "Co-Authored-By: Codex") {
				t.Errorf("merge commit = %s", msg)
			}
			if mode == "quota" && !l.gate.pauses.Status("claude").Paused {
				t.Error("the former pause is gone")
			}
		})
	}
}

func TestCIRepairKeepsItsBudgetWhenTheCoderChanges(t *testing.T) {
	e := newRepairEnv(publishedSHA(0))
	l := newLiveCoder(t, &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude"}})
	path := filepath.Join(t.TempDir(), "ci.json")
	r := ciTestRepairer(e).resumeAfterPause(l.gate, nil)
	var providers []string
	onLaunch := func() {}
	r.newCICoder = func(attempt int) runner.Coder {
		return gatedCoder{gate: l.gate, provider: "claude", role: roleConflict, inner: turnCoder(func(ctx context.Context, prompt, dir string) (*runner.CoderResult, error) {
			onLaunch()
			if err := agentTurnFrom(ctx).verifyLaunch(); err != nil {
				return nil, err
			}
			providers = append(providers, agentTurnFrom(ctx).agent.Provider)
			return r.newCoder(attempt).Run(ctx, prompt, dir)
		})}
	}
	run := func(wantAttempts int) conflictAction {
		t.Helper()
		action, err := r.runCI(context.Background(), snap("MERGEABLE", "OPEN", e.head), &github.CIFailure{RunID: 7, Attempt: 1, Evidence: "TestBroken"}, path, false, nil, nil, nil)
		if err != nil || action.stop {
			t.Fatalf("CI recovery = %+v, %v", action, err)
		}
		budget, err := loadCI(path, testPRURL)
		if err != nil || budget.Attempts != wantAttempts {
			t.Fatalf("CI budget = %+v, %v, want %d attempts", budget, err, wantAttempts)
		}
		return action
	}
	l.pause("claude")
	run(0)
	if len(providers) != 0 {
		t.Fatalf("a paused provider was called: %v", providers)
	}
	l.use("codex", "", "")
	launches := 0
	onLaunch = func() {
		if launches++; launches == 1 {
			l.use("codex", "", "next")
		}
	}
	if action := run(1); action.head != publishedSHA(1) {
		t.Fatalf("CI recovery = %+v", action)
	}
	if !slices.Equal(providers, []string{"codex"}) || launches != 2 || len(e.pushes) != 1 {
		t.Fatalf("providers = %v, launches = %d, pushes = %v", providers, launches, e.pushes)
	}
}

func TestArchiveContinuesWithTheNewHeadlessCoder(t *testing.T) {
	for _, tc := range []struct{ provider, transport, trailer, label string }{
		{"codex", "", "Codex", "agent:codex"}, {"agy", "acp", "Antigravity", "agent:antigravity"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			l := newLiveIssue(t, config.AgentConfig{Provider: "claude"})
			branch := github.ArchiveBranchName(matrixMilestone)
			t.Setenv("FIXTURE_BRANCH", branch)
			t.Setenv("FIXTURE_MILESTONE", fmt.Sprintf(`{"number":%d}`, matrixMilestone))
			l.plan("claude", liveEditQuota)
			a := archiveRunner{cfg: l.cfg, repoRoot: l.repo, logDir: l.logDir, wm: l.wm, logger: l.w.logger, registry: l.registry, gate: l.gate}
			type published struct {
				pr  github.ArchivePR
				err error
			}
			done := make(chan published, 1)
			rechecks := 0
			go func() {
				pr, err := a.run(context.Background(), github.MilestoneInfo{Number: matrixMilestone, Title: "release/1.0.0"}, []string{"alpha"}, func(context.Context) (ArchiveResumePlan, error) {
					rechecks++
					return ArchiveResumePlan{Changes: []string{"alpha"}}, nil
				})
				done <- published{pr, err}
			}()
			l.asleep()
			l.use(tc.provider, tc.transport, "")
			got := <-done
			if got.err != nil || got.pr.Branch != branch || rechecks != 1 {
				t.Fatalf("archive = %+v, %v, rechecks %d\n%s", got.pr, got.err, rechecks, logText(l.logs))
			}
			l.wantCalls("claude", tc.provider)
			show := gitFixture(t, l.repo, "show", "--name-only", "--format=%B", got.pr.HeadSHA)
			if !strings.Contains(show, "Co-Authored-By: "+tc.trailer) || !strings.Contains(show, "claude.txt") || !strings.Contains(show, tc.provider+".txt") {
				t.Errorf("archive commit = %s", show)
			}
			if calls := l.read(l.gh); !strings.Contains(calls, "--add-label "+tc.label) {
				t.Errorf("gh calls = %q", calls)
			}
		})
	}
}

func TestAdmittedResumeFollowsTheCurrentCoder(t *testing.T) {
	agy, claude := config.AgentConfig{Provider: "agy", Transport: "acp"}, config.AgentConfig{Provider: "claude"}
	for _, tc := range []struct {
		name     string
		from     config.AgentConfig
		action   string
		provider string
		next     string
		edit     string
		refused  bool
	}{
		{"headless edits to headless", claude, liveEditQuota, "codex", "", "claude.txt", false},
		{"clean headless to ACP", claude, liveQuota, "agy", "acp", "", false},
		{"clean ACP to headless", agy, liveQuota, "codex", "", "", false},
		{"headless edits to ACP", claude, liveEditQuota, "agy", "acp", "claude.txt", true},
		{"ACP edits to headless", agy, liveEditQuota, "codex", "", "partial.txt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newCkEnv(t, verdictRow, 2)
			useResumePushTransport(t, k.f)
			k.e.cfg.Coder = tc.from
			l := newLiveCoder(t, k.e.cfg)
			w := &issueWorker{cfg: k.e.cfg, repoRoot: k.f.clone, wm: k.f.wm, gate: l.gate, logger: discardLogger()}
			if tc.from.Provider == "agy" {
				w.coderACP = acp.NativeCommand
			}
			k.f.step = w.resumeStep(discardLogger())
			l.plan(tc.from.Provider, tc.action)
			started := k.record()
			done := make(chan ResumeStepResult, 1)
			go func() { done <- k.f.run(context.Background()) }()
			l.asleep()
			l.use(tc.provider, tc.next, "")
			res := <-done
			rec := k.record()
			if rec.Round != started.Round || rec.MaxRounds != started.MaxRounds {
				t.Errorf("resume budget = %d/%d, want %d/%d", rec.Round, rec.MaxRounds, started.Round, started.MaxRounds)
			}
			k.f.assertNothingPublished()
			if tc.refused {
				wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
				l.wantCalls(tc.from.Provider)
				if res.Retained == nil || !errors.Is(res.Err, errCoderHandoff) || !strings.Contains(res.Err.Error(), res.Retained.Path) {
					t.Fatalf("refused resume = %+v", res)
				}
				testcmd.Read(filepath.Join(res.Retained.Path, tc.edit))
				if head := gitFixture(t, res.Retained.Path, "rev-parse", "HEAD"); head != k.f.head {
					t.Errorf("retained head = %s", head)
				}
				return
			}
			wantOutcome(t, res, ResumeStepDone, "")
			l.wantCalls(tc.from.Provider, tc.provider)
			show := gitFixture(t, k.f.clone, "show", "--name-only", "--format=%B", res.FixSHA)
			if !strings.Contains(show, tc.edit) || strings.Contains(show, "Claude") {
				t.Errorf("fix commit = %s", show)
			}
		})
	}
}

func TestStoppedFactoryDoesNotLaunchTheNewCoder(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude"})
	l.pause("claude")
	controller := shutdown.New(context.Background())
	go func() { l.done <- l.w.run(controller.Execution(), 1, *l.issue()) }()
	l.asleep()
	controller.Stop()
	l.use("codex", "", "")
	l.finish(ResultCanceled)
	l.wantCalls()
}
