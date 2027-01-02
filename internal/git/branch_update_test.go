package git

import (
	"context"
	"errors"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
)

const updateBranch = "feat/issue-7-x"

func newBranchUpdate(t *testing.T) (m *WorktreeManager, clone, dev, previous, main string) {
	t.Helper()
	clone, remote := gittest.NewOriginClone(t)
	root := t.TempDir()
	gittest.Git(t, root, false, "clone", "-q", remote, "dev")
	dev = root + "/dev"
	gittest.Git(t, dev, false, "checkout", "-q", "-b", updateBranch)
	gittest.WriteFile(t, dev, "feature.txt", "feature\n")
	previous = gittest.CommitAll(t, dev, "feature")
	gittest.Git(t, dev, false, "push", "-q", "origin", updateBranch)
	main = gittest.AdvanceOrigin(t, remote)
	gittest.Git(t, dev, false, "fetch", "-q", "origin")
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	return m, clone, dev, previous, main
}

func TestVerifyBranchUpdate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		update func(t *testing.T, dev, previous string)
		want   error
	}{
		"clean merge": {update: func(t *testing.T, dev, _ string) {
			gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-edit", "origin/main")
		}},
		"other changes": {update: func(t *testing.T, dev, _ string) {
			gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-commit", "origin/main")
			gittest.WriteFile(t, dev, "extra.txt", "extra\n")
			gittest.CommitAll(t, dev, "merge with extra")
		}, want: ErrNotBranchUpdate},
		"plain commit": {update: func(t *testing.T, dev, _ string) {
			gittest.WriteFile(t, dev, "extra.txt", "extra\n")
			gittest.CommitAll(t, dev, "extra")
		}, want: ErrNotBranchUpdate},
		"reversed parents": {update: func(t *testing.T, dev, previous string) {
			gittest.Git(t, dev, false, "reset", "-q", "--hard", "origin/main")
			gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-edit", previous)
		}, want: ErrNotBranchUpdate},
		"commit after the merge": {update: func(t *testing.T, dev, _ string) {
			gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-edit", "origin/main")
			gittest.Git(t, dev, false, "commit", "-q", "--allow-empty", "-m", "later")
		}, want: ErrNotBranchUpdate},
		"parent outside main": {update: func(t *testing.T, dev, _ string) {
			gittest.Git(t, dev, false, "checkout", "-q", "-b", "other", "origin/main")
			gittest.WriteFile(t, dev, "other.txt", "other\n")
			gittest.CommitAll(t, dev, "other")
			gittest.Git(t, dev, false, "checkout", "-q", updateBranch)
			gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-edit", "other")
		}, want: ErrNotBranchUpdate},
		"resolved conflict": {update: func(t *testing.T, dev, _ string) {
			gittest.Git(t, dev, false, "checkout", "-q", "main")
			gittest.Git(t, dev, false, "merge", "-q", "--ff-only", "origin/main")
			gittest.WriteFile(t, dev, "feature.txt", "main\n")
			gittest.CommitAll(t, dev, "conflict")
			gittest.Git(t, dev, false, "push", "-q", "origin", "main")
			gittest.Git(t, dev, false, "checkout", "-q", updateBranch)
			gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-edit", "-X", "ours", "origin/main")
		}, want: ErrNotBranchUpdate},
	} {
		t.Run(name, func(t *testing.T) {
			m, clone, dev, previous, _ := newBranchUpdate(t)
			tc.update(t, dev, previous)
			gittest.Git(t, dev, false, "push", "-q", "--force", "origin", "HEAD:"+updateBranch)
			updated := gittest.Git(t, dev, false, "rev-parse", "HEAD")
			if err := m.VerifyBranchUpdate(context.Background(), updateBranch, previous, updated); !errors.Is(err, tc.want) {
				t.Fatalf("verify = %v, want %v", err, tc.want)
			}
			if got := gittest.Git(t, clone, false, "rev-parse", "refs/remotes/origin/"+updateBranch); got != updated {
				t.Fatalf("tracked branch = %s, want %s", got, updated)
			}
		})
	}
}

func TestVerifyBranchUpdateKeepsNewerTrackingRef(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		update    func(t *testing.T, dev string)
		candidate func(snapshot, live string) string
		fetched   bool
		want      error
	}{
		"older clean merge": {
			update:    mergeMain,
			candidate: func(snapshot, _ string) string { return snapshot },
			fetched:   true,
		},
		"older clean merge before the later head is fetched": {
			update:    mergeMain,
			candidate: func(snapshot, _ string) string { return snapshot },
		},
		"newer commit": {
			update:    mergeMain,
			candidate: func(_, live string) string { return live },
			fetched:   true,
			want:      ErrNotBranchUpdate,
		},
		"older merge with other contents": {
			update: func(t *testing.T, dev string) {
				gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-commit", "origin/main")
				gittest.WriteFile(t, dev, "extra.txt", "extra\n")
				gittest.CommitAll(t, dev, "merge with extra")
			},
			candidate: func(snapshot, _ string) string { return snapshot },
			fetched:   true,
			want:      ErrNotBranchUpdate,
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, clone, dev, previous, _ := newBranchUpdate(t)
			remote := gittest.Git(t, dev, false, "remote", "get-url", "origin")
			gittest.Git(t, clone, false, "fetch", "-q", "origin")
			gittest.Git(t, clone, false, "checkout", "-q", "-b", updateBranch, previous)
			tc.update(t, dev)
			snapshot := gittest.Git(t, dev, false, "rev-parse", "HEAD")
			gittest.Git(t, dev, false, "push", "-q", "--force", "origin", "HEAD:"+updateBranch)
			gittest.WriteFile(t, dev, "later.txt", "later\n")
			live := gittest.CommitAll(t, dev, "later")
			gittest.Git(t, dev, false, "push", "-q", "origin", "HEAD:"+updateBranch)
			if tc.fetched {
				gittest.Git(t, clone, false, "fetch", "-q", "origin")
			}

			err := m.VerifyBranchUpdate(context.Background(), updateBranch, previous, tc.candidate(snapshot, live))
			if !errors.Is(err, tc.want) {
				t.Fatalf("verify = %v, want %v", err, tc.want)
			}
			for dir, ref := range map[string]string{
				clone:  "refs/remotes/origin/" + updateBranch,
				remote: "refs/heads/" + updateBranch,
				dev:    "HEAD",
			} {
				if got := gittest.Git(t, dir, false, "rev-parse", ref); got != live {
					t.Fatalf("%s in %s = %s, want the later head %s", ref, dir, got, live)
				}
			}
			if head := gittest.Git(t, clone, false, "rev-parse", "HEAD"); head != previous {
				t.Fatalf("checkout HEAD = %s, want %s", head, previous)
			}
			for _, dir := range []string{clone, dev} {
				if status := gittest.Git(t, dir, false, "status", "--porcelain"); status != "" {
					t.Fatalf("checkout %s is not clean: %s", dir, status)
				}
			}
		})
	}
}

func TestVerifyBranchUpdateAfterTheBranchIsDeleted(t *testing.T) {
	t.Parallel()
	m, clone, dev, previous, _ := newBranchUpdate(t)
	mergeMain(t, dev)
	updated := gittest.Git(t, dev, false, "rev-parse", "HEAD")
	gittest.Git(t, dev, false, "push", "-q", "origin", "HEAD:main", "HEAD:"+updateBranch)
	gittest.Git(t, clone, false, "fetch", "-q", "origin")
	gittest.Git(t, dev, false, "push", "-q", "origin", "--delete", updateBranch)
	if err := m.VerifyBranchUpdate(context.Background(), updateBranch, previous, updated); err != nil {
		t.Fatalf("verify = %v", err)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", "refs/remotes/origin/"+updateBranch); got != updated {
		t.Fatalf("tracked branch = %s, want %s", got, updated)
	}
}

func TestVerifyBranchUpdateLeavesSimilarlyNamedBranches(t *testing.T) {
	t.Parallel()
	m, clone, dev, previous, _ := newBranchUpdate(t)
	moved, deleted := updateBranch+"-backup", updateBranch+"-old"
	gittest.Git(t, dev, false, "push", "-q", "origin", previous+":refs/heads/"+moved, previous+":refs/heads/"+deleted)
	gittest.Git(t, clone, false, "fetch", "-q", "origin")
	gittest.Git(t, clone, false, "config", "fetch.prune", "true")
	mergeMain(t, dev)
	updated := gittest.Git(t, dev, false, "rev-parse", "HEAD")
	gittest.Git(t, dev, false, "push", "-q", "origin", "HEAD:"+updateBranch, "HEAD:"+moved, ":refs/heads/"+deleted)

	if err := m.VerifyBranchUpdate(context.Background(), updateBranch, previous, updated); err != nil {
		t.Fatalf("verify = %v", err)
	}
	for ref, want := range map[string]string{updateBranch: updated, moved: previous, deleted: previous} {
		if got := gittest.Git(t, clone, false, "rev-parse", "refs/remotes/origin/"+ref); got != want {
			t.Fatalf("origin/%s = %s, want %s", ref, got, want)
		}
	}
}

func mergeMain(t *testing.T, dev string) {
	t.Helper()
	gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-edit", "origin/main")
}

func TestVerifyBranchUpdateReportsUnreadableCommit(t *testing.T) {
	m, _, _, previous, main := newBranchUpdate(t)
	m.wait = func(context.Context, time.Duration) error { return nil }
	missing := "0123456789012345678901234567890123456789"
	if err := m.VerifyBranchUpdate(context.Background(), updateBranch, previous, missing); err == nil || errors.Is(err, ErrNotBranchUpdate) {
		t.Fatalf("missing commit = %v, want a read error", err)
	}
	if err := m.VerifyBranchUpdate(context.Background(), updateBranch, "HEAD", main); err == nil || errors.Is(err, ErrNotBranchUpdate) {
		t.Fatalf("invalid commit id = %v", err)
	}
}

func TestFastForward(t *testing.T) {
	t.Parallel()
	m, clone, dev, previous, main := newBranchUpdate(t)
	gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-edit", "origin/main")
	gittest.Git(t, dev, false, "push", "-q", "origin", updateBranch)
	updated := gittest.Git(t, dev, false, "rev-parse", "HEAD")
	gittest.Git(t, clone, false, "fetch", "-q", "origin")
	gittest.Git(t, clone, false, "checkout", "-q", "-b", updateBranch, previous)

	ctx := context.Background()
	if err := m.FastForward(ctx, clone, previous, main); !errors.Is(err, ErrCheckoutMismatch) {
		t.Fatalf("diverged commit = %v", err)
	}
	if head := gittest.Git(t, clone, false, "rev-parse", "HEAD"); head != previous {
		t.Fatalf("rejected fast-forward moved HEAD to %s", head)
	}
	if err := m.FastForward(ctx, clone, previous, updated); err != nil {
		t.Fatal(err)
	}
	if head := gittest.Git(t, clone, false, "rev-parse", updateBranch); head != updated || gittest.Git(t, clone, false, "status", "--porcelain") != "" {
		t.Fatalf("branch = %s, want a clean checkout of %s", head, updated)
	}
}

func TestFastForwardHandlesIgnoredFiles(t *testing.T) {
	t.Parallel()
	const tracked, secret = "local.cfg", "local settings\n"
	for name, tc := range map[string]struct {
		local               string
		accept, late, moved bool
	}{
		"counted as work":          {local: tracked},
		"not touched by the merge": {local: "other.cfg"},
		"created before the merge": {local: tracked, late: true},
		"accepted by declaration":  {local: tracked, accept: true, moved: true},
	} {
		t.Run(name, func(t *testing.T) {
			m, clone, dev, previous, _ := newBranchUpdate(t)
			m.AcceptIgnoredFiles(tc.accept)
			gittest.Git(t, dev, false, "checkout", "-q", "-B", "main", "origin/main")
			gittest.WriteFile(t, dev, tracked, "tracked\n")
			gittest.CommitAll(t, dev, "track local.cfg")
			gittest.Git(t, dev, false, "push", "-q", "origin", "main")
			gittest.Git(t, dev, false, "checkout", "-q", updateBranch)
			gittest.Git(t, dev, false, "merge", "-q", "--no-ff", "--no-edit", "origin/main")
			gittest.Git(t, dev, false, "push", "-q", "origin", updateBranch)
			updated := gittest.Git(t, dev, false, "rev-parse", "HEAD")
			gittest.Git(t, clone, false, "fetch", "-q", "origin")
			gittest.Git(t, clone, false, "checkout", "-q", "-b", updateBranch, previous)
			gittest.WriteFile(t, clone, ".git/info/exclude", tc.local+"\n")
			if tc.late {
				run := m.runGit
				m.runGit = func(ctx context.Context, dir string, args ...string) (string, error) {
					if args[0] == "merge" {
						gittest.WriteFile(t, clone, tc.local, secret)
					}
					return run(ctx, dir, args...)
				}
			} else {
				gittest.WriteFile(t, clone, tc.local, secret)
			}
			err := m.FastForward(context.Background(), clone, previous, updated)
			wantHead, wantFile := previous, secret
			if tc.moved {
				wantHead, wantFile = updated, "tracked\n"
			}
			if (err == nil) != tc.moved {
				t.Fatalf("fast-forward = %v", err)
			}
			if head := gittest.Git(t, clone, false, "rev-parse", "HEAD"); head != wantHead {
				t.Fatalf("HEAD = %s, want %s", head, wantHead)
			}
			if got := readTestFile(t, clone, tc.local); got != wantFile {
				t.Fatalf("%s = %q, want %q", tc.local, got, wantFile)
			}
		})
	}
}
