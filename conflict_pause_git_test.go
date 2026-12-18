package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/runner"
)

// pausingMergeCoder integrates main like a real coder but is interrupted by a
// provider quota in the middle of the merge: the first run leaves the merge in
// progress with conflicts in tasks.md, the second finishes it.
type pausingMergeCoder struct {
	t        *testing.T
	branch   string
	resolved string
	prompts  []string
	// mergeInProgress and conflictKept report the retained state the second
	// run started from.
	mergeInProgress bool
	conflictKept    bool
}

func (c *pausingMergeCoder) Run(_ context.Context, prompt, dir string) (*runner.CoderResult, error) {
	c.prompts = append(c.prompts, prompt)
	if len(c.prompts) == 1 {
		if _, err := gitFixtureErr(dir, "merge", "--no-ff", "--no-edit", "origin/main"); err == nil {
			c.t.Fatal("expected a merge conflict")
		}
		return nil, quotaErr(time.Time{})
	}
	_, err := gitFixtureErr(dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	c.mergeInProgress = err == nil
	c.conflictKept = strings.Contains(gitFixture(c.t, dir, "diff", "--name-only", "--diff-filter=U"), fixtureTasks)
	writeFixture(c.t, dir, fixtureTasks, c.resolved)
	gitFixture(c.t, dir, "add", "-A")
	gitFixture(c.t, dir, "commit", "-q", "--no-edit")
	return &runner.CoderResult{Status: "success", Branch: strPtr(c.branch), Summary: "merged main"}, nil
}

// pausedRealRepairer is realRepairer set up to resume after a quota pause
// with the PR open at head.
func pausedRealRepairer(dir, branch, head string, coder runner.Coder, pushes *[]string) *conflictRepairer {
	r := realRepairer(dir, branch, "https://github.com/o/r/pull/70", coder, pushes)
	r.provider = "claude"
	r.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) {
		s := snap("CONFLICTING", "OPEN", head)
		s.HeadRefName = branch
		return s, nil
	}
	return r
}

// TestPartialMergeRetainedAcrossQuotaPause reproduces an interrupted repair
// with real git: the merge is still in progress when the provider recovers,
// the host verifies the retained state without requiring a clean tree, the
// coder finishes the same merge, and the resolution is verified and pushed
// once on top of the published head.
func TestPartialMergeRetainedAcrossQuotaPause(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, head, _ := newAdjacentTaskRepo(t, branch)
	coder := &pausingMergeCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6")}
	var pushes []string
	r := pausedRealRepairer(dir, branch, head, coder, &pushes)
	paused := false
	r.waitProvider = func(ctx context.Context, _ string) error {
		// While paused the worktree holds a merge in progress: the strict
		// clean-tree check refuses it, the retained-repair check accepts it.
		if _, err := runner.VerifyCheckout(ctx, dir, "o/r", branch); err == nil {
			t.Error("a worktree with a merge in progress passed the clean checkout check")
		}
		paused = true
		return nil
	}

	if got := r.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s), want repaired", got, r.failure)
	}
	if !paused || !coder.mergeInProgress || !coder.conflictKept {
		t.Fatalf("paused=%v mergeInProgress=%v partialEditsKept=%v", paused, coder.mergeInProgress, coder.conflictKept)
	}
	if len(coder.prompts) != 2 || !strings.Contains(coder.prompts[1], "Resuming after a provider quota pause") {
		t.Fatalf("coder prompts = %d, want a continuation on the second run", len(coder.prompts))
	}
	if len(pushes) != 1 || r.repairs != 1 {
		t.Fatalf("pushes=%v repairs=%d, want one push and one repair attempt", pushes, r.repairs)
	}
	newHead := gitFixture(t, dir, "rev-parse", "HEAD")
	if _, err := gitFixtureErr(dir, "merge-base", "--is-ancestor", head, newHead); err != nil {
		t.Fatal("published head is not an ancestor of the resolution")
	}
	got := gitFixture(t, dir, "show", "HEAD:"+fixtureTasks)
	if !strings.Contains(got, "- [x] 3.5") || !strings.Contains(got, "- [x] 3.6") {
		t.Fatalf("resolution lost a completion:\n%s", got)
	}
}

// TestRetainedRepairRefusesDivergedBranch checks that a branch reset while the
// repair was paused is unsafe: nothing is pushed and the coder does not rerun.
func TestRetainedRepairRefusesDivergedBranch(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, head, main := newAdjacentTaskRepo(t, branch)
	coder := &pausingMergeCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6")}
	var pushes []string
	r := pausedRealRepairer(dir, branch, head, coder, &pushes)
	r.waitProvider = func(context.Context, string) error {
		// Someone abandons the merge and moves the branch onto main.
		gitFixture(t, dir, "merge", "--abort")
		gitFixture(t, dir, "reset", "-q", "--hard", main)
		return nil
	}
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictUnsafe {
		t.Fatalf("gate = %v (%s), want unsafe", got, r.failure)
	}
	if len(coder.prompts) != 1 || len(pushes) != 0 {
		t.Fatalf("coder runs=%d pushes=%v", len(coder.prompts), pushes)
	}
}
