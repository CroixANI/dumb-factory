package delivery

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
)

// These tests reproduce the adjacent task checkbox conflict of PRs #68 and
// #70 with local git fixtures and run the real host-side merge check,
// checkout verification and resolution verification. Only the coder, the
// origin/main refresh and the push are simulated.

const fixtureTasks = "openspec/changes/demo/tasks.md"

func fixtureTaskList(done ...string) string {
	var sb strings.Builder
	sb.WriteString("# Tasks\n\n")
	for _, id := range []string{"3.5", "3.6"} {
		box := " "
		for _, d := range done {
			if d == id {
				box = "x"
			}
		}
		sb.WriteString("- [" + box + "] " + id + " Task " + id + "\n")
	}
	return sb.String()
}

func gitFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitFixtureErr(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func gitFixtureErr(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return "", &gitFixtureError{err: err, stderr: errb.String()}
	}
	return strings.TrimSpace(out.String()), nil
}

type gitFixtureError struct {
	err    error
	stderr string
}

func (e *gitFixtureError) Error() string { return e.err.Error() + ": " + e.stderr }

func writeFixture(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newAdjacentTaskRepo creates a repository whose branch completes task 3.5
// while origin/main (after the sibling PR merged) completes task 3.6.
func newAdjacentTaskRepo(t *testing.T, branch string) (dir, head, main string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")

	dir = t.TempDir()
	gitFixture(t, dir, "init", "-q", "-b", "main")
	gitFixture(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	writeFixture(t, dir, fixtureTasks, fixtureTaskList())
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "base")

	gitFixture(t, dir, "checkout", "-q", "-b", branch)
	writeFixture(t, dir, fixtureTasks, fixtureTaskList("3.5"))
	writeFixture(t, dir, "feature.txt", "feature\n")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "complete 3.5 (#70)")
	head = gitFixture(t, dir, "rev-parse", "HEAD")

	gitFixture(t, dir, "checkout", "-q", "main")
	writeFixture(t, dir, fixtureTasks, fixtureTaskList("3.6"))
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "complete 3.6 (#68)")
	main = gitFixture(t, dir, "rev-parse", "HEAD")
	gitFixture(t, dir, "update-ref", "refs/remotes/origin/main", main)
	gitFixture(t, dir, "checkout", "-q", branch)
	return dir, head, main
}

// mergingCoder integrates main like a real coder: git merge, then writes the
// given resolution of tasks.md and commits.
type mergingCoder struct {
	t        *testing.T
	branch   string
	resolved string
	prompts  []string
}

func (c *mergingCoder) Run(_ context.Context, prompt, dir string) (*runner.CoderResult, error) {
	c.prompts = append(c.prompts, prompt)
	if _, err := gitFixtureErr(dir, "merge", "--no-ff", "--no-edit", "origin/main"); err == nil {
		c.t.Fatal("expected a merge conflict")
	}
	writeFixture(c.t, dir, fixtureTasks, c.resolved)
	gitFixture(c.t, dir, "add", "-A")
	gitFixture(c.t, dir, "commit", "-q", "--no-edit")
	return &runner.CoderResult{Status: "success", Branch: strPtr(c.branch), Summary: "merged main"}, nil
}

func realRepairer(t *testing.T, dir, branch, prURL string, coder runner.Coder, pushes *[]string) *conflictRepairer {
	r := newHostRepairer(nil, "o/r", dir, branch, "test", "", discardLogger(), func(int) runner.Coder { return coder })
	r.prURL = prURL
	r.refreshMain = func(ctx context.Context) (string, error) {
		return git.NewChecker(nil).ResolveCommit(ctx, dir, gittest.OriginMainRef)
	}
	if prURL != "" {
		r.expectedHead = gitFixture(t, dir, "rev-parse", "HEAD")
	}
	r.snapshot = func(_ context.Context, _, url string) (github.PRSnapshot, error) {
		s := snap("CONFLICTING", "OPEN", r.expectedHead)
		s.URL = url
		_, s.Number, _ = github.ParsePRURL(url)
		s.HeadRefName = branch
		return s, nil
	}
	r.push = func(_ context.Context, _, _, b, head string, _ *slog.Logger) (string, error) {
		*pushes = append(*pushes, b)
		return head, nil
	}
	return r
}

func TestAdjacentTaskConflictIssuePRRepaired(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, head, main := newAdjacentTaskRepo(t, branch)
	coder := &mergingCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6")}
	var pushes []string
	r := realRepairer(t, dir, branch, "https://github.com/o/r/pull/70", coder, &pushes)

	if got := r.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s), want repaired", got, r.failure)
	}
	if len(coder.prompts) != 1 || !strings.Contains(coder.prompts[0], main) || len(pushes) != 1 {
		t.Fatalf("coder runs=%d pushes=%v", len(coder.prompts), pushes)
	}
	newHead := gitFixture(t, dir, "rev-parse", "HEAD")
	if newHead == head {
		t.Fatal("head did not change")
	}
	got := gitFixture(t, dir, "show", "HEAD:"+fixtureTasks)
	if !strings.Contains(got, "- [x] 3.5") || !strings.Contains(got, "- [x] 3.6") {
		t.Fatalf("resolution lost a completion:\n%s", got)
	}
	// The resolution is a fast-forward of the published head: no force push.
	if _, err := gitFixtureErr(dir, "merge-base", "--is-ancestor", head, newHead); err != nil {
		t.Fatal("published head is not an ancestor of the resolution")
	}
}

func TestAdjacentTaskConflictArchiveBeforePublication(t *testing.T) {
	branch := github.ArchiveBranchName(5)
	dir, _, _ := newAdjacentTaskRepo(t, branch)
	coder := &mergingCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6")}
	var pushes []string
	r := realRepairer(t, dir, branch, "", coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s)", got, r.failure)
	}
	if len(pushes) != 0 {
		t.Fatalf("unpublished archive branch pushed: %v", pushes)
	}
}

func TestPublicationAndMergeWaitShareRepairBudget(t *testing.T) {
	requireFullSuite(t)
	if runtime.GOOS == "windows" {
		t.Skip("uses shell stubs")
	}
	for _, tc := range []struct {
		name, branch string
	}{
		{"issue", "feat/issue-7-x"},
		{"archive", github.ArchiveBranchName(5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, wm, events := newRepairHandoffRepo(t, tc.branch)
			registry := newPRRegistry()
			logger := discardLogger()
			logDir := t.TempDir()
			cfg := &config.Config{Repo: "o/r", WorkflowSkill: "skill.md", ArchiveSkill: "skill.md"}

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if tc.name == "issue" {
				w := &issueWorker{cfg: cfg, repoRoot: dir, logDir: logDir, wm: wm, registry: registry}
				if got := w.process(ctx, logger, github.Issue{Number: 7, Title: "Do X"}); got != ResultEscalated {
					t.Fatalf("issue result = %v, want escalation", got)
				}
			} else {
				a := &archiveRunner{cfg: cfg, repoRoot: dir, logDir: logDir, wm: wm, logger: logger, registry: registry}
				pr, err := a.run(ctx, github.MilestoneInfo{Number: 5, Title: "release/1.0.0"}, []string{"demo"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(wm.NamedWorktreePath(archiveWorktreeName(5))); !os.IsNotExist(err) {
					t.Fatalf("archive worktree still exists: %v", err)
				}
				repair := newPublishedRepair(cfg, "o", "r", dir, logDir, 1, wm, logger, nil)
				if got := waitForArchiveMerge(ctx, cfg.Repo, pr, 0, logger, registry, repair); got != PRClosed {
					t.Fatalf("archive wait = %v, want escalation", got)
				}
			}
			got, err := os.ReadFile(events)
			if err != nil {
				t.Fatal(err)
			}
			want := "## Merge conflict repair (attempt 1/3)\n" +
				"## Merge conflict repair (attempt 2/3)\n" +
				"## Merge conflict repair (attempt 3/3)\n"
			if !strings.HasPrefix(string(got), want) || strings.Count(string(got), "## Merge conflict repair") != maxConflictRepairs ||
				!strings.Contains(string(got), string(conflictRepairsExhausted)) {
				t.Fatalf("repair events = %q, want three attempts and an exhaustion report", got)
			}
			state := registry.acquire(testPRURL)
			if state == nil || state.repairs != maxConflictRepairs || state.expectedHead != gitFixture(t, dir, "rev-parse", "origin/"+tc.branch) {
				t.Fatalf("released repair state = %+v, want exhausted at the pushed head", state)
			}
			registry.release(testPRURL)
		})
	}
}

func newRepairHandoffRepo(t *testing.T, branch string) (string, *git.WorktreeManager, string) {
	t.Helper()
	dir, _, _ := newAdjacentTaskRepo(t, "fixture/feature")
	writeFixture(t, dir, "shared.txt", "feature\n")
	gitFixture(t, dir, "add", "shared.txt")
	gitFixture(t, dir, "commit", "-qm", "feature side")
	gitFixture(t, dir, "checkout", "-q", "main")
	writeFixture(t, dir, "shared.txt", "initial main\n")
	gitFixture(t, dir, "add", "shared.txt")
	gitFixture(t, dir, "commit", "-qm", "main side")
	remote := t.TempDir()
	gitFixture(t, remote, "init", "--bare", "-q")
	gitFixture(t, dir, "remote", "set-url", "origin", remote)
	gitFixture(t, dir, "push", "origin", "main")
	writeFixture(t, dir, "skill.md", "Workflow skill")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	events := filepath.Join(bin, "events")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("FIXTURE_ROOT", dir)
	t.Setenv("FIXTURE_BRANCH", branch)
	t.Setenv("FIXTURE_REMOTE", remote)
	t.Setenv("FIXTURE_EVENTS", events)
	writeStub := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nset -eu\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The production identity check sees a GitHub origin. Fetch, push and
	// worktree operations still run against the real local repositories.
	writeStub("git", `
case "${3:-} ${4:-}" in
  "remote get-url") echo https://github.com/o/r.git ;;
  "push origin")
    "$REAL_GIT" "$@"
    case "${5:-}" in *":refs/heads/$FIXTURE_BRANCH")
      # Another PR lands just after each feature push, racing the
      # post-repair merge check and making the published head conflict.
      printf 'main after %s\n' "$5" > "$FIXTURE_ROOT/shared.txt"
      "$REAL_GIT" -C "$FIXTURE_ROOT" commit -qam 'advance main'
      "$REAL_GIT" -C "$FIXTURE_ROOT" push origin main ;;
    esac ;;
  *) exec "$REAL_GIT" "$@" ;;
esac
`)
	writeStub("gh", `
case "$1 $2" in
  "issue view") echo '{"number":7,"title":"Do X","state":"OPEN"}' ;;
  "pr create") echo https://github.com/o/r/pull/9 ;;
  "pr view")
    head=$(git --git-dir "$FIXTURE_REMOTE" rev-parse "refs/heads/$FIXTURE_BRANCH")
    milestone=null
    case "$FIXTURE_BRANCH" in
      spec/archive-milestone-5) milestone='{"number":5}' ;;
    esac
    printf '{"number":9,"url":"https://github.com/o/r/pull/9","state":"OPEN","isDraft":false,"labels":[],"milestone":%s,"isCrossRepository":false,"baseRefName":"main","headRefName":"%s","headRefOid":"%s","headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"},"mergeable":"CONFLICTING"}\n' "$milestone" "$FIXTURE_BRANCH" "$head" ;;
  "pr comment") printf '%s\n' "$7" >> "$FIXTURE_EVENTS" ;;
  "pr edit"|"label create") exit 0 ;;
  *) exit 1 ;;
esac
`)
	writeStub("claude", `
sed -n '/^## Merge conflict repair /p' >> "$FIXTURE_EVENTS"
if git symbolic-ref -q HEAD >/dev/null; then
  if git merge --no-ff --no-edit origin/main >/dev/null 2>&1; then exit 1; fi
  printf 'feature\n' > shared.txt
  cat >`+fixtureTasks+` <<'EOF'
`+fixtureTaskList("3.5", "3.6")+`EOF
  git add shared.txt `+fixtureTasks+`
  git commit -q --no-edit
else
  git checkout -q -b "$FIXTURE_BRANCH" fixture/feature
fi
printf '{"type":"result","subtype":"success","structured_output":{"status":"success","prUrl":null,"branch":"%s","summary":"ok"}}\n' "$FIXTURE_BRANCH"
`)
	wm, err := git.NewWorktreeManager(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	return dir, wm, events
}

func TestAdjacentTaskConflictLostCompletionWithheld(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, _, _ := newAdjacentTaskRepo(t, branch)
	// A careless "ours" resolution drops main's completion of 3.6.
	coder := &mergingCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5")}
	var pushes []string
	r := realRepairer(t, dir, branch, "https://github.com/o/r/pull/70", coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictAmbiguous {
		t.Fatalf("gate = %v (%s), want ambiguous", got, r.failure)
	}
	if len(pushes) != 0 {
		t.Fatalf("unsafe resolution pushed: %v", pushes)
	}
}

func TestCleanBehindBranchNeedsNoRepair(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, _, main := newAdjacentTaskRepo(t, branch)
	// Rewind origin/main to a commit that only adds an unrelated file.
	gitFixture(t, dir, "checkout", "-q", "-b", "docs", main+"~1")
	writeFixture(t, dir, "docs.txt", "docs\n")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "docs")
	gitFixture(t, dir, "update-ref", "refs/remotes/origin/main", gitFixture(t, dir, "rev-parse", "HEAD"))
	gitFixture(t, dir, "checkout", "-q", branch)

	coder := &mergingCoder{t: t, branch: branch}
	var pushes []string
	r := realRepairer(t, dir, branch, "https://github.com/o/r/pull/70", coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateClean {
		t.Fatalf("gate = %v (%s), want clean", got, r.failure)
	}
	if len(coder.prompts) != 0 || len(pushes) != 0 {
		t.Fatal("clean branch behind main was repaired")
	}
}

func TestHostRepairerWithMissingManagerFailsBeforeCheckingMerge(t *testing.T) {
	r := newHostRepairer(nil, "o/r", "/work", gittest.Branch, "test", "", discardLogger(), nil)
	r.verifyCheckout = func(context.Context, string, string, string) (git.VerifiedCheckout, error) {
		return git.VerifiedCheckout{Branch: gittest.Branch, HeadSHA: testBaseSHA}, nil
	}
	r.check = func(context.Context, string, string, string) (git.MergeCheck, error) {
		t.Fatal("merge check ran without a worktree manager")
		return git.MergeCheck{}, nil
	}
	if _, err := r.checkOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "worktree manager is not initialized") {
		t.Fatalf("check = %v, want worktree manager error", err)
	}
}

func TestHostRepairerChecksPinnedMain(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	remote := t.TempDir()
	gitFixture(t, remote, "init", "--bare", "-q")
	gitFixture(t, f.Dir, "remote", "add", "origin", remote)
	gitFixture(t, f.Dir, "push", "origin", "main")
	gitFixture(t, f.Dir, "checkout", "main")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	wm, err := git.NewWorktreeManager(f.Dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := wm.Prepare(ctx, 70)
	if err != nil {
		t.Fatal(err)
	}
	gitFixture(t, dir, "checkout", gittest.Branch)
	// Verify and fetch in the same checkout even with worktree-local config.
	gitFixture(t, f.Dir, "config", "extensions.worktreeConfig", "true")
	gitFixture(t, f.Dir, "config", "--unset", "remote.origin.url")
	gitFixture(t, f.Dir, "config", "--worktree", "remote.origin.url", filepath.Join(t.TempDir(), "missing.git"))
	gitFixture(t, dir, "config", "--worktree", "remote.origin.url", remote)
	gitFixture(t, f.Dir, "update-ref", gittest.OriginMainRef, f.Base)

	r := newHostRepairer(wm, "o/r", dir, gittest.Branch, "test", "", discardLogger(), nil)
	// The transport is local. Let the real identity check see a GitHub URL.
	r.verifyCheckout = git.NewChecker(func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "remote" && args[1] == "get-url" {
			return "https://github.com/o/r.git", nil
		}
		return hostcmd.Git(ctx, dir, args...)
	}).VerifyCheckout
	check := r.check
	r.check = func(ctx context.Context, dir, base, head string) (git.MergeCheck, error) {
		if got := gitFixture(t, dir, "rev-parse", gittest.OriginMainRef); got != f.Main {
			t.Fatalf("origin/main = %s, want refreshed %s", got, f.Main)
		}
		// The older base merges cleanly. The check must still find the
		// conflict against the commit returned by the refresh.
		gitFixture(t, f.Dir, "update-ref", gittest.OriginMainRef, f.Base)
		return check(ctx, dir, base, head)
	}
	mc, err := r.checkOnce(ctx)
	if err != nil || mc != (git.MergeCheck{BaseSHA: f.Main, HeadSHA: f.Head, Conflict: true}) {
		t.Fatalf("check = %+v, %v; want conflict against %s at head %s", mc, err, f.Main, f.Head)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, got := r.checkWithRetry(canceled); got != gateCanceled {
		t.Fatalf("canceled check = %v, want canceled", got)
	}

	if err := os.RemoveAll(remote); err != nil {
		t.Fatal(err)
	}
	_, err = r.checkOnce(ctx)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.HasPrefix(err.Error(), "git fetch origin main: ") {
		t.Fatalf("err = %v, want a strict git fetch origin main failure", err)
	}
}
