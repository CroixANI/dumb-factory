package git

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/git/gittest"
)

func TestTaskCompletionLines(t *testing.T) {
	t.Parallel()
	const base = "# Tasks\n\n- [ ] First\n- [ ] Second\n- [X] Complete\n"
	head := strings.Replace(base, "- [ ] First", "- [x] First", 1)
	main := strings.Replace(base, "- [ ] Second", "- [x] Second", 1)
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	noFinalNewline := func(s string) string { return strings.TrimSuffix(s, "\n") }
	tests := []struct {
		name             string
		base, head, main string
		want             []int
	}{
		{"adjacent", base, head, main, []int{3, 4}},
		{"CRLF", crlf(base), crlf(head), crlf(main), []int{3, 4}},
		{"no final newline", noFinalNewline(base), noFinalNewline(head), noFinalNewline(main), []int{3, 4}},
		{"uppercase completion", base, strings.Replace(head, "[x] First", "[X] First", 1), main, []int{3, 4}},
		{"different line endings", base, crlf(head), main, nil},
		{"lost final newline", base, noFinalNewline(head), main, nil},
		{"edited heading", base, strings.Replace(head, "Tasks", "Checklist", 1), main, nil},
		{"edited task", base, strings.Replace(head, "First", "New first", 1), main, nil},
		{"reordered tasks", base, "# Tasks\n\n- [ ] Second\n- [x] First\n- [X] Complete\n", main, nil},
		{"unchecked reversal", base, strings.Replace(head, "[X] Complete", "[ ] Complete", 1), main, nil},
		{"changed existing marker", base, strings.Replace(head, "[X] Complete", "[x] Complete", 1), main, nil},
		{"duplicate texts", base + "* [ ] First \n", head + "* [ ] First \n", main + "* [ ] First \n", nil},
		{"fenced example", base + "```md\n- [ ] Example\n```\n", head + "```md\n- [ ] Example\n```\n", main + "```md\n- [ ] Example\n```\n", nil},
		{"HTML example", "<!--\n" + base + "-->\n", "<!--\n" + head + "-->\n", "<!--\n" + main + "-->\n", nil},
		{"nested checklist", base + "  - [ ] Nested\n", head + "  - [ ] Nested\n", main + "  - [ ] Nested\n", nil},
		{"ordered checklist", base + "1. [ ] Ordered\n", head + "1. [ ] Ordered\n", main + "1. [ ] Ordered\n", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := taskCompletionLines(tt.base, tt.head, tt.main); !slices.Equal(got, tt.want) {
				t.Fatalf("lines = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReadTaskBlobsRejectsOversizedBlob(t *testing.T) {
	t.Parallel()
	gittest.Isolate(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	gittest.WriteFile(t, dir, "tasks.md", strings.Repeat("a", maxTaskBlobBytes+1))
	oid := runGit(t, dir, "hash-object", "-w", "tasks.md")
	if _, err := readTaskBlobs(context.Background(), dir, [3]string{oid, oid, oid}); err == nil {
		t.Fatal("read an oversized checklist blob")
	}
}

func TestTaskCompletionLineLimit(t *testing.T) {
	t.Parallel()
	base, head, main := alternatingTaskCompletions(maxTaskResolutionLines + 1)
	if got := taskCompletionLines(base, head, main); got != nil {
		t.Fatalf("oversized hint = %v", got)
	}
}

func alternatingTaskCompletions(count int) (string, string, string) {
	var base, head, main strings.Builder
	for i := 0; i < count; i++ {
		fmt.Fprintf(&base, "- [ ] Task %d\n", i)
		fmt.Fprintf(&head, "- [%c] Task %d\n", "x "[i%2], i)
		fmt.Fprintf(&main, "- [%c] Task %d\n", " x"[i%2], i)
	}
	return base.String(), head.String(), main.String()
}

func TestPlanTaskResolutionsTotalLineLimit(t *testing.T) {
	t.Parallel()
	const secondPath = "openspec/changes/other/tasks.md"
	for _, tt := range []struct {
		name        string
		secondLines int
		wantPlan    bool
	}{
		{"below limit", 61, true},
		{"at limit", 62, true},
		{"over limit", 63, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gittest.Isolate(t)
			root := t.TempDir()
			runGit(t, root, "init", "-qb", "main")
			runGit(t, root, "remote", "add", "origin", "https://github.com/o/r.git")
			base, head, main := alternatingTaskCompletions(tt.secondLines)
			gittest.WriteFile(t, root, gittest.TasksPath, gittest.Tasks())
			gittest.WriteFile(t, root, secondPath, base)
			gittest.CommitAll(t, root, "base")

			dir := t.TempDir()
			runGit(t, root, "worktree", "add", "-qb", gittest.Branch, dir)
			t.Cleanup(func() { runGit(t, root, "worktree", "remove", dir) })
			gittest.WriteFile(t, dir, gittest.TasksPath, gittest.Tasks("3.5"))
			gittest.WriteFile(t, dir, secondPath, head)
			headSHA := gittest.CommitAll(t, dir, "complete feature tasks")

			gittest.WriteFile(t, root, gittest.TasksPath, gittest.Tasks("3.6"))
			gittest.WriteFile(t, root, secondPath, main)
			mainSHA := gittest.CommitAll(t, root, "complete main tasks")

			ctx := context.Background()
			m := newTestManager(t, root)
			merge, err := m.BeginConflict(ctx, dir, "o/r", gittest.Branch, "claude",
				MergeCheck{HeadSHA: headSHA, BaseSHA: mainSHA, Conflict: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := merge.AbortUntouched(); err != nil {
					t.Error(err)
				}
			})
			if want := []string{gittest.TasksPath, secondPath}; !slices.Equal(merge.files, want) {
				t.Fatalf("conflicted paths = %v, want %v", merge.files, want)
			}
			plans, err := merge.PlanTaskResolutions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !tt.wantPlan {
				if plans != nil {
					t.Fatalf("oversized plan = %v", plans)
				}
				return
			}
			secondLines := make([]int, tt.secondLines)
			for i := range secondLines {
				secondLines[i] = i + 1
			}
			want := []TaskResolution{
				{Path: gittest.TasksPath, Lines: []int{5, 6}},
				{Path: secondPath, Lines: secondLines},
			}
			if !slices.EqualFunc(plans, want, func(got, want TaskResolution) bool {
				return got.Path == want.Path && slices.Equal(got.Lines, want.Lines)
			}) {
				t.Fatalf("plan = %v, want %v", plans, want)
			}
		})
	}
}

func TestTaskConflictStages(t *testing.T) {
	t.Parallel()
	const path = "openspec/changes/demo/tasks.md"
	first, second, third := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	entry := func(mode, oid, stage, path string) string {
		return "M " + mode + " " + oid + " " + stage + "\t" + path + "\x00"
	}
	base, head, main := entry("100644", first, "1", path), entry("100644", second, "2", path), entry("100644", third, "3", path)
	index := base + head + main
	if got := taskStages([]string{path}, index)[path].blobs; got != [3]string{first, second, third} {
		t.Fatalf("selected blobs = %v", got)
	}
	var paths []string
	var multiIndex strings.Builder
	for i := 1; i <= 9; i++ {
		path := fmt.Sprintf("openspec/changes/demo-%d/tasks.md", i)
		paths = append(paths, path)
		multiIndex.WriteString(entry("100644", first, "1", path))
		multiIndex.WriteString(entry("100644", second, "2", path))
		multiIndex.WriteString(entry("100644", third, "3", path))
	}
	for _, tt := range []struct {
		name  string
		paths []string
		index string
	}{
		{"missing stage", []string{path}, head + main},
		{"duplicate stage", []string{path}, index + main},
		{"mode change", []string{path}, base + head + strings.Replace(main, "100644", "100755", 1)},
		{"symlink", []string{path}, strings.ReplaceAll(index, "100644", "120000")},
		{"archive", []string{"openspec/changes/archive/tasks.md"}, strings.ReplaceAll(index, "/demo/", "/archive/")},
		{"nested", []string{"openspec/changes/demo/docs/tasks.md"}, strings.ReplaceAll(index, "/demo/", "/demo/docs/")},
		{"Markdown path", []string{"openspec/changes/de`mo/tasks.md"}, strings.ReplaceAll(index, "/demo/", "/de`mo/")},
		{"mixed files", []string{path, "README.md"}, index + entry("100644", first, "1", "README.md")},
		{"over file limit", paths, multiIndex.String()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := taskStages(tt.paths, tt.index); got != nil {
				t.Fatalf("selected unsupported stages: %v", got)
			}
		})
	}
}
