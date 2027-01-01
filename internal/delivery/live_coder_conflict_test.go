package delivery

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

func pausedConflictIssue(t *testing.T) (*liveIssue, string) {
	t.Helper()
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude"})
	l.conflictAfter("coder finished")
	l.plan("claude", liveEdit, liveEditQuota)
	l.start()
	l.asleep()
	l.wantCalls("claude", "claude")
	dir := l.wm.WorktreePath(matrixIssue)
	gitFixture(t, dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return l, dir
}

func (l *liveIssue) wantHeldConflict(dir, before, index string) {
	t := l.setupEnv.t
	t.Helper()
	l.finish(ResultHeld)
	l.wantCalls("claude", "claude")
	if l.created() != "" {
		t.Fatal("the unfinished merge was published")
	}
	l.requireLog(dir, "stay for inspection")
	l.wantKept(dir, before)
	if got := gitFixture(t, dir, "ls-files", "--stage"); got != index {
		t.Errorf("held index = %s, want %s", got, index)
	}
	if err := l.wm.Close(); err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("close = %v, want the held path", err)
	}
}

func TestChangedConflictMergeIsNotPassedToTheNewCoder(t *testing.T) {
	changes := map[string]func(*testing.T, string){
		"new file":     func(t *testing.T, dir string) { writeFixture(t, dir, "foreign.txt", "keep\n") },
		"staged edit":  func(t *testing.T, dir string) { gitFixture(t, dir, "add", "claude.txt") },
		"other branch": func(t *testing.T, dir string) { gitFixture(t, dir, "symbolic-ref", "HEAD", "refs/heads/someone/else") },
	}
	for name, change := range changes {
		if name == "other branch" {
			change = func(t *testing.T, dir string) {
				gitFixture(t, dir, "branch", "someone/else")
				changes["other branch"](t, dir)
			}
		}
		state := func(t *testing.T, dir string) (string, string) {
			return checkoutState(t, dir), gitFixture(t, dir, "ls-files", "--stage")
		}
		t.Run(name+"/during the first wait", func(t *testing.T) {
			l, dir := pausedConflictIssue(t)
			l.pauseCoder("codex")
			change(t, dir)
			before, index := state(t, dir)
			now := l.clock.Now()
			l.use("codex", "", "")
			l.wantHeldConflict(dir, before, index)
			l.wantProbes()
			if !l.clock.Now().Equal(now) {
				t.Error("the refused repair waited for the new coder")
			}
		})
		t.Run(name+"/during the second wait", func(t *testing.T) {
			l, dir := pausedConflictIssue(t)
			l.pauseCoder("codex")
			l.use("codex", "", "")
			waitFor(t, "the repair to wait for the new coder", func() bool {
				return strings.Count(logText(l.logs), "conflict repair paused by provider quota") == 2
			})
			l.asleep()
			change(t, dir)
			before, index := state(t, dir)
			l.clock.advance(l.clock.Now().Add(2 * time.Hour))
			l.wantHeldConflict(dir, before, index)
			l.wantProbes()
		})
		t.Run(name+"/during authorization", func(t *testing.T) {
			l, dir := pausedConflictIssue(t)
			var before, index string
			l.gate.authorize = func(context.Context, github.Issue) error {
				change(t, dir)
				before, index = state(t, dir)
				return nil
			}
			l.use("codex", "", "")
			l.finish(ResultHeld)
			l.done <- ResultHeld
			l.wantHeldConflict(dir, before, index)
		})
	}
}

func TestPublishedConflictHandoffKeepsThePRRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*github.PRSnapshot)
		want   conflictAction
	}{
		{"unchanged", func(*github.PRSnapshot) {}, conflictAction{stop: true, outcome: monitorEscalated, escalate: coderHandoffRefused}},
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, conflictAction{stop: true, outcome: monitorClosed}},
		{"moved head", func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(5) }, conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}},
		{"held", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }, conflictAction{stop: true, outcome: monitorEscalated}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, r, dir, pushes, providers := liveConflict(t, func(l *liveCoder, _ int, _, dir string) (*runner.CoderResult, error) {
				writeFixture(t, dir, fixtureTasks, "partial resolution\n")
				return nil, quotaErr(l.clock.Now().Add(time.Hour))
			})
			guard := &recordedGuard{}
			r.handoff = guard
			read := r.snapshot
			r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				s, err := read(ctx, repo, url)
				if len(guard.held) > 0 {
					tc.change(&s)
				}
				return s, err
			}
			l.pauseCoder("codex")
			done := make(chan conflictAction, 1)
			go func() { done <- resolvePublishedConflict(context.Background(), discardLogger(), r, false, nil, nil) }()
			l.asleep()
			writeFixture(t, dir, "foreign.txt", "keep\n")
			before := checkoutState(t, dir)
			l.use("codex", "", "")
			select {
			case got := <-done:
				if got != tc.want {
					t.Fatalf("action = %+v, want %+v", got, tc.want)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the refused repair waited for the new coder")
			}
			if len(guard.held) != 1 || r.repairs != 0 || len(*pushes) != 0 || !slices.Equal(*providers, []string{"claude"}) {
				t.Errorf("held = %v, repairs = %d, pushes = %v, providers = %v", guard.held, r.repairs, *pushes, *providers)
			}
			if after := checkoutState(t, dir); after != before {
				t.Errorf("checkout changed\nbefore %s\nafter %s", before, after)
			}
			l.wantProbes()
		})
	}
}

func TestReplacementMergeHandoffKeepsBothBudgets(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused bool
		stop    func(*liveCoder, context.CancelFunc) error
		want    gateResult
	}{
		{"passed on", false, nil, gateRepaired},
		{"changed index", true, nil, gateFailed},
		{"running child", true, func(l *liveCoder, _ context.CancelFunc) error { return unreapedQuota(l) }, gateFailed},
		{"running child of a stopped factory", true, func(l *liveCoder, cancel context.CancelFunc) error {
			cancel()
			return unreapedQuota(l)
		}, gateCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			resolved := fixtureTaskList("3.5", "3.6")
			l, r, dir, pushes, providers := liveConflict(t, func(l *liveCoder, n int, _, dir string) (*runner.CoderResult, error) {
				if n == 2 {
					if got := testcmd.Read(filepath.Join(dir, fixtureTasks)); got != resolved {
						t.Errorf("restored resolution = %q", got)
					}
					if tc.stop != nil {
						return nil, tc.stop(l, cancel)
					}
					return nil, quotaErr(l.clock.Now().Add(time.Hour))
				}
				writeFixture(t, dir, fixtureTasks, resolved)
				if n == 3 {
					writeFixture(t, dir, fixtureTasks, resolved+"\nchecked\n")
				}
				return &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-70-x")}, nil
			})
			guard := &recordedGuard{}
			r.handoff = guard
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("REAL_GIT", realGit)
			t.Setenv("SETUP_LOG", filepath.Join(t.TempDir(), "checks"))
			program := testcmd.Install(t, filepath.Join(t.TempDir(), "check-test"), "check-command", "test", "fail-once")
			r.checks = &hostChecks{repository: &config.RepositoryConfig{Checks: []config.Check{{Name: "test", Run: []string{program}}}}, logger: discardLogger(), dir: dir,
				verifyCheckout: func(context.Context, string) error { return nil }}
			head, main := gitFixture(t, dir, "rev-parse", "HEAD"), gitFixture(t, dir, "rev-parse", "origin/main")
			done := make(chan gateResult, 1)
			go func() { done <- r.ensureClean(ctx, nil) }()
			if tc.stop == nil {
				l.asleep()
				if tc.refused {
					gitFixture(t, dir, "add", fixtureTasks)
				}
				l.use("codex", "", "")
			}
			if got := <-done; got != tc.want {
				t.Fatalf("gate = %v (%s, %v), want %v", got, r.failure, r.checkErr, tc.want)
			}
			if !tc.refused {
				if r.repairs != 1 || r.checks.repairs != 1 || len(*pushes) != 1 || !slices.Equal(*providers, []string{"claude", "claude", "codex"}) {
					t.Fatalf("budgets = %d/%d, pushes = %v, providers = %v", r.repairs, r.checks.repairs, *pushes, *providers)
				}
				requireParents(t, dir, r.head, head, main)
				if message := gitFixture(t, dir, "show", "-s", "--format=%B", r.head); !strings.Contains(message, "Co-Authored-By: Codex") {
					t.Errorf("merge commit = %s", message)
				}
				return
			}
			if r.repairs != 1 || r.checks.repairs != 0 || len(*pushes) != 0 || len(guard.held) != 1 || !slices.Equal(*providers, []string{"claude", "claude"}) {
				t.Fatalf("budgets = %d/%d, pushes = %v, held = %v, providers = %v", r.repairs, r.checks.repairs, *pushes, guard.held, *providers)
			}
			if tc.want == gateFailed && r.failure != coderHandoffRefused {
				t.Errorf("failure = %q", r.failure)
			}
			if gitFixture(t, dir, "rev-parse", "HEAD") != head || gitFixture(t, dir, "rev-parse", "MERGE_HEAD") != main || testcmd.Read(filepath.Join(dir, fixtureTasks)) != resolved {
				t.Error("the replacement merge was not kept")
			}
		})
	}
}

func TestPoolDoesNotRetryAHeldConflictMerge(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude"})
	l.conflictAfter("coder finished")
	l.plan("claude", liveEdit, liveEditQuota)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var attempts, independent, idle atomic.Int32
	var ticks atomic.Int64
	pool := &factory.Pool{
		Slots: 1, Poll: 10 * time.Millisecond, Logger: discardLogger(),
		Now:         func() time.Time { return time.Unix(ticks.Add(3600), 0) },
		FetchClaims: func(context.Context) ([]github.OpenPRClaim, error) { return nil, nil },
		FetchIssues: func(_ context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
			var found []github.Issue
			for _, issue := range []github.Issue{*l.issue(), {Number: 8}} {
				if !exclude[issue.Number] && len(found) < limit && (issue.Number != 8 || independent.Load() < 3) {
					found = append(found, issue)
				}
			}
			return found, nil
		},
		Work: func(ctx context.Context, slot int, issue github.Issue, _ func(string)) factory.WorkResult {
			if issue.Number == 8 {
				independent.Add(1)
				return factory.WorkMerged
			}
			attempts.Add(1)
			switch result := l.w.run(ctx, slot, issue); result {
			case ResultHeld:
				return factory.WorkHeld
			case ResultFailed:
				return factory.WorkFailed
			default:
				t.Errorf("result = %v", result)
				return factory.WorkCanceled
			}
		},
		OnIdle: func(context.Context) factory.IdleResult {
			if idle.Add(1) > 5 {
				cancel()
			}
			return factory.IdleResult{Changed: true}
		},
	}
	done := make(chan struct{})
	go func() { pool.Run(ctx); close(done) }()
	l.asleep()
	writeFixture(t, l.wm.WorktreePath(matrixIssue), "foreign.txt", "keep\n")
	l.use("codex", "", "")
	<-done
	if attempts.Load() != 1 || independent.Load() == 0 {
		t.Fatalf("held issue attempts = %d, independent runs = %d", attempts.Load(), independent.Load())
	}
	l.wantCalls("claude", "claude")
}
