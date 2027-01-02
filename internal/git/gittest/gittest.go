package gittest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	TasksPath          = "openspec/changes/demo/tasks.md"
	UnchangedTasksPath = "openspec/changes/stable/tasks.md"
	Branch             = "feat/issue-70-x"
	OriginMainRef      = "refs/remotes/origin/main"
)

var isolation = [][2]string{
	{"GIT_CONFIG_GLOBAL", os.DevNull},
	{"GIT_CONFIG_NOSYSTEM", "1"},
	{"GIT_AUTHOR_NAME", "Test"},
	{"GIT_AUTHOR_EMAIL", "test@example.com"},
	{"GIT_COMMITTER_NAME", "Test"},
	{"GIT_COMMITTER_EMAIL", "test@example.com"},
}

func Isolate(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	for _, kv := range isolation {
		if value, ok := os.LookupEnv(kv[0]); !ok || value != kv[1] {
			t.Setenv(kv[0], kv[1])
		}
	}
}

func IsolateProcess() error {
	for _, kv := range isolation {
		if err := os.Setenv(kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

func DisableAutomaticMaintenance() error {
	count := 0
	if value := os.Getenv("GIT_CONFIG_COUNT"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid GIT_CONFIG_COUNT %q", value)
		}
		count = n
	}
	index := strconv.Itoa(count)
	for _, kv := range [][2]string{{"GIT_CONFIG_KEY_" + index, "maintenance.auto"}, {"GIT_CONFIG_VALUE_" + index, "false"}, {"GIT_CONFIG_COUNT", strconv.Itoa(count + 1)}} {
		if err := os.Setenv(kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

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

func CommitAll(t *testing.T, dir, msg string) string {
	t.Helper()
	Git(t, dir, false, "add", "-A")
	Git(t, dir, false, "commit", "-q", "-m", msg)
	return Git(t, dir, false, "rev-parse", "HEAD")
}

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

type TaskFixture struct {
	Dir, Base, Head, Main, Checklist string
}

func NewTaskFixture(t *testing.T) TaskFixture {
	t.Helper()
	return NewTaskFixtureAt(t, TasksPath)
}

func NewTaskFixtureAt(t *testing.T, checklist string) TaskFixture {
	t.Helper()
	Isolate(t)
	dir, f := FromTemplate(t, "tasks-"+strings.ReplaceAll(checklist, "/", "-"), func(t *testing.T, root string) (TaskFixture, []Origin) {
		return buildTaskFixture(t, root, checklist), nil
	})
	f.Dir = dir
	return f
}

func buildTaskFixture(t *testing.T, dir, checklist string) TaskFixture {
	t.Helper()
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

func (f TaskFixture) Resolve(t *testing.T, resolved string) string {
	t.Helper()
	Git(t, f.Dir, true, "merge", "--no-ff", "--no-edit", f.Main)
	WriteFile(t, f.Dir, f.Checklist, resolved)
	Git(t, f.Dir, false, "add", "-A")
	Git(t, f.Dir, false, "commit", "-q", "--no-edit")
	return Git(t, f.Dir, false, "rev-parse", "HEAD")
}

func NewOriginClone(t *testing.T) (clone, remote string) {
	t.Helper()
	Isolate(t)
	root, _ := FromTemplate(t, "origin-clone", buildOriginClone)
	return filepath.Join(root, "clone"), filepath.Join(root, "remote.git")
}

func buildOriginClone(t *testing.T, root string) (struct{}, []Origin) {
	t.Helper()
	seed := filepath.Join(root, "seed")
	remote := filepath.Join(root, "remote.git")
	clone := filepath.Join(root, "clone")
	if err := os.Mkdir(seed, 0o750); err != nil {
		t.Fatal(err)
	}
	Git(t, seed, false, "init", "-q", "-b", "main")
	WriteFile(t, seed, "README.md", "hello\n")
	CommitAll(t, seed, "initial")
	Git(t, root, false, "clone", "-q", "--bare", seed, remote)
	Git(t, root, false, "clone", "-q", remote, clone)
	return struct{}{}, StandardOrigins
}

var StandardOrigins = []Origin{{Repo: "remote.git", URL: "seed"}, {Repo: filepath.Join("clone", ".git"), URL: "remote.git"}}

func AdvanceOrigin(t *testing.T, remote string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	Git(t, filepath.Dir(other), false, "clone", "-q", remote, other)
	WriteFile(t, other, "new.txt", "new\n")
	head := CommitAll(t, other, "advance")
	Git(t, other, false, "push", "-q", "origin", "main")
	return head
}
