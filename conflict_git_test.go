package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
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

func realRepairer(dir, branch, prURL string, coder runner.Coder, pushes *[]string) *conflictRepairer {
	r := newHostRepairer("o/r", dir, branch, "test", "", discardLogger(), func(int) runner.Coder { return coder })
	r.prURL = prURL
	r.syncMain = func(context.Context, string) error { return nil } // origin/main is already set
	r.verifyRemote = nil
	r.push = func(_ context.Context, _, _, b string, _ *slog.Logger) error {
		*pushes = append(*pushes, b)
		return nil
	}
	return r
}

func TestAdjacentTaskConflictIssuePRRepaired(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, head, main := newAdjacentTaskRepo(t, branch)
	coder := &mergingCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6")}
	var pushes []string
	r := realRepairer(dir, branch, "https://github.com/o/r/pull/70", coder, &pushes)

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
	r := realRepairer(dir, branch, "", coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s)", got, r.failure)
	}
	if len(pushes) != 0 {
		t.Fatalf("unpublished archive branch pushed: %v", pushes)
	}
}

func TestArchivePublicationHandsOffRepairBudget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell stubs")
	}
	dir, _, _ := newAdjacentTaskRepo(t, "fixture/archive")
	gitFixture(t, dir, "checkout", "-q", "main")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("REAL_GIT", realGit)
	writeStub := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nset -eu\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Use the fixture's origin URL and preloaded origin/main ref. Only
	// the network commands are simulated.
	writeStub("git", `
case "${3:-}" in fetch|push) exit 0 ;; esac
exec "$REAL_GIT" "$@"
`)
	writeStub("gh", `
case "$1 $2" in
  "pr create") echo https://github.com/o/r/pull/9 ;;
  "pr view") echo '{"number":9,"state":"OPEN","isCrossRepository":false,"baseRefName":"main","headRefName":"spec/archive-milestone-5","headRefOid":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"},"mergeable":"CONFLICTING"}' ;;
  "pr edit"|"pr comment"|"label create") exit 0 ;;
  *) exit 1 ;;
esac
`)
	branch := github.ArchiveBranchName(5)
	writeStub("claude", `
cat >/dev/null
if git symbolic-ref -q HEAD >/dev/null; then
  if git merge --no-ff --no-edit origin/main; then exit 1; fi >&2
  cat >`+fixtureTasks+` <<'EOF'
`+fixtureTaskList("3.5", "3.6")+`EOF
  git add `+fixtureTasks+`
  git commit -q --no-edit
else
  git checkout -q -b `+branch+` fixture/archive
fi
echo '{"type":"result","subtype":"success","structured_output":{"status":"success","prUrl":null,"branch":"`+branch+`","summary":"ok"}}'
`)
	wm, err := git.NewWorktreeManager(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Repo: "o/r", ArchiveSkill: "archive.md"}
	writeFixture(t, dir, cfg.ArchiveSkill, "Archive skill")
	registry := newPRRegistry()
	a := &archiveRunner{
		cfg: cfg, repoRoot: dir, logDir: t.TempDir(),
		wm: wm, logger: discardLogger(), registry: registry,
	}
	ctx := context.Background()
	url, err := a.run(ctx, github.MilestoneInfo{Number: 5, Title: "release/1.0.0"}, []string{"demo"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wm.NamedWorktreePath(archiveWorktreeName(5))); !os.IsNotExist(err) {
		t.Fatalf("archive worktree still exists: %v", err)
	}
	head := gitFixture(t, dir, "rev-parse", branch)
	alias := "https://github.com/O/R/pull/9/"
	state := registry.acquire(alias)
	if state == nil || state.repairs != 1 || state.expectedHead != head {
		t.Fatalf("published archive state = %+v, want one repair at %s", state, head)
	}
	e := newRepairEnv(head, head)
	e.nextHead = func(int) string { return publishedSHA(1) }
	p, _ := fakePublished(e, false, nil, head)
	s := snap("CONFLICTING", "OPEN", head)
	s.HeadRefName = branch
	action, err := p.repair(ctx, s, state)
	if err != nil || action.head != e.head || state.repairs != 2 || !strings.Contains(e.coderPrompts[0], "attempt 2/3") {
		t.Fatalf("archive repair action=%+v state=%+v prompts=%q err=%v", action, state, e.coderPrompts, err)
	}
	registry.release(alias)

	// The first GitHub read in the next wait already shows an external push.
	// It must keep the known head and stop before checking out the branch.
	p.prepare = func(context.Context, int, string) (string, string, func(), error) {
		t.Fatal("reused archive monitor adopted an external head")
		return "", "", nil, nil
	}
	if got := waitForArchiveMerge(ctx, cfg.Repo, url, 0, discardLogger(), registry, p); got != runner.PRClosed {
		t.Fatalf("archive wait = %v, want escalation", got)
	}
}

func TestAdjacentTaskConflictLostCompletionWithheld(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, _, _ := newAdjacentTaskRepo(t, branch)
	// A careless "ours" resolution drops main's completion of 3.6.
	coder := &mergingCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5")}
	var pushes []string
	r := realRepairer(dir, branch, "https://github.com/o/r/pull/70", coder, &pushes)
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
	r := realRepairer(dir, branch, "https://github.com/o/r/pull/70", coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateClean {
		t.Fatalf("gate = %v (%s), want clean", got, r.failure)
	}
	if len(coder.prompts) != 0 || len(pushes) != 0 {
		t.Fatal("clean branch behind main was repaired")
	}
}
