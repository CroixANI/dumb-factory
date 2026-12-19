// Package gittest builds real, isolated git repositories for tests of the
// local merge checks and the code that relies on them.
package gittest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	// TasksPath is the active OpenSpec checklist the fixture changes on both
	// sides of the conflict.
	TasksPath = "openspec/changes/demo/tasks.md"
	// UnchangedTasksPath is a checklist neither side of the fixture touches.
	UnchangedTasksPath = "openspec/changes/stable/tasks.md"
	// Branch is the feature branch the fixture checks out.
	Branch = "feat/issue-70-x"
	// OriginMainRef is the refreshed remote-tracking base every merge check
	// uses.
	OriginMainRef = "refs/remotes/origin/main"
)

// Isolate keeps host git commands under test away from the user's global and
// system configuration. It skips the test when git is not installed.
func Isolate(t *testing.T) {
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
}

// Git runs git in dir and fails the test on error unless allowFail. It
// returns trimmed stdout.
func Git(t *testing.T, dir string, allowFail bool, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil && !allowFail {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, errb.String())
	}
	return strings.TrimSpace(out.String())
}

// WriteFile writes content to dir/rel, creating parent directories.
func WriteFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// CommitAll stages everything in dir, commits it and returns the new HEAD.
func CommitAll(t *testing.T, dir, msg string) string {
	t.Helper()
	Git(t, dir, false, "add", "-A")
	Git(t, dir, false, "commit", "-q", "-m", msg)
	return Git(t, dir, false, "rev-parse", "HEAD")
}

// Tasks returns a checklist in which the listed task ids are completed.
func Tasks(done ...string) string {
	var sb strings.Builder
	sb.WriteString("# Tasks\n\n## 3. Safeguards\n\n")
	for _, id := range []string{"3.5", "3.6"} {
		box := " "
		for _, d := range done {
			if d == id {
				box = "x"
			}
		}
		sb.WriteString("- [" + box + "] " + id + " Task " + id + "\n")
	}
	sb.WriteString("- [ ] 3.7 Still open\n")
	return sb.String()
}

// TaskFixture reproduces PRs #68 and #70: a feature branch completes task 3.5
// while main (after another PR merged) completes the adjacent task 3.6.
type TaskFixture struct {
	Dir, Base, Head, Main, Checklist string
}

// NewTaskFixture builds the fixture with the checklist at TasksPath.
func NewTaskFixture(t *testing.T) TaskFixture {
	t.Helper()
	return NewTaskFixtureAt(t, TasksPath)
}

// NewTaskFixtureAt builds the fixture with the checklist at the given path.
// The feature branch is checked out and OriginMainRef points at main.
func NewTaskFixtureAt(t *testing.T, checklist string) TaskFixture {
	t.Helper()
	Isolate(t)
	dir := t.TempDir()
	Git(t, dir, false, "init", "-q", "-b", "main")
	WriteFile(t, dir, checklist, Tasks())
	WriteFile(t, dir, UnchangedTasksPath, Tasks("3.5"))
	WriteFile(t, dir, "README.md", "hello\n")
	base := CommitAll(t, dir, "base")

	Git(t, dir, false, "checkout", "-q", "-b", Branch)
	WriteFile(t, dir, checklist, Tasks("3.5"))
	WriteFile(t, dir, "feature.go", "package demo\n")
	head := CommitAll(t, dir, "complete 3.5")

	Git(t, dir, false, "checkout", "-q", "main")
	WriteFile(t, dir, checklist, Tasks("3.6"))
	main := CommitAll(t, dir, "complete 3.6 (#68)")
	Git(t, dir, false, "update-ref", OriginMainRef, main)
	Git(t, dir, false, "checkout", "-q", Branch)
	return TaskFixture{Dir: dir, Base: base, Head: head, Main: main, Checklist: checklist}
}

// Resolve merges origin/main into the branch the way a coder would and
// commits the given checklist content as the resolution.
func (f TaskFixture) Resolve(t *testing.T, resolved string) string {
	t.Helper()
	Git(t, f.Dir, true, "merge", "--no-ff", "--no-edit", f.Main)
	WriteFile(t, f.Dir, f.Checklist, resolved)
	Git(t, f.Dir, false, "add", "-A")
	Git(t, f.Dir, false, "commit", "-q", "--no-edit")
	return Git(t, f.Dir, false, "rev-parse", "HEAD")
}

// NewOriginClone builds a bare "origin" with one commit on main and a clone of
// it, and returns both paths. The clone's origin/main is up to date.
func NewOriginClone(t *testing.T) (clone, remote string) {
	t.Helper()
	Isolate(t)
	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	remote = filepath.Join(root, "remote.git")
	clone = filepath.Join(root, "clone")
	if err := os.Mkdir(seed, 0o750); err != nil {
		t.Fatal(err)
	}
	Git(t, seed, false, "init", "-q", "-b", "main")
	WriteFile(t, seed, "README.md", "hello\n")
	CommitAll(t, seed, "initial")
	Git(t, root, false, "clone", "-q", "--bare", seed, remote)
	Git(t, root, false, "clone", "-q", remote, clone)
	return clone, remote
}

// AdvanceOrigin pushes one new commit to main of the bare remote through a
// separate clone, so clones of remote see it only after a fetch. It returns
// the new main commit.
func AdvanceOrigin(t *testing.T, remote string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	Git(t, filepath.Dir(other), false, "clone", "-q", remote, other)
	WriteFile(t, other, "new.txt", "new\n")
	head := CommitAll(t, other, "advance")
	Git(t, other, false, "push", "-q", "origin", "main")
	return head
}
