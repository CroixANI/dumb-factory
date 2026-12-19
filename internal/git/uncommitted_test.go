package git

import (
	"context"
	"errors"
	"testing"

	"dumb-factory/internal/git/gittest"
)

// TestCheckerUncommittedWorkSeesWhatStatusHides checks the cleanliness check
// that Release and ResumeStep share, on a real repository: it reports work
// whatever the user's configuration says about untracked files, and every
// tracked edit that status is told to skip, and it never reports a failed read
// as clean.
func TestCheckerUncommittedWorkSeesWhatStatusHides(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, dir string)
		clean  bool
	}{
		"clean":     {func(*testing.T, string) {}, true},
		"modified":  {func(t *testing.T, dir string) { gittest.WriteFile(t, dir, "README.md", "x\n") }, false},
		"untracked": {func(t *testing.T, dir string) { gittest.WriteFile(t, dir, "new.txt", "x\n") }, false},
		"untracked file under status.showUntrackedFiles=no": {func(t *testing.T, dir string) {
			gittest.Git(t, dir, false, "config", "status.showUntrackedFiles", "no")
			gittest.WriteFile(t, dir, "new.txt", "x\n")
		}, false},
		"ignored": {func(t *testing.T, dir string) {
			gittest.WriteFile(t, dir, ".git/info/exclude", "*.log\n")
			gittest.WriteFile(t, dir, "build.log", "x\n")
		}, false},
		"assume-unchanged edit": {func(t *testing.T, dir string) {
			gittest.Git(t, dir, false, "update-index", "--assume-unchanged", "README.md")
			gittest.WriteFile(t, dir, "README.md", "x\n")
		}, false},
		"skip-worktree edit": {func(t *testing.T, dir string) {
			gittest.Git(t, dir, false, "update-index", "--skip-worktree", "README.md")
			gittest.WriteFile(t, dir, "README.md", "x\n")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _ := gittest.NewOriginClone(t)
			tc.change(t, dir)
			reason, err := NewChecker(nil).UncommittedWork(context.Background(), dir)
			if err != nil || (reason == "") != tc.clean {
				t.Fatalf("reason = %q, err = %v, want clean = %t", reason, err, tc.clean)
			}
		})
	}

	t.Run("a failed read is no clean answer", func(t *testing.T) {
		for _, failing := range []string{"status", "ls-files"} {
			run := func(_ context.Context, _ string, args ...string) (string, error) {
				if args[0] == failing {
					return "", errors.New("boom")
				}
				return "", nil
			}
			if reason, err := NewChecker(run).UncommittedWork(context.Background(), t.TempDir()); err == nil || reason != "" {
				t.Errorf("%s failing: reason = %q, err = %v", failing, reason, err)
			}
		}
	})
}
