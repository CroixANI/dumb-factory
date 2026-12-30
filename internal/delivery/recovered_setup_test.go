package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/testcmd"
)

const recoveredSetupLine = "npm ci\n"

func setupLog(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func resumeActions() []ResumeAction {
	return []ResumeAction{ResumeActionFix, ResumeActionReview}
}

func (f *resumeStepFixture) useAction(action ResumeAction) {
	if action == ResumeActionReview {
		f.in.Decision = f.reviewDecision(f.head)
	}
}

func TestResumeStepRunsSetupOnceBeforeTheTurn(t *testing.T) {
	for _, action := range resumeActions() {
		t.Run(string(action), func(t *testing.T) {
			f := newResumeStepFixture(t)
			log := declareRepositoryCommands(f)
			ignoreDependencies(f)
			var roles []string
			f.step.approve = func(_ context.Context, role string) error {
				roles = append(roles, role)
				return nil
			}
			seen := ""
			f.leaveDuring(action, func(string) { seen = setupLog(t, log) })
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepDone, "")
			if seen != recoveredSetupLine || setupLog(t, log) != recoveredSetupLine {
				t.Fatalf("setup before the turn = %q, after = %q, want one run before the turn", seen, setupLog(t, log))
			}
			want := roleReview
			if action == ResumeActionFix {
				want = roleFix
			}
			if len(roles) != 1 || roles[0] != want {
				t.Fatalf("approval reads = %v, want one for %s", roles, want)
			}
			f.assertGone(f.wtPath())
		})
	}
}

func TestResumeStepRunsNoSetupForAChangedHead(t *testing.T) {
	for _, action := range resumeActions() {
		t.Run(string(action), func(t *testing.T) {
			f := newResumeStepFixture(t)
			log := declareRepositoryCommands(f)
			f.useAction(action)
			f.step.approve = func(context.Context, string) error {
				t.Error("the approval was read for a changed head")
				return nil
			}
			f.pushOther("external.txt", "external\n")
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
			if !errors.Is(res.Err, git.ErrStaleHead) {
				t.Fatalf("err = %v, want a stale head", res.Err)
			}
			if got := setupLog(t, log); got != "" {
				t.Fatalf("setup ran for a changed head: %q", got)
			}
			if len(f.cp.done) != 0 {
				t.Fatalf("done = %d, want none", len(f.cp.done))
			}
			f.assertGone(f.wtPath())
		})
	}
}

func TestResumeStepRunsNoSetupWithoutApproval(t *testing.T) {
	for _, action := range resumeActions() {
		t.Run(string(action), func(t *testing.T) {
			f := newResumeStepFixture(t)
			log := declareRepositoryCommands(f)
			f.useAction(action)
			f.step.approve = func(context.Context, string) error { return github.ErrApprovalRefused }
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
			if !errors.Is(res.Err, github.ErrApprovalRefused) || !errors.Is(res.Err, errSetupApproval) {
				t.Fatalf("err = %v, want a refused approval before setup", res.Err)
			}
			if got := setupLog(t, log); got != "" {
				t.Fatalf("setup ran without approval: %q", got)
			}
			if res.Calls != 0 || len(f.cp.done) != 0 {
				t.Fatalf("calls = %d, done = %d, want no turn", res.Calls, len(f.cp.done))
			}
			f.assertGone(f.wtPath())
		})
	}
}

func TestResumeStepSetupFailureStopsBeforeTheTurn(t *testing.T) {
	f := newResumeStepFixture(t)
	log := declareRepositoryCommands(f)
	failing := testcmd.Install(t, filepath.Join(t.TempDir(), "npm"), "setup-command", "npm", "fail")
	f.step.Config.Repository.SetupCommands = [][]string{{failing, "ci"}}
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepSetup)
	if !errors.Is(res.Err, errSetupFailed) || res.Calls != 0 {
		t.Fatalf("err = %v, calls = %d, want a setup failure and no turn", res.Err, res.Calls)
	}
	if got := setupLog(t, log); got != recoveredSetupLine {
		t.Fatalf("setup = %q, want one failed run", got)
	}
	f.assertGone(f.wtPath())
}

func TestReadyRepairRunsSetupBeforeTheRepair(t *testing.T) {
	f := newReadyRepairFixture(t)
	log := declareRepositoryCommands(f.resumeStepFixture)
	ignoreDependencies(f.resumeStepFixture)
	f.snapshot.Mergeable = "CONFLICTING"
	approvals := 0
	f.worker.authorize = func(context.Context, github.Issue) error {
		approvals++
		return nil
	}
	if got := f.repair(readypr.Repair{Head: f.head, Conflict: true}); got != "" {
		t.Fatalf("outcome %s", got)
	}
	if got := setupLog(t, log); got != recoveredSetupLine {
		t.Fatalf("setup = %q, want one run", got)
	}
	if approvals != 3 {
		t.Fatalf("approval reads = %d, want the claim, the fresh read and setup", approvals)
	}
	f.assertNothingPublished()
}

func TestReadyRepairRunsNoSetupForAChangedHead(t *testing.T) {
	f := newReadyRepairFixture(t)
	log := declareRepositoryCommands(f.resumeStepFixture)
	external := f.pushOther("external.txt", "external\n")
	got := f.repair(readypr.Repair{Head: f.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}})
	if got != readypr.Escalated || f.remoteHead() != external {
		t.Fatalf("outcome %s, remote %s", got, f.remoteHead())
	}
	if got := setupLog(t, log); got != "" {
		t.Fatalf("setup ran for a changed head: %q", got)
	}
}

func TestReadyRepairRunsNoSetupWithoutApproval(t *testing.T) {
	for _, tc := range []struct {
		name    string
		revoked int
	}{
		{"before the checkout", 1},
		{"inside the checkout", 2},
		{"before setup", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadyRepairFixture(t)
			log := declareRepositoryCommands(f.resumeStepFixture)
			reads := 0
			f.worker.authorize = func(context.Context, github.Issue) error {
				reads++
				if reads >= tc.revoked {
					return github.ErrApprovalRefused
				}
				return nil
			}
			got := f.repair(readypr.Repair{Head: f.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}})
			if got != "" || reads != tc.revoked {
				t.Fatalf("outcome %s after %d approval reads, want none after %d", got, reads, tc.revoked)
			}
			if got := setupLog(t, log); got != "" {
				t.Fatalf("setup ran without approval: %q", got)
			}
			f.assertNothingPublished()
		})
	}
}

func idleRepairOf(f *readyRepairFixture) *publishedRepair {
	p := f.worker.publishedRepair
	p.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return f.snapshot, nil }
	return p
}

func TestIdleRepairRunsSetupBeforeTheRepair(t *testing.T) {
	f := newReadyRepairFixture(t)
	log := declareRepositoryCommands(f.resumeStepFixture)
	ignoreDependencies(f.resumeStepFixture)
	p := idleRepairOf(f)
	var asked []int
	p.approve = func(_ context.Context, issue github.Issue) error {
		asked = append(asked, issue.Number)
		return nil
	}
	f.snapshot.Mergeable = "CONFLICTING"
	action, err := p.repair(context.Background(), f.snapshot, &prRepairState{})
	if err != nil || action.stop {
		t.Fatalf("action %+v, err %v", action, err)
	}
	if got := setupLog(t, log); got != recoveredSetupLine {
		t.Fatalf("setup = %q, want one run", got)
	}
	if len(asked) != 1 || asked[0] != 97 {
		t.Fatalf("approval reads = %v, want one for #97", asked)
	}
	f.assertGone(f.wm.NamedWorktreePath("repair-pr-116"))
	f.assertNothingPublished()
}

func TestIdleRepairRunsNoSetupForAChangedHead(t *testing.T) {
	f := newReadyRepairFixture(t)
	log := declareRepositoryCommands(f.resumeStepFixture)
	p := idleRepairOf(f)
	p.approve = func(context.Context, github.Issue) error {
		t.Error("the approval was read for a changed head")
		return nil
	}
	f.snapshot.Mergeable = "CONFLICTING"
	f.pushOther("external.txt", "external\n")
	action, err := p.repair(context.Background(), f.snapshot, &prRepairState{})
	if err != nil || !action.stop || action.escalate != conflictUnsafe {
		t.Fatalf("action %+v, err %v, want an unsafe escalation", action, err)
	}
	if got := setupLog(t, log); got != "" {
		t.Fatalf("setup ran for a changed head: %q", got)
	}
	f.assertGone(f.wm.NamedWorktreePath("repair-pr-116"))
}

func TestIdleRepairRunsNoSetupWithoutApproval(t *testing.T) {
	f := newReadyRepairFixture(t)
	log := declareRepositoryCommands(f.resumeStepFixture)
	p := idleRepairOf(f)
	p.approve = func(context.Context, github.Issue) error { return github.ErrApprovalRefused }
	f.snapshot.Mergeable = "CONFLICTING"
	action, err := p.repair(context.Background(), f.snapshot, &prRepairState{})
	if !errors.Is(err, github.ErrApprovalRefused) || action.stop {
		t.Fatalf("action %+v, err %v, want a deferred repair", action, err)
	}
	if got := setupLog(t, log); got != "" {
		t.Fatalf("setup ran without approval: %q", got)
	}
	f.assertGone(f.wm.NamedWorktreePath("repair-pr-116"))
	f.assertNothingPublished()
}

func TestIdleRepairOfAMilestoneArchiveRunsNoSetup(t *testing.T) {
	f := newReadyRepairFixture(t)
	log := declareRepositoryCommands(f.resumeStepFixture)
	branch := github.ArchiveBranchName(5)
	gitFixture(t, f.clone, "push", "-q", f.remote, f.head+":refs/heads/"+branch)
	p := idleRepairOf(f)
	p.issue = func(context.Context, int) (*github.Issue, error) {
		t.Error("an issue was read for an archive PR")
		return nil, errors.New("no issue")
	}
	p.approve = func(context.Context, github.Issue) error {
		t.Error("an issue approval was read for an archive PR")
		return nil
	}
	f.snapshot.HeadRefName = branch
	f.snapshot.MilestoneNumber = 5
	f.snapshot.Mergeable = "CONFLICTING"
	action, err := p.repair(context.Background(), f.snapshot, &prRepairState{})
	if err != nil || action.stop {
		t.Fatalf("action %+v, err %v", action, err)
	}
	if got := setupLog(t, log); got != "" {
		t.Fatalf("setup ran for an archive PR: %q", got)
	}
	f.assertGone(f.wm.NamedWorktreePath("repair-pr-116"))
}
