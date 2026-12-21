package delivery

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const baselineAssignment = "Review the local changes."
const baselineTail = "func InWindow(n, end int) bool { return n <= end }"

// generateHeadlessFixture seeds the same two defects at each size. Measuring
// the small version accounts for Git headers, rules and assignment overhead.
func generateHeadlessFixture(t *testing.T, size int) string {
	t.Helper()
	dir := t.TempDir()
	reviewFixture(t, dir)
	reviewGit(t, dir, "config", "core.abbrev", "12")
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("interval.go", "package interval\nimport \"time\"\nfunc FromSeconds(n int) time.Duration { return time.Duration(n)*time.Second }\n")
	write("load.go", "package interval\nimport \"time\"\nfunc Load(milliseconds int) time.Duration { return FromSeconds(milliseconds) }\n")
	write("window.go", "package interval\n// InWindow reports whether n is below the exclusive end.\n"+baselineTail+"\n")
	rows := size / 80
	write("values.csv", strings.Repeat("1,\n", rows))
	reviewGit(t, dir, "add", ".")
	reviewGit(t, dir, "commit", "-qm", "seed review defects")

	small, err := agyReviewPrompt(context.Background(), dir, baselineAssignment, "")
	if err != nil {
		t.Fatal(err)
	}
	padding := size - len(small)
	var csv strings.Builder
	for i := 0; i < rows; i++ {
		width := padding / rows
		if i < padding%rows {
			width++
		}
		fmt.Fprintf(&csv, "1,%s\n", strings.Repeat("x", width))
	}
	write("values.csv", csv.String())
	reviewGit(t, dir, "commit", "--amend", "-qam", "seed review defects")

	return dir
}

func TestAgyHeadlessCollectionBaseline(t *testing.T) {
	for _, size := range []int{12<<10 - 1, 12 << 10, 12<<10 + 1, 120<<10 - 1, 120 << 10, 120<<10 + 1,
		1<<20 - 1, 1 << 20, 1<<20 + 1, 1280<<10 - 1, 1280 << 10, 1280<<10 + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			dir := generateHeadlessFixture(t, size)

			cmd := exec.Command("git", "diff", "--no-color", "origin/main...HEAD")
			cmd.Dir = dir
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			patch := string(out)
			lastHunk := strings.LastIndex(patch, "\n@@")
			tailAt := strings.Index(patch, "+"+baselineTail)
			if lastHunk < 0 || tailAt < lastHunk || (size >= 1280<<10-1 && tailAt <= 1<<20) {
				t.Fatalf("misplaced tail defect at byte %d, last hunk at %d", tailAt, lastHunk)
			}
			for _, line := range []string{"+func FromSeconds(n int)", "return FromSeconds(milliseconds)"} {
				if !strings.Contains(patch, line) {
					t.Fatalf("missing cross-file evidence %q", line)
				}
			}
			prompt, err := agyReviewPrompt(context.Background(), dir, baselineAssignment, "")
			if size > 1<<20 {
				if err == nil || !strings.Contains(err.Error(), "context exceeds 1048576 bytes") || prompt != "" {
					t.Fatalf("expected collection failure, got %d bytes, %v", len(prompt), err)
				}
				return
			}
			if err != nil || len(prompt) != size || !strings.Contains(prompt, patch) {
				t.Fatalf("expected complete patch in %d bytes, got %d bytes, %v", size, len(prompt), err)
			}
		})
	}
}
