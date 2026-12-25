package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/runner"
)

type pausingMergeCoder struct {
	t               *testing.T
	branch          string
	resolved        string
	prompts         []string
	mergeInProgress bool
	conflictKept    bool
}

func (c *pausingMergeCoder) Run(_ context.Context, prompt, dir string) (*runner.CoderResult, error) {
	c.prompts = append(c.prompts, prompt)
	if len(c.prompts) == 1 {
		if got := gitFixture(c.t, dir, "rev-parse", "MERGE_HEAD"); got != gitFixture(c.t, dir, "rev-parse", "origin/main") {
			c.t.Fatal("missing host merge")
		}
		writeFixture(c.t, dir, fixtureTasks, "partial resolution\n")
		return nil, quotaErr(time.Time{})
	}
	_, err := gitFixtureErr(dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	c.mergeInProgress = err == nil
	partial, err := os.ReadFile(filepath.Join(dir, fixtureTasks))
	if err != nil || string(partial) != "partial resolution\n" {
		c.t.Fatal("lost partial resolution")
	}
	c.conflictKept = strings.Contains(gitFixture(c.t, dir, "diff", "--name-only", "--diff-filter=U"), fixtureTasks)
	writeFixture(c.t, dir, fixtureTasks, c.resolved)

	return &runner.CoderResult{Status: "success", Branch: strPtr(c.branch), Summary: "merged main"}, nil
}

func pausedRealRepairer(t *testing.T, dir, branch string, coder runner.Coder, pushes *[]string) *conflictRepairer {
	r := realRepairer(t, dir, branch, "https://github.com/o/r/pull/70", coder, pushes)
	r.provider = "claude"
	return r
}

func TestPartialMergeRetainedAcrossQuotaPause(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, head, _ := newAdjacentTaskRepo(t, branch)
	coder := &pausingMergeCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6")}
	var pushes []string
	r := pausedRealRepairer(t, dir, branch, coder, &pushes)
	paused := false
	r.waitProvider = func(ctx context.Context, _ string) error {
		if _, err := git.VerifyCheckout(ctx, dir, "o/r", branch); err == nil {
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

func TestRetainedRepairRefusesDivergedBranch(t *testing.T) {
	branch := "feat/issue-70-x"
	dir, _, main := newAdjacentTaskRepo(t, branch)
	coder := &pausingMergeCoder{t: t, branch: branch, resolved: fixtureTaskList("3.5", "3.6")}
	var pushes []string
	r := pausedRealRepairer(t, dir, branch, coder, &pushes)
	r.waitProvider = func(context.Context, string) error {
		gitFixture(t, dir, "merge", "--abort")
		gitFixture(t, dir, "reset", "-q", "--hard", main)
		return nil
	}
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictStateChanged {
		t.Fatalf("gate = %v (%s), want a changed local state", got, r.failure)
	}
	if len(coder.prompts) != 1 || len(pushes) != 0 {
		t.Fatalf("coder runs=%d pushes=%v", len(coder.prompts), pushes)
	}
}

func TestConflictIndexChangedBeforeResume(t *testing.T) {
	const branch = "feat/issue-70-x"
	dir, _, _ := newAdjacentTaskRepo(t, branch)
	coder := &pausingMergeCoder{t: t, branch: branch}
	var pushes []string
	r := pausedRealRepairer(t, dir, branch, coder, &pushes)
	r.waitProvider = func(context.Context, string) error {
		gitFixture(t, dir, "add", fixtureTasks)
		return nil
	}
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictStateChanged || len(coder.prompts) != 1 || len(pushes) != 0 {
		t.Fatalf("gate=%v failure=%s calls=%d pushes=%v", got, r.failure, len(coder.prompts), pushes)
	}
	if gitFixture(t, dir, "show", ":"+fixtureTasks) != "partial resolution" {
		t.Fatal("lost staged edit")
	}
}

func TestConflictOncePausedBeforeMerge(t *testing.T) {
	const branch = "feat/issue-70-x"
	dir, head, _ := newAdjacentTaskRepo(t, branch)
	gate := newProviderGate(nil, nil, true, "claude", discardLogger())
	gate.markExhausted("claude", roleConflict, quotaErr(time.Time{}))
	coder := &mergingCoder{t: t, branch: branch}
	var pushes []string
	r := pausedRealRepairer(t, dir, branch, gatedCoder{gate: gate, inner: coder, provider: "claude", role: roleConflict}, &pushes)
	r.beginMerge = func(context.Context, string, git.MergeCheck) (conflictMerge, error) {
		t.Fatal("started merge before admission")
		return nil, nil
	}
	if got := r.ensureClean(context.Background(), nil); got != gatePaused || len(coder.prompts) != 0 || r.repairs != 0 {
		t.Fatalf("gate=%v repairs=%d", got, r.repairs)
	}
	assertReusableConflictCheckout(t, dir, branch, head)
}

func assertReusableConflictCheckout(t *testing.T, dir, branch, head string) {
	t.Helper()
	if co, err := git.VerifyCheckout(context.Background(), dir, "o/r", branch); err != nil || co.HeadSHA != head {
		t.Fatalf("checkout=%v err=%v", co, err)
	}
	if _, err := gitFixtureErr(dir, "rev-parse", "--verify", "MERGE_HEAD"); err == nil {
		t.Fatal("merge still in progress")
	}
}
