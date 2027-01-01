package delivery

import (
	"context"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

const checkRepairEvents = "## Merge conflict repair (attempt 1/3)\n## Merge conflict repair (attempt 1/3)\n## Check repair 1/2 of this merge\n"

func newConflictChecks(t *testing.T, mode, repair string) (*matrixEnv, string) {
	t.Helper()
	e, log := newMatrixChecks(t, matrixCell{conflict: true}, mode)
	t.Setenv("FIXTURE_CHECK_REPAIR", repair)
	return e, log
}

func (e *matrixEnv) publishIssueLogged(gate *providerGate) (issuePublication, Result, bool, *syncBuffer) {
	e.t.Helper()
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	w := &issueWorker{cfg: e.cfg, repoRoot: e.repo, logDir: e.logDir, wm: e.wm, registry: e.registry, logger: logger, gate: gate}
	coder := w.newCoder("issue-7", logger)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pub, res, stop := w.publishIssue(ctx, logger, e.issue(), testTask("Workflow prompt"), e.dir, coder, e.response(), nil, nil)
	return pub, res, stop, logs
}

func checkedHeadsIn(log string) []string {
	var heads []string
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "check" {
			heads = append(heads, fields[2])
		}
	}
	return heads
}

func requireParents(t *testing.T, dir, commit string, parents ...string) {
	t.Helper()
	if got := gitFixture(t, dir, "show", "-s", "--format=%P", commit); got != strings.Join(parents, " ") {
		t.Fatalf("parents of %s = %q, want %q", commit, got, strings.Join(parents, " "))
	}
}

func TestConflictCheckRepairReplacesTheUnpushedMerge(t *testing.T) {
	e, log := newConflictChecks(t, "fail-once", "")
	original := e.headLocal()
	base := gitFixture(t, e.repo, "rev-parse", "main")
	pub, res, stop, logs := e.publishIssueLogged(nil)
	if stop {
		t.Fatalf("publication stopped with %v\n%s", res, logText(logs))
	}
	heads := checkedHeadsIn(e.read(log))
	if len(heads) != 2 || heads[0] == heads[1] {
		t.Fatalf("checked heads = %v, want the rejected merge and its replacement", heads)
	}
	rejected, replacement := heads[0], heads[1]
	requireParents(t, e.dir, rejected, original, base)
	requireParents(t, e.dir, replacement, original, base)
	if e.headLocal() != replacement || e.headRemote() != replacement || pub.repairer.head != replacement {
		t.Fatalf("local %s, remote %s, published %s; want the checked replacement %s", e.headLocal(), e.headRemote(), pub.repairer.head, replacement)
	}
	if pushes := e.read(e.pushes); !strings.Contains(pushes, replacement) || strings.Contains(pushes, rejected) {
		t.Fatalf("pushes = %q, want only the checked SHA %s", pushes, replacement)
	}
	if e.created() == "" {
		t.Fatal("the checked replacement was not published")
	}
	e.wantRepairState(testPRURL, 1, replacement)
	if got := e.read(e.events); got != checkRepairEvents {
		t.Fatalf("repair prompts = %q, want one conflict repair and one check repair of the same attempt", got)
	}
	if got := e.read(e.events + ".restored-1"); got != "resolved\n" {
		t.Fatalf("restored resolution = %q, want the rejected resolution", got)
	}
	if got := gitFixture(t, e.dir, "show", replacement+":shared.txt"); got != "resolved after check repair 1" {
		t.Fatalf("replacement resolution = %q", got)
	}
	for _, want := range []string{"replacing the unpushed conflict merge to repair a failed check", "replaced=" + rejected, "new_head=" + replacement} {
		if !strings.Contains(logText(logs), want) {
			t.Fatalf("log lacks %q:\n%s", want, logText(logs))
		}
	}
}

func TestSpentConflictCheckRepairsWithholdPublication(t *testing.T) {
	e, log := newConflictChecks(t, "fail", "")
	original := e.headLocal()
	base := gitFixture(t, e.repo, "rev-parse", "main")
	_, res, stop, logs := e.publishIssueLogged(nil)
	if !stop || res != ResultFailed {
		t.Fatalf("result = %v, %v; want withheld\n%s", res, stop, logText(logs))
	}
	heads := checkedHeadsIn(e.read(log))
	if len(heads) != 3 || len(slices.Compact(slices.Clone(heads))) != 3 {
		t.Fatalf("checked heads = %v, want three distinct merges", heads)
	}
	for _, head := range heads {
		requireParents(t, e.dir, head, original, base)
	}
	if e.headLocal() != heads[2] || e.headRemote() != "" || e.created() != "" {
		t.Fatalf("local %s, remote %q, create %q; want the last merge kept locally", e.headLocal(), e.headRemote(), e.created())
	}
	if got := strings.Count(e.read(e.events), "## Merge conflict repair (attempt 1/3)"); got != 3 {
		t.Fatalf("conflict prompts of the first attempt = %d, want 3", got)
	}
	if strings.Contains(e.read(e.events), "attempt 2/3") {
		t.Fatal("a check repair used the conflict repair budget")
	}
	for _, want := range []string{"withholding publication: host checks did not pass; the commits stay on the local branch",
		"still fails on the conflict merge " + heads[2] + " after 2 check repairs"} {
		if !strings.Contains(logText(logs), want) {
			t.Fatalf("log lacks %q:\n%s", want, logText(logs))
		}
	}
}

func TestConflictCheckRepairKeepsTheMergeLimits(t *testing.T) {
	for _, tc := range []struct {
		name, repair string
		reason       escalationReason
		committed    bool
	}{
		{"edit outside the accepted set", "outside", conflictEditsRejected, false},
		{"restored earlier version", "restore", conflictEditsRejected, false},
		{"repeated resolution verification", "markers", conflictVerifyRejected, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, log := newConflictChecks(t, "fail-once", tc.repair)
			if tc.repair == "restore" {
				writeFixture(t, e.repo, "skill.md", "Workflow skill v2")
				gitFixture(t, e.repo, "commit", "-qam", "main changes the skill")
				gitFixture(t, e.repo, "push", "-q", "origin", "main")
			}
			original := e.headLocal()
			base := gitFixture(t, e.repo, "rev-parse", "main")
			_, res, stop, logs := e.publishIssueLogged(nil)
			if !stop || res != ResultFailed {
				t.Fatalf("result = %v, %v; want withheld\n%s", res, stop, logText(logs))
			}
			if heads := checkedHeadsIn(e.read(log)); len(heads) != 1 {
				t.Fatalf("checked heads = %v, want only the rejected merge", heads)
			}
			if e.headRemote() != "" || e.created() != "" {
				t.Fatalf("remote %q, create %q; want nothing published", e.headRemote(), e.created())
			}
			if !strings.Contains(logText(logs), string(tc.reason)) {
				t.Fatalf("log lacks the reason %q:\n%s", tc.reason, logText(logs))
			}
			if tc.committed {
				requireParents(t, e.dir, e.headLocal(), original, base)
				return
			}
			if e.headLocal() != original || gitFixture(t, e.dir, "rev-parse", "MERGE_HEAD") != base {
				t.Fatalf("head %s, want the retained replacement merge at %s", e.headLocal(), original)
			}
		})
	}
}

func TestConflictCheckRepairKeepsThePinnedBaseAfterAQuotaPause(t *testing.T) {
	e, log := newConflictChecks(t, "fail-once", "")
	t.Setenv("FIXTURE_QUOTA_ADVANCES_MAIN", e.repo)
	original := e.headLocal()
	base := gitFixture(t, e.repo, "rev-parse", "main")
	pub, res, stop, logs := e.publishIssueLogged(implementationTestGate(nil))
	if stop {
		t.Fatalf("publication stopped with %v\n%s", res, logText(logs))
	}
	newBase := gitFixture(t, e.repo, "rev-parse", "main")
	if newBase == base {
		t.Fatal("main did not move during the pause")
	}
	heads := checkedHeadsIn(e.read(log))
	if len(heads) != 2 {
		t.Fatalf("checked heads = %v, want the rejected merge and its replacement", heads)
	}
	requireParents(t, e.dir, heads[1], original, base)
	if e.headRemote() != heads[1] || pub.repairer.head != heads[1] {
		t.Fatalf("remote %s, published %s; want the checked replacement %s", e.headRemote(), pub.repairer.head, heads[1])
	}
	e.wantRepairState(testPRURL, 1, heads[1])
	if got := strings.Count(e.read(e.events), "## Check repair 1/2 of this merge"); got != 2 {
		t.Fatalf("check repair prompts = %d, want the paused one and its resumption", got)
	}
	for _, want := range []string{"conflict repair paused by provider quota", "resuming conflict repair after quota pause"} {
		if !strings.Contains(logText(logs), want) {
			t.Fatalf("log lacks %q:\n%s", want, logText(logs))
		}
	}
}

type recoveredConflictChecks struct {
	*readyRepairFixture
	log     string
	revoked string
	prompts []string
	tasks   []string
}

func newRecoveredConflictChecks(t *testing.T, mode string) *recoveredConflictChecks {
	t.Helper()
	f := newReadyRepairFixture(t)
	f.conflict(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	t.Setenv("REAL_GIT", realGit)
	c := &recoveredConflictChecks{readyRepairFixture: f, log: filepath.Join(t.TempDir(), "checks"), revoked: filepath.Join(t.TempDir(), "revoked")}
	t.Setenv("SETUP_LOG", c.log)
	t.Setenv("APPROVAL_REVOKED", c.revoked)
	program := testcmd.Install(t, filepath.Join(t.TempDir(), "check-test"), "check-command", "test", mode)
	f.worker.repository = &config.RepositoryConfig{Checks: []config.Check{{Name: "test", Run: []string{program}}}}
	f.worker.reviewEnabled = false
	build := f.worker.newRepairer
	f.worker.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, l *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, prompt, l)
		r.newCoder = func(int) runner.Coder { return f.coder }
		r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
			return f.pending.observer.snapshot(ctx, repo, url)
		}
		return r
	}
	f.pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := f.snapshot
		s.HeadSHA = f.remoteHead()
		if s.HeadSHA != f.head {
			s.Mergeable = "MERGEABLE"
		}
		return s, nil
	}
	f.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) {
		c.prompts = append(c.prompts, prompt)
		c.tasks = append(c.tasks, testcmd.Read(filepath.Join(dir, fixtureTasks)))
		if strings.Contains(prompt, "## Check repair ") {
			writeFixture(t, dir, "feature.txt", "feature fixed\n")
		} else {
			writeFixture(t, dir, fixtureTasks, "- [x] 1.1 Done\n- [x] 1.2 Open\n")
		}
		return fixSuccess()
	})
	return c
}

func (c *recoveredConflictChecks) revokeWhenMarked(context.Context, github.Issue) error {
	if testcmd.Exists(c.revoked) {
		return github.ErrApprovalRefused
	}
	return nil
}

func (c *recoveredConflictChecks) localBranch() string {
	return gitFixture(c.t, c.clone, "rev-parse", "refs/heads/"+rsBranch)
}

func (c *recoveredConflictChecks) requireKeptMerge() {
	c.t.Helper()
	c.assertNothingPublished()
	heads := checkedHeadsIn(testcmd.Read(c.log))
	if len(heads) != 1 || c.localBranch() != heads[0] {
		c.t.Fatalf("checked heads %v, local branch %s; want the checked merge kept on the local branch", heads, c.localBranch())
	}
	requireParents(c.t, c.clone, heads[0], c.head, gitFixture(c.t, c.clone, "rev-parse", "main"))
}

func TestReadyConflictCheckRepairReleasesItsWorktree(t *testing.T) {
	c := newRecoveredConflictChecks(t, "fail-once")
	state := c.pending.observer.state
	if got := c.repair(readypr.Repair{Head: c.head, Conflict: true}); got != "" {
		t.Fatalf("outcome %s, want a repaired PR without escalation", got)
	}
	heads := checkedHeadsIn(testcmd.Read(c.log))
	if len(heads) != 2 || heads[0] == heads[1] {
		t.Fatalf("checked heads = %v, want the rejected merge and its replacement", heads)
	}
	main := gitFixture(t, c.clone, "rev-parse", "main")
	requireParents(t, c.clone, heads[1], c.head, main)
	if c.remoteHead() != heads[1] || state.expectedHead != heads[1] {
		t.Fatalf("remote %s, expected head %s; want the checked replacement %s", c.remoteHead(), state.expectedHead, heads[1])
	}
	if state.repairs != 1 {
		t.Fatalf("conflict repairs = %d, want 1", state.repairs)
	}
	if refs := gitFixture(t, c.clone, "for-each-ref", "--format=%(refname) %(objectname)", "refs/dumb-factory/"); refs != "" {
		t.Fatalf("preserved refs = %q, want none for the replaced merge", refs)
	}
	if len(c.prompts) != 2 || !strings.Contains(c.prompts[1], "## Check repair 1/2 of this merge") || !strings.Contains(c.prompts[1], heads[0]) {
		t.Fatalf("coder prompts = %d, want a conflict repair and a check repair naming %s", len(c.prompts), heads[0])
	}
	if c.tasks[1] != "- [x] 1.1 Done\n- [x] 1.2 Open\n" {
		t.Fatalf("checklist at the check repair = %q, want the restored resolution", c.tasks[1])
	}
}

func TestRecoveredConflictPushRereadsTheApproval(t *testing.T) {
	t.Run("Ready PR repair", func(t *testing.T) {
		c := newRecoveredConflictChecks(t, "revoke")
		c.worker.authorize = c.revokeWhenMarked
		if got := c.repair(readypr.Repair{Head: c.head, Conflict: true}); got != readypr.Escalated {
			t.Fatalf("outcome %s, want the push withheld", got)
		}
		c.requireKeptMerge()
	})
	t.Run("idle repair", func(t *testing.T) {
		c := newRecoveredConflictChecks(t, "revoke")
		p := idleRepairOf(c.readyRepairFixture)
		reads := 0
		p.approve = func(ctx context.Context, issue github.Issue) error {
			reads++
			return c.revokeWhenMarked(ctx, issue)
		}
		action, err := p.repair(context.Background(), c.snapshot, &prRepairState{})
		if err != nil || !action.stop || action.escalate != "" {
			t.Fatalf("action %+v, err %v; want the push withheld without escalation", action, err)
		}
		if reads != 2 {
			t.Fatalf("approval reads = %d, want one before and one after the checks", reads)
		}
		c.assertGone(c.wm.NamedWorktreePath("repair-pr-116"))
		c.requireKeptMerge()
	})
}
