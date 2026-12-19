package git

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/hostcmd"
)

func TestVerifyConflictResolutionPreservesBothCompletions(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	newHead := f.Resolve(t, gittest.Tasks("3.5", "3.6"))
	if err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, newHead); err != nil {
		t.Fatalf("valid resolution rejected: %v", err)
	}
	got := gittest.Git(t, f.Dir, false, "show", newHead+":"+gittest.TasksPath)
	if !strings.Contains(got, "- [x] 3.5") || !strings.Contains(got, "- [x] 3.6") {
		t.Fatalf("resolution lost a completion:\n%s", got)
	}
}

func TestVerifyConflictResolutionRejectsLostCompletion(t *testing.T) {
	for name, content := range map[string]string{
		"reopen theirs": gittest.Tasks("3.5"),
		"reopen ours":   gittest.Tasks("3.6"),
		"remove theirs": strings.ReplaceAll(gittest.Tasks("3.5", "3.6"), "- [x] 3.6 Task 3.6\n", ""),
		"remove ours":   strings.ReplaceAll(gittest.Tasks("3.5", "3.6"), "- [x] 3.5 Task 3.5\n", ""),
	} {
		t.Run(name, func(t *testing.T) {
			f := gittest.NewTaskFixture(t)
			newHead := f.Resolve(t, content)
			err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, newHead)
			if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "task completions lost") {
				t.Fatalf("err = %v, want lost task completion", err)
			}
		})
	}
}

func TestVerifyConflictResolutionRejectsDeletingUnchangedChecklist(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	gittest.Git(t, f.Dir, true, "merge", "--no-ff", "--no-edit", f.Main)
	gittest.Git(t, f.Dir, false, "rm", "--", gittest.UnchangedTasksPath)
	gittest.WriteFile(t, f.Dir, gittest.TasksPath, gittest.Tasks("3.5", "3.6"))
	newHead := gittest.CommitAll(t, f.Dir, "resolve and delete checklist")

	err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, newHead)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), gittest.UnchangedTasksPath) {
		t.Fatalf("err = %v, want lost task completion in %s", err, gittest.UnchangedTasksPath)
	}
}

func TestVerifyConflictResolutionArchivesChecklist(t *testing.T) {
	const destination = "openspec/changes/archive/2026-12-18-demo/tasks.md"
	const lost = "task completions lost"
	for _, tc := range []struct {
		name, source, target, content                  string
		archivedOnMain, preexisting, activeDirSurvives bool
		secondTarget, wantError                        string
	}{
		{name: "move with an unchecked task", source: gittest.TasksPath, target: destination, content: gittest.Tasks("3.5", "3.6")},
		{name: "date already in name", source: "openspec/changes/2026-12-18-demo/tasks.md", target: destination, content: gittest.Tasks("3.5", "3.6")},
		{name: "main archived first", source: gittest.TasksPath, target: destination, content: gittest.Tasks("3.5", "3.6"), archivedOnMain: true},
		{name: "drop theirs", source: gittest.TasksPath, target: destination, content: gittest.Tasks("3.5"), wantError: lost},
		{name: "drop ours", source: gittest.TasksPath, target: destination, content: gittest.Tasks("3.6"), wantError: lost},
		{name: "different change", source: gittest.TasksPath, target: "openspec/changes/archive/2026-12-18-other/tasks.md", content: gittest.Tasks("3.5", "3.6"), wantError: lost},
		{name: "existing archive", source: gittest.TasksPath, target: destination, content: "# Archived\n" + gittest.Tasks("3.5", "3.6"), preexisting: true, wantError: lost},
		{
			name: "active directory survives", source: gittest.TasksPath, target: destination, content: gittest.Tasks("3.5", "3.6"),
			activeDirSurvives: true, wantError: lost,
		},
		{
			name: "ambiguous archive", source: gittest.TasksPath, target: destination, content: gittest.Tasks("3.5", "3.6"),
			secondTarget: "openspec/changes/archive/2026-12-17-demo/tasks.md", wantError: "multiple archive destinations",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := gittest.NewTaskFixtureAt(t, tc.source)
			if tc.archivedOnMain {
				gittest.Git(t, f.Dir, false, "checkout", "-q", "main")
				gittest.Git(t, f.Dir, false, "rm", "--", tc.source)
				gittest.WriteFile(t, f.Dir, tc.target, gittest.Tasks("3.6"))
				f.Main = gittest.CommitAll(t, f.Dir, "archive on main")
				gittest.Git(t, f.Dir, false, "checkout", "-q", gittest.Branch)
			}
			if tc.preexisting {
				gittest.WriteFile(t, f.Dir, tc.target, gittest.Tasks("3.5", "3.6"))
				f.Head = gittest.CommitAll(t, f.Dir, "add older archive")
			}
			if tc.activeDirSurvives {
				gittest.WriteFile(t, f.Dir, "openspec/changes/demo/proposal.md", "# Proposal\n")
				f.Head = gittest.CommitAll(t, f.Dir, "add active proposal")
			}
			gittest.Git(t, f.Dir, true, "merge", "--no-ff", "--no-edit", f.Main)
			gittest.Git(t, f.Dir, false, "rm", "-f", "--ignore-unmatch", "--", tc.source)
			gittest.WriteFile(t, f.Dir, tc.target, tc.content)
			if tc.secondTarget != "" {
				gittest.WriteFile(t, f.Dir, tc.secondTarget, tc.content)
			}
			newHead := gittest.CommitAll(t, f.Dir, "resolve into archive")

			err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, newHead)
			if tc.wantError != "" {
				if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("err = %v, want unsafe resolution mentioning %q", err, tc.wantError)
				}
			} else if err != nil {
				t.Fatalf("valid archive rejected: %v", err)
			}
		})
	}
}

func TestVerifyConflictResolutionRejectsSymlinkChecklist(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	gittest.Git(t, f.Dir, true, "merge", "--no-ff", "--no-edit", f.Main)
	gittest.WriteFile(t, f.Dir, gittest.TasksPath, "proposal.md")
	target := gittest.Git(t, f.Dir, false, "hash-object", "-w", "--", gittest.TasksPath)
	// Stage the link directly so the fixture works without filesystem symlinks.
	gittest.Git(t, f.Dir, false, "update-index", "--cacheinfo", "120000,"+target+","+gittest.TasksPath)
	gittest.Git(t, f.Dir, false, "commit", "-q", "--no-edit")
	newHead := gittest.Git(t, f.Dir, false, "rev-parse", "HEAD")

	err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, newHead)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "expected a regular checklist file") {
		t.Fatalf("err = %v, want unsafe resolution for a non-regular checklist", err)
	}
}

func TestVerifyConflictResolutionTaskReadFailure(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	newHead := f.Resolve(t, gittest.Tasks("3.5", "3.6"))
	readErr := errors.New("unreadable Git object")
	for _, tc := range []struct {
		name, rev, command string
		err                error
	}{
		{"previous head blob", f.Head, "show", readErr},
		{"base blob", f.Main, "show", readErr},
		{"resolved blob", newHead, "show", readErr},
		{"tree lookup", newHead, "ls-tree", readErr},
		{"command timeout", newHead, "show", errors.Join(hostcmd.ErrTimeout, context.DeadlineExceeded)},
		{"parent cancellation", newHead, "show", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			checker := NewChecker(func(ctx context.Context, dir string, args ...string) (string, error) {
				show := tc.command == "show" && args[0] == "show" && args[1] == tc.rev+":"+gittest.TasksPath
				lookup := tc.command == "ls-tree" && args[0] == "--literal-pathspecs" && args[1] == "ls-tree" &&
					args[len(args)-3] == tc.rev && args[len(args)-1] == gittest.TasksPath
				if show || lookup {
					if errors.Is(tc.err, context.Canceled) {
						cancel()
						return "", nil
					}
					return "", tc.err
				}
				return hostcmd.Git(ctx, dir, args...)
			})
			err := checker.VerifyConflictResolution(ctx, f.Dir, f.Head, f.Main, newHead)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if errors.Is(err, ErrUnsafeResolution) {
				t.Fatalf("read failure wrapped ErrUnsafeResolution: %v", err)
			}
		})
	}
}

func TestVerifyConflictResolutionRejectsMarkers(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	newHead := f.Resolve(t, "<<<<<<< HEAD\n"+gittest.Tasks("3.5")+"=======\n"+gittest.Tasks("3.6")+">>>>>>> main\n")
	err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, newHead)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "conflict markers") {
		t.Fatalf("err = %v, want conflict markers", err)
	}
}

func TestVerifyConflictResolutionRejectsRewrittenHistory(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	// A rebase-like rewrite: start from main and re-apply the change, so the
	// previous published head is not an ancestor and only a force push
	// could publish it.
	gittest.Git(t, f.Dir, false, "checkout", "-q", "-B", gittest.Branch, f.Main)
	gittest.WriteFile(t, f.Dir, gittest.TasksPath, gittest.Tasks("3.5", "3.6"))
	rewritten := gittest.CommitAll(t, f.Dir, "rewritten")
	err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, rewritten)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "previous head") {
		t.Fatalf("err = %v, want rejected rewrite", err)
	}
}

func TestVerifyConflictResolutionRejectsMissingBaseAndUnchangedHead(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	if err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, f.Head); !errors.Is(err, ErrUnsafeResolution) {
		t.Fatalf("unchanged head: err = %v", err)
	}
	gittest.WriteFile(t, f.Dir, "more.go", "package demo\n")
	onlyOurs := gittest.CommitAll(t, f.Dir, "more work without merging main")
	err := VerifyConflictResolution(context.Background(), f.Dir, f.Head, f.Main, onlyOurs)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "origin/main") {
		t.Fatalf("err = %v, want missing origin/main", err)
	}
}

func TestConflictMarkerFiles(t *testing.T) {
	diff := "diff --git a/x.go b/x.go\n+++ b/x.go\n+\t\"<<<<<<< not at line start\"\n" +
		"diff --git a/y.md b/y.md\n+++ b/y.md\n+>>>>>>> main\n+=======\n"
	if got := conflictMarkerFiles(diff); len(got) != 1 || got[0] != "y.md" {
		t.Fatalf("files = %v, want [y.md]", got)
	}
}
