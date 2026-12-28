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
	var base, head, main strings.Builder
	for i := 0; i <= maxTaskResolutionLines; i++ {
		fmt.Fprintf(&base, "- [ ] Task %d\n", i)
		fmt.Fprintf(&head, "- [%c] Task %d\n", "x "[i%2], i)
		fmt.Fprintf(&main, "- [%c] Task %d\n", " x"[i%2], i)
	}
	if got := taskCompletionLines(base.String(), head.String(), main.String()); got != nil {
		t.Fatalf("oversized hint = %v", got)
	}
}

func TestTaskConflictStages(t *testing.T) {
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
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := taskStages(tt.paths, tt.index); got != nil {
				t.Fatalf("selected unsupported stages: %v", got)
			}
		})
	}
}
