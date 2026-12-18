package runner

import (
	"context"
	"testing"
)

// TestVerifyRepairCheckout checks the retained-repair verification that a
// provider quota pause relies on: a merge in progress or a committed merge on
// the expected branch is accepted, anything else is refused.
func TestVerifyRepairCheckout(t *testing.T) {
	const branch = "feat/issue-70-x"
	ctx := context.Background()
	setup := func(t *testing.T) taskFixture {
		t.Helper()
		f := newTaskFixture(t)
		gitT(t, f.dir, false, "remote", "add", "origin", "https://github.com/o/r.git")
		return f
	}

	t.Run("unchanged head", func(t *testing.T) {
		f := setup(t)
		if err := VerifyRepairCheckout(ctx, f.dir, "o/r", branch, f.head); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("merge in progress with partial edits", func(t *testing.T) {
		f := setup(t)
		gitT(t, f.dir, true, "merge", "--no-ff", "--no-edit", f.main)
		if gitT(t, f.dir, false, "status", "--porcelain") == "" {
			t.Fatal("fixture has no merge in progress")
		}
		if _, err := VerifyCheckout(ctx, f.dir, "o/r", branch); err == nil {
			t.Fatal("VerifyCheckout accepted a dirty worktree")
		}
		if err := VerifyRepairCheckout(ctx, f.dir, "o/r", branch, f.head); err != nil {
			t.Fatalf("merge in progress refused: %v", err)
		}
	})
	t.Run("merge already committed", func(t *testing.T) {
		f := setup(t)
		f.resolve(t, tasks("3.5", "3.6"))
		if err := VerifyRepairCheckout(ctx, f.dir, "o/r", branch, f.head); err != nil {
			t.Fatalf("committed merge refused: %v", err)
		}
	})
	t.Run("branch moved off the published head", func(t *testing.T) {
		f := setup(t)
		gitT(t, f.dir, false, "reset", "-q", "--hard", f.main)
		if err := VerifyRepairCheckout(ctx, f.dir, "o/r", branch, f.head); err == nil {
			t.Fatal("a branch that no longer contains the published head was accepted")
		}
	})
	t.Run("different branch", func(t *testing.T) {
		f := setup(t)
		gitT(t, f.dir, false, "checkout", "-q", "-b", "feat/other")
		if err := VerifyRepairCheckout(ctx, f.dir, "o/r", branch, f.head); err == nil {
			t.Fatal("another checked-out branch was accepted")
		}
	})
	t.Run("detached HEAD", func(t *testing.T) {
		f := setup(t)
		gitT(t, f.dir, false, "checkout", "-q", "--detach")
		if err := VerifyRepairCheckout(ctx, f.dir, "o/r", branch, f.head); err == nil {
			t.Fatal("a detached HEAD was accepted")
		}
	})
	t.Run("foreign origin", func(t *testing.T) {
		f := setup(t)
		if err := VerifyRepairCheckout(ctx, f.dir, "other/repo", branch, f.head); err == nil {
			t.Fatal("an origin that is not the configured repository was accepted")
		}
	})
	t.Run("invalid inputs", func(t *testing.T) {
		f := setup(t)
		if err := VerifyRepairCheckout(ctx, f.dir, "o/r", "main", f.head); err == nil {
			t.Error("a protected branch was accepted")
		}
		if err := VerifyRepairCheckout(ctx, f.dir, "o/r", branch, "not-a-sha"); err == nil {
			t.Error("an invalid head was accepted")
		}
		if err := VerifyRepairCheckout(ctx, f.dir, "bad", branch, f.head); err == nil {
			t.Error("an invalid repository was accepted")
		}
	})
}
