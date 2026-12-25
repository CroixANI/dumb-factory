package delivery

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/runner"
)

const collisionBranch = "work/issue-70-x"

const collisionPRURL = "https://github.com/o/r/pull/70"

type fileSet map[string]string

type editingCoder struct {
	t     *testing.T
	edits []func(dir string)
	runs  int
}

func (c *editingCoder) Run(_ context.Context, _, dir string) (*runner.CoderResult, error) {
	c.t.Helper()
	if c.runs >= len(c.edits) {
		c.t.Fatalf("unexpected coder run %d", c.runs+1)
	}
	c.edits[c.runs](dir)
	c.runs++
	return &runner.CoderResult{Status: "success", Branch: strPtr(collisionBranch), Summary: "merged main"}, nil
}

func applyFiles(t *testing.T, dir string, files fileSet) {
	t.Helper()
	for path, content := range files {
		if content == "" {
			removeFixture(t, dir, path)
			continue
		}
		writeFixture(t, dir, path, content)
	}
}

func removeFixture(t *testing.T, dir, path string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, path)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func commitFixture(t *testing.T, dir, message string) string {
	t.Helper()
	gitFixture(t, dir, "add", "-A", "-f")
	gitFixture(t, dir, "commit", "-q", "-m", message)
	return gitFixture(t, dir, "rev-parse", "HEAD")
}

func newCollision(t *testing.T, base, ours, theirs fileSet) (dir, head, main string) {
	t.Helper()
	root, _, _ := newTaskRoot(t, "fixture/unused")
	gitFixture(t, root, "checkout", "-q", "main")
	applyFiles(t, root, base)
	commitFixture(t, root, "shared base")
	gitFixture(t, root, "checkout", "-q", "-b", collisionBranch)
	applyFiles(t, root, ours)
	head = commitFixture(t, root, "our slot")
	gitFixture(t, root, "checkout", "-q", "main")
	applyFiles(t, root, theirs)
	main = commitFixture(t, root, "their slot")
	gitFixture(t, root, "update-ref", "refs/remotes/origin/main", main)
	gitFixture(t, root, "checkout", "-q", "--detach")
	dir = t.TempDir()
	gitFixture(t, root, "worktree", "add", "-q", dir, collisionBranch)
	return dir, head, main
}

func mergeFiles(base fileSet, extra fileSet) fileSet {
	merged := fileSet{}
	for _, files := range []fileSet{base, extra} {
		for path, content := range files {
			merged[path] = content
		}
	}
	return merged
}

func compiles(t *testing.T, dir string) bool {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("Go files = %v, %v", paths, err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return false
		}
		files = append(files, file)
	}
	_, err = new(types.Config).Check("demo", fset, files, nil)
	return err == nil
}

const cycleBase = `package demo

func observe(run int) int {
	c := run
	c++
	return c
}

func spacer() int {
	return 0
}

func delivered(run int) int {
	d := run
	d++
	return d
}
`

func TestSemanticMergeBreakageRepaired(t *testing.T) {
	text := func(s string) fileSet { return fileSet{"shared.txt": s} }
	for _, tc := range []struct {
		name               string
		base, ours, theirs fileSet
		fix                fileSet
	}{
		{
			name:   "file changed by both slots",
			base:   fileSet{"cycle.go": cycleBase},
			ours:   fileSet{"cycle.go": strings.Replace(cycleBase, "\td++\n\treturn d\n", "\td++\n\td += spacer()\n\treturn d\n", 1)},
			theirs: fileSet{"cycle.go": strings.ReplaceAll(cycleBase, "func spacer()", "func gap()")},
			fix: fileSet{"cycle.go": strings.Replace(strings.ReplaceAll(cycleBase, "func spacer()", "func gap()"),
				"\td++\n\treturn d\n", "\td++\n\td += gap()\n\treturn d\n", 1)},
		},
		{
			name:   "new caller in our slot",
			base:   fileSet{"cycle.go": cycleBase},
			ours:   fileSet{"caller.go": "package demo\n\nvar gapSize = spacer()\n"},
			theirs: fileSet{"cycle.go": strings.ReplaceAll(cycleBase, "func spacer()", "func gap()")},
			fix:    fileSet{"caller.go": "package demo\n\nvar gapSize = gap()\n"},
		},
		{
			name:   "new caller in their slot",
			base:   fileSet{"cycle.go": cycleBase},
			ours:   fileSet{"cycle.go": strings.ReplaceAll(cycleBase, "func spacer()", "func gap()")},
			theirs: fileSet{"caller.go": "package demo\n\nvar gapSize = spacer()\n"},
			fix:    fileSet{"caller.go": "package demo\n\nvar gapSize = gap()\n"},
		},
		{
			name:   "same helper added in two files",
			base:   fileSet{"cycle.go": cycleBase},
			ours:   fileSet{"ours.go": "package demo\n\nfunc clamp() int { return 1 }\n\nvar a = clamp()\n"},
			theirs: fileSet{"theirs.go": "package demo\n\nfunc clamp() int { return 1 }\n\nvar b = clamp()\n"},
			fix:    fileSet{"ours.go": "package demo\n\nvar a = clamp()\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, head, main := newCollision(t, mergeFiles(tc.base, text("base\n")), mergeFiles(tc.ours, text("ours\n")), mergeFiles(tc.theirs, text("theirs\n")))
			coder := &editingCoder{t: t, edits: []func(string){func(dir string) {
				if got := gitFixture(t, dir, "diff", "--name-only", "--diff-filter=U"); got != "shared.txt" {
					t.Fatalf("conflicted files = %q", got)
				}
				if compiles(t, dir) {
					t.Fatal("automatic merge compiles; the scenario is not reproduced")
				}
				applyFiles(t, dir, mergeFiles(tc.fix, text("ours and theirs\n")))
			}}}
			var pushes []string
			r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
			if got := r.ensureClean(context.Background(), nil); got != gateRepaired || len(pushes) != 1 || r.repairs != 1 {
				t.Fatalf("gate = %v (%s), pushes = %v, repairs = %d", got, r.failure, pushes, r.repairs)
			}
			if parents := gitFixture(t, dir, "show", "-s", "--format=%P", "HEAD"); parents != head+" "+main {
				t.Fatalf("parents = %s", parents)
			}
			for path := range tc.fix {
				if message := gitFixture(t, dir, "show", "-s", "--format=%B", "HEAD"); !strings.Contains(message, `- "`+path+`"`) ||
					!strings.HasSuffix(message, "Co-Authored-By: Codex <noreply@openai.com>") {
					t.Fatalf("merge message = %q", message)
				}
			}
			if !compiles(t, dir) || gitFixture(t, dir, "status", "--porcelain") != "" {
				t.Fatal("committed merge is broken or incomplete")
			}
		})
	}
}

func TestCleanlyMergedFileProtection(t *testing.T) {
	const completed = "openspec/changes/other/tasks.md"
	base := fileSet{"shared.txt": "base\n", "untouched.txt": "base\n", "merged.txt": "base\n"}
	const workflow = ".github/workflows/ci.yml"
	both := strings.Repeat("line\n", 9)
	base["both.txt"] = "a\n" + both + "b\n"
	base[workflow] = "base\n"
	ours := fileSet{"shared.txt": "ours\n", "mine.txt": "mine\n", "both.txt": "ours\n" + both + "b\n", ".env.example": "A=1\n", completed: fixtureTaskList("3.5")}
	theirs := fileSet{"shared.txt": "theirs\n", "merged.txt": "theirs\n", "both.txt": "a\n" + both + "theirs\n", workflow: "theirs\n"}
	base["mine.txt"] = "base\n"
	for _, tc := range []struct {
		name   string
		edit   func(t *testing.T, dir string)
		reason escalationReason
	}{
		{"file neither slot changed", func(t *testing.T, dir string) { writeFixture(t, dir, "untouched.txt", "edited\n") }, conflictEditsRejected},
		{"our change reverted", func(t *testing.T, dir string) { writeFixture(t, dir, "mine.txt", "base\n") }, conflictEditsRejected},
		{"their change reverted", func(t *testing.T, dir string) { writeFixture(t, dir, "merged.txt", "base\n") }, conflictEditsRejected},
		{"their workflow change reverted", func(t *testing.T, dir string) { writeFixture(t, dir, workflow, "base\n") }, conflictEditsRejected},
		{"only our side kept", func(t *testing.T, dir string) { writeFixture(t, dir, "both.txt", ours["both.txt"]) }, conflictEditsRejected},
		{"only their side kept", func(t *testing.T, dir string) { writeFixture(t, dir, "both.txt", theirs["both.txt"]) }, conflictEditsRejected},
		{"both sides reverted", func(t *testing.T, dir string) { writeFixture(t, dir, "both.txt", base["both.txt"]) }, conflictEditsRejected},
		{"new file", func(t *testing.T, dir string) { writeFixture(t, dir, "extra.txt", "new\n") }, conflictEditsRejected},
		{"deletion", func(t *testing.T, dir string) { removeFixture(t, dir, "merged.txt") }, conflictEditsRejected},
		{"protected path", func(t *testing.T, dir string) { writeFixture(t, dir, ".env.example", "A=2\n") }, conflictEditsRejected},
		{"symlink", func(t *testing.T, dir string) {
			removeFixture(t, dir, "merged.txt")
			if err := os.Symlink("shared.txt", filepath.Join(dir, "merged.txt")); err != nil {
				t.Skip(err)
			}
		}, conflictEditsRejected},
		{"executable bit", func(t *testing.T, dir string) {
			if runtime.GOOS == "windows" {
				t.Skip("no executable bit")
			}
			if err := os.Chmod(filepath.Join(dir, "merged.txt"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, conflictEditsRejected},
		{"staged edit", func(t *testing.T, dir string) {
			writeFixture(t, dir, "merged.txt", "edited\n")
			gitFixture(t, dir, "add", "merged.txt")
		}, conflictStateChanged},
		{"lost completion", func(t *testing.T, dir string) { writeFixture(t, dir, completed, fixtureTaskList()) }, conflictVerifyRejected},
		{"conflict marker", func(t *testing.T, dir string) { writeFixture(t, dir, "merged.txt", "<<<<<<< HEAD\n") }, conflictVerifyRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, head, _ := newCollision(t, base, ours, theirs)
			coder := &editingCoder{t: t, edits: []func(string){func(dir string) {
				writeFixture(t, dir, "shared.txt", "ours and theirs\n")
				tc.edit(t, dir)
			}}}
			var pushes []string
			r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
			if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != tc.reason || len(pushes) != 0 {
				t.Fatalf("gate = %v (%s), pushes = %v, want %s", got, r.failure, pushes, tc.reason)
			}
			if tc.reason != conflictVerifyRejected && gitFixture(t, dir, "rev-parse", "HEAD") != head {
				t.Fatal("host committed rejected edits")
			}
			if data, err := os.ReadFile(filepath.Join(dir, "shared.txt")); err != nil || string(data) != "ours and theirs\n" {
				t.Fatalf("lost the retained resolution: %q, %v", data, err)
			}
		})
	}
}

func TestStructuralConflictsRepaired(t *testing.T) {
	long := strings.Repeat("line\n", 20)
	for _, tc := range []struct {
		name               string
		base, ours, theirs fileSet
		resolve, want      fileSet
	}{
		{
			name: "add and add",
			base: fileSet{"a.txt": "a\n"}, ours: fileSet{"new.txt": "ours\n"}, theirs: fileSet{"new.txt": "theirs\n"},
			resolve: fileSet{"new.txt": "both\n"}, want: fileSet{"new.txt": "both"},
		},
		{
			name: "our edit and their deletion moved into a file they added",
			base: fileSet{"old.txt": "one\ntwo\n"}, ours: fileSet{"old.txt": "one\ntwo\nours\n"},
			theirs:  fileSet{"old.txt": "", "new.txt": "rewritten elsewhere\n"},
			resolve: fileSet{"old.txt": "", "new.txt": "rewritten elsewhere\nours\n"},
			want:    fileSet{"old.txt": "", "new.txt": "rewritten elsewhere\nours"},
		},
		{
			name: "our deletion and their edit kept",
			base: fileSet{"old.txt": "one\n"}, ours: fileSet{"old.txt": ""}, theirs: fileSet{"old.txt": "one\ntheirs\n"},
			resolve: fileSet{"old.txt": "one\ntheirs\n"}, want: fileSet{"old.txt": "one\ntheirs"},
		},
		{
			name: "rename and conflicting edit",
			base: fileSet{"old.txt": long + "tail\n"}, ours: fileSet{"old.txt": "", "moved.txt": long + "ours\n"},
			theirs:  fileSet{"old.txt": long + "theirs\n"},
			resolve: fileSet{"moved.txt": long + "both\n"}, want: fileSet{"old.txt": "", "moved.txt": strings.TrimSpace(long + "both")},
		},
		{
			name: "two renames",
			base: fileSet{"old.txt": long}, ours: fileSet{"old.txt": "", "ours.txt": long}, theirs: fileSet{"old.txt": "", "theirs.txt": long},
			resolve: fileSet{"ours.txt": ""}, want: fileSet{"old.txt": "", "ours.txt": "", "theirs.txt": strings.TrimSpace(long)},
		},
		{
			name: "rename and deletion",
			base: fileSet{"old.txt": long}, ours: fileSet{"old.txt": "", "moved.txt": long}, theirs: fileSet{"old.txt": ""},
			resolve: fileSet{"moved.txt": long + "kept\n"}, want: fileSet{"moved.txt": long + "kept"},
		},
		{
			name: "new file in a directory they renamed",
			base: fileSet{"pkg/a.txt": long, "pkg/b.txt": long + "b\n"}, ours: fileSet{"pkg/new.txt": "ours\n"},
			theirs:  fileSet{"pkg/a.txt": "", "pkg/b.txt": "", "lib/a.txt": long, "lib/b.txt": long + "b\n"},
			resolve: fileSet{"lib/new.txt": "ours\n"}, want: fileSet{"pkg/new.txt": "", "lib/new.txt": "ours"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _, _ := newCollision(t, tc.base, tc.ours, tc.theirs)
			coder := &editingCoder{t: t, edits: []func(string){func(dir string) { applyFiles(t, dir, tc.resolve) }}}
			var pushes []string
			r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
			if got := r.ensureClean(context.Background(), nil); got != gateRepaired || len(pushes) != 1 {
				t.Fatalf("gate = %v (%s), pushes = %v", got, r.failure, pushes)
			}
			for path, want := range tc.want {
				got, err := gitFixtureErr(dir, "show", "HEAD:"+path)
				if (want == "") != (err != nil) || got != want {
					t.Errorf("%s = %q, %v; want %q", path, got, err, want)
				}
			}
		})
	}
}

func TestFileAndDirectoryConflict(t *testing.T) {
	dir, head, _ := newCollision(t, fileSet{"a.txt": "a\n"}, fileSet{"item": "ours\n"}, fileSet{"item/part.txt": "theirs\n"})
	coder := &editingCoder{t: t, edits: []func(string){func(dir string) {
		removeFixture(t, dir, "item~HEAD")
		writeFixture(t, dir, "item/part.txt", "theirs\nours\n")
	}}}
	var pushes []string
	r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s)", got, r.failure)
	}
	if got := gitFixture(t, dir, "show", "HEAD:item/part.txt"); got != "theirs\nours" || head == gitFixture(t, dir, "rev-parse", "HEAD") {
		t.Fatalf("resolution = %q", got)
	}
}

func TestMainMovesDuringRepeatedRepairs(t *testing.T) {
	dir, _, main := newCollision(t, fileSet{"shared.txt": "base\n"}, fileSet{"shared.txt": "ours\n"}, fileSet{"shared.txt": "theirs 1\n"})
	advance := func(content string) {
		mover := t.TempDir()
		gitFixture(t, dir, "worktree", "add", "-q", "--detach", mover, main)
		writeFixture(t, mover, "shared.txt", content)
		main = commitFixture(t, mover, "another slot")
		gitFixture(t, dir, "update-ref", "refs/remotes/origin/main", main)
	}
	coder := &editingCoder{t: t, edits: []func(string){
		func(dir string) {
			writeFixture(t, dir, "shared.txt", "ours, 1\n")
			advance("theirs 2\n")
		},
		func(dir string) { writeFixture(t, dir, "shared.txt", "ours, 1, 2\n") },
		func(dir string) {
			writeFixture(t, dir, "shared.txt", "ours, 1, 2, 3\n")
			advance("theirs 4\n")
		},
	}}
	var pushes []string
	r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired || r.repairs != 2 || len(pushes) != 2 {
		t.Fatalf("gate = %v (%s), repairs = %d, pushes = %v", got, r.failure, r.repairs, pushes)
	}
	if _, err := gitFixtureErr(dir, "merge-base", "--is-ancestor", main, "HEAD"); err != nil {
		t.Fatal("the last resolution misses the current main")
	}
	advance("theirs 3\n")
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictRepairsExhausted || coder.runs != maxConflictRepairs {
		t.Fatalf("gate = %v (%s), coder runs = %d, want an exhausted budget", got, r.failure, coder.runs)
	}
}

func TestCleanlyMergedEditsSurviveQuotaPause(t *testing.T) {
	dir, _, _ := newCollision(t, fileSet{"shared.txt": "base\n", "merged.txt": "base\n"},
		fileSet{"shared.txt": "ours\n"}, fileSet{"shared.txt": "theirs\n", "merged.txt": "theirs\n"})
	runs := 0
	coder := coderFunc(func(_ context.Context, _, dir string) (*runner.CoderResult, error) {
		runs++
		if runs == 1 {
			writeFixture(t, dir, "merged.txt", "adjusted\n")
			return nil, quotaErr(time.Time{})
		}
		writeFixture(t, dir, "shared.txt", "both\n")
		return &runner.CoderResult{Status: "success", Branch: strPtr(collisionBranch)}, nil
	})
	var pushes []string
	r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
	r.waitProvider = func(context.Context, string) error { return nil }
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired || runs != 2 || r.repairs != 1 {
		t.Fatalf("gate = %v (%s), runs = %d, repairs = %d", got, r.failure, runs, r.repairs)
	}
	if got := gitFixture(t, dir, "show", "HEAD:merged.txt"); got != "adjusted" {
		t.Fatalf("merged.txt = %q", got)
	}
}

func TestMergeFailureReasons(t *testing.T) {
	r := &conflictRepairer{logger: discardLogger()}
	for _, tc := range []struct {
		err     error
		started bool
		want    escalationReason
	}{
		{git.ErrUnsafeResolution, false, conflictCheckoutNotReady},
		{git.ErrRejectedEdits, false, conflictCheckoutNotReady},
		{git.ErrUnsafeResolution, true, conflictStateChanged},
		{git.ErrRejectedEdits, true, conflictEditsRejected},
		{git.ErrUnsupportedConflict, false, conflictUnsupported},
		{os.ErrPermission, true, conflictMergeFailed},
	} {
		if got := r.mergeFailure(context.Background(), tc.started, tc.err); got != gateFailed || r.failure != tc.want {
			t.Errorf("mergeFailure(%v, %v) = %s, want %s", tc.started, tc.err, r.failure, tc.want)
		}
	}
}

func TestRejectedEditFoundOnResume(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(dir string)
		want escalationReason
	}{
		{"unrelated file", func(dir string) { writeFixture(t, dir, "untouched.txt", "edited\n") }, conflictEditsRejected},
		{"detached HEAD", func(dir string) { gitFixture(t, dir, "update-ref", "--no-deref", "HEAD", "HEAD") }, conflictStateChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _, _ := newCollision(t, fileSet{"shared.txt": "base\n", "untouched.txt": "base\n"}, fileSet{"shared.txt": "ours\n"}, fileSet{"shared.txt": "theirs\n"})
			runs := 0
			coder := coderFunc(func(_ context.Context, _, dir string) (*runner.CoderResult, error) {
				runs++
				tc.edit(dir)
				return nil, quotaErr(time.Time{})
			})
			var pushes []string
			r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
			r.waitProvider = func(context.Context, string) error { return nil }
			if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != tc.want || runs != 1 || len(pushes) != 0 {
				t.Fatalf("gate = %v (%s), runs = %d, pushes = %v", got, r.failure, runs, pushes)
			}
		})
	}
}

func TestNewlyUntrackedArtifactStopsBeforeCoder(t *testing.T) {
	dir, _, _ := newCollision(t, fileSet{"shared.txt": "base\n", ".gitignore": "artifact\n"}, fileSet{"shared.txt": "ours\n"},
		fileSet{"shared.txt": "theirs\n", ".gitignore": "other\n"})
	writeFixture(t, dir, "artifact", "build output\n")
	coder := &editingCoder{t: t}
	var pushes []string
	r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictCheckoutNotReady || coder.runs != 0 {
		t.Fatalf("gate = %v (%s), coder runs = %d", got, r.failure, coder.runs)
	}
}

func TestUnsupportedConflictsStopBeforeCoder(t *testing.T) {
	stopsBeforeCoder := func(t *testing.T, dir, head string) {
		t.Helper()
		coder := &editingCoder{t: t}
		var pushes []string
		r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
		if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictUnsupported || coder.runs != 0 {
			t.Fatalf("gate = %v (%s), coder runs = %d", got, r.failure, coder.runs)
		}
		assertReusableConflictCheckout(t, dir, collisionBranch, head)
	}
	t.Run("more than 512 files", func(t *testing.T) {
		ours, theirs := fileSet{}, fileSet{}
		for i := 0; i < 513; i++ {
			path := fmt.Sprintf("many/%d.txt", i)
			ours[path], theirs[path] = "ours\n", "theirs\n"
		}
		dir, head, _ := newCollision(t, fileSet{"a.txt": "a\n"}, ours, theirs)
		stopsBeforeCoder(t, dir, head)
	})
	t.Run("submodule", func(t *testing.T) {
		dir, base, _ := newCollision(t, fileSet{"a.txt": "a\n"}, fileSet{"b.txt": "b\n"}, fileSet{"c.txt": "c\n"})
		link := func(commit string) string {
			gitFixture(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+commit+",module")
			gitFixture(t, dir, "commit", "-q", "-m", "set module")
			return gitFixture(t, dir, "rev-parse", "HEAD")
		}
		theirs := link(strings.Repeat("1", 40))
		gitFixture(t, dir, "reset", "-q", "--hard", base)
		head := link(strings.Repeat("2", 40))
		gitFixture(t, dir, "update-ref", "refs/remotes/origin/main", theirs)
		if err := os.MkdirAll(filepath.Join(dir, "module"), 0o750); err != nil {
			t.Fatal(err)
		}
		stopsBeforeCoder(t, dir, head)
	})
}

func TestReviewContextNamesAdjustedFiles(t *testing.T) {
	dir, _, _ := newCollision(t, fileSet{"shared.txt": "base\n", "AGENTS.md": "rules\n", "openspec/config.yaml": "schema: x\n"},
		fileSet{"shared.txt": "ours\n", "mine.txt": "mine\n"}, fileSet{"shared.txt": "theirs\n"})
	coder := &editingCoder{t: t, edits: []func(string){func(dir string) {
		applyFiles(t, dir, fileSet{"shared.txt": "both\n", "mine.txt": "adjusted\n"})
	}}}
	var pushes []string
	r := realRepairer(t, dir, collisionBranch, collisionPRURL, coder, &pushes)
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s)", got, r.failure)
	}
	prompt, err := agyReviewPrompt(context.Background(), dir, "review", "")
	if err != nil || !strings.Contains(prompt, `- "mine.txt"`) {
		t.Fatalf("review context misses the adjusted file: %v", err)
	}
}
