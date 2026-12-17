package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
