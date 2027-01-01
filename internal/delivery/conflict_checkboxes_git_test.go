package delivery

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/runner"
)

const checkboxHintTitle = "### OpenSpec checkbox resolution"

func TestConflictCheckboxHintProducesExactDocument(t *testing.T) {
	requireProcessTier(t)
	const branch = gittest.Branch
	const base = "# Tasks\r\n\r\n- [X] Already done\r\n- [ ] First  \r\n- [ ] Second\r\n- [ ] Still open  "
	const want = "# Tasks\r\n\r\n- [X] Already done\r\n- [x] First  \r\n- [x] Second\r\n- [ ] Still open  "
	gittest.Isolate(t)
	root := t.TempDir()
	gitFixture(t, root, "init", "-qb", "main")
	gitFixture(t, root, "config", "core.autocrlf", "false")
	gitFixture(t, root, "remote", "add", "origin", "https://github.com/o/r.git")
	writeFixture(t, root, fixtureTasks, base)
	gittest.CommitAll(t, root, "base")
	gitFixture(t, root, "branch", branch)
	writeFixture(t, root, fixtureTasks, strings.Replace(base, "[ ] Second", "[x] Second", 1))
	main := gittest.CommitAll(t, root, "complete second")
	gitFixture(t, root, "update-ref", gittest.OriginMainRef, main)
	dir := t.TempDir()
	gitFixture(t, root, "worktree", "add", "-q", dir, branch)
	writeFixture(t, dir, fixtureTasks, strings.Replace(base, "[ ] First", "[x] First", 1))
	gittest.CommitAll(t, dir, "complete first")

	var index, unresolved string
	coder := &scriptedCoder{step: func(_ int, prompt, dir string) (*runner.CoderResult, error) {
		if got := gitFixture(t, dir, "ls-files", "--stage", "-z"); got != index || readWorkingChecklist(t, dir) != unresolved {
			t.Fatal("planner changed the worktree or index")
		}
		_, hint, ok := strings.Cut(prompt, checkboxHintTitle)
		_, numbers, listed := strings.Cut(hint, "\n- `"+fixtureTasks+"` lines ")
		if !ok || !listed || !strings.Contains(prompt, "git diff --name-only --diff-filter=U") {
			t.Fatalf("missing resolution hint or required repair instructions in %q", prompt)
		}
		stage := readChecklistBlob(t, dir, ":1:"+fixtureTasks)
		if stage != base {
			t.Fatalf("unexpected merge base bytes: %q", stage)
		}
		lines := strings.Split(stage, "\n")
		for _, number := range strings.Fields(numbers) {
			i, err := strconv.Atoi(number)
			if err != nil || i < 1 || i > len(lines) || !strings.HasPrefix(lines[i-1], "- [ ] ") {
				t.Fatalf("invalid line number in hint: %q", number)
			}
			lines[i-1] = strings.Replace(lines[i-1], "[ ]", "[x]", 1)
		}
		writeFixture(t, dir, fixtureTasks, strings.Join(lines, "\n"))
		return &runner.CoderResult{Status: "success", Branch: strPtr(branch), Summary: "resolved checkboxes"}, nil
	}}
	var pushes []string
	r := realRepairer(t, dir, branch, "", gatedCoder{inner: coder, provider: "codex", role: roleConflict}, &pushes)
	begin := r.beginMerge
	r.beginMerge = func(ctx context.Context, provider string, mc git.MergeCheck) (conflictMerge, error) {
		merge, err := begin(ctx, provider, mc)
		if err == nil {
			index = gitFixture(t, dir, "ls-files", "--stage", "-z")
			unresolved = readWorkingChecklist(t, dir)
		}
		return merge, err
	}
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired || coder.calls() != 1 {
		t.Fatalf("gate=%v failure=%s calls=%d", got, r.failure, coder.calls())
	}
	if got := readChecklistBlob(t, dir, "HEAD:"+fixtureTasks); got != want {
		t.Fatalf("resolved document = %q, want %q", got, want)
	}
}

func TestMixedConflictOmitsCheckboxHint(t *testing.T) {
	const branch = gittest.Branch
	const other = "conflict.txt"
	root, _, _ := newTaskRoot(t, branch)
	writeFixture(t, root, other, "feature\n")
	gittest.CommitAll(t, root, "add feature file")
	gitFixture(t, root, "checkout", "-q", "main")
	writeFixture(t, root, other, "main\n")
	main := gittest.CommitAll(t, root, "add main file")
	gitFixture(t, root, "update-ref", gittest.OriginMainRef, main)
	dir := t.TempDir()
	gitFixture(t, root, "worktree", "add", "-q", dir, branch)
	coder := &mergingCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6"), tamper: func(dir string) {
		writeFixture(t, dir, other, "feature\nmain\n")
	}}
	var pushes []string
	r := realRepairer(t, dir, branch, "", coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired || len(coder.prompts) != 1 {
		t.Fatalf("gate=%v failure=%s calls=%d", got, r.failure, len(coder.prompts))
	}
	if strings.Contains(coder.prompts[0], checkboxHintTitle) {
		t.Fatal("supplied a checkbox hint for a mixed conflict")
	}
}

func TestResumedConflictOmitsCheckboxHint(t *testing.T) {
	const branch = gittest.Branch
	dir, _, _ := newAdjacentTaskRepo(t, branch)
	coder := &pausingMergeCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6")}
	var pushes []string
	r := pausedRealRepairer(t, dir, branch, coder, &pushes)
	r.waitProvider = func(context.Context, string) error { return nil }
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired || len(coder.prompts) != 2 {
		t.Fatalf("gate=%v failure=%s calls=%d", got, r.failure, len(coder.prompts))
	}
	if !strings.Contains(coder.prompts[0], checkboxHintTitle) || strings.Contains(coder.prompts[1], checkboxHintTitle) ||
		!strings.Contains(coder.prompts[1], "Resuming after a provider quota pause") {
		t.Fatal("expected the hint only in the initial prompt")
	}
}

func TestConflictCheckboxHintRejectsChangedIndex(t *testing.T) {
	const branch = gittest.Branch
	dir, head, _ := newAdjacentTaskRepo(t, branch)
	coder := &mergingCoder{t: t, branch: branch}
	var pushes []string
	r := realRepairer(t, dir, branch, "", coder, &pushes)
	begin := r.beginMerge
	r.beginMerge = func(ctx context.Context, provider string, mc git.MergeCheck) (conflictMerge, error) {
		merge, err := begin(ctx, provider, mc)
		if err == nil {
			writeFixture(t, dir, fixtureTasks, "staged edit\n")
			gitFixture(t, dir, "add", fixtureTasks)
		}
		return merge, err
	}
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictStateChanged || len(coder.prompts) != 0 {
		t.Fatalf("gate=%v failure=%s calls=%d", got, r.failure, len(coder.prompts))
	}
	if gitFixture(t, dir, "rev-parse", "HEAD") != head || readChecklistBlob(t, dir, ":"+fixtureTasks) != "staged edit\n" {
		t.Fatal("changed merge index or head")
	}
}

func readWorkingChecklist(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, fixtureTasks))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func readChecklistBlob(t *testing.T, dir, spec string) string {
	t.Helper()
	data, err := exec.Command("git", "-C", dir, "show", spec).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
