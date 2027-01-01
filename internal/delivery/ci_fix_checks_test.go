package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

const ciFailedJobs = `{"total_count":1,"jobs":[{"id":42,"conclusion":"failure","steps":[{"name":"test","conclusion":"failure"}]}]}`

func runCIRunsGH(c testcmd.Command) int {
	if c.Arg(0) != "api" || !strings.Contains(c.Arg(1), "/actions/runs?") {
		return 1
	}
	testcmd.Append(os.Getenv("SETUP_LOG"), "runs\n")
	fmt.Print(testcmd.Read(os.Getenv("CI_RUNS")))
	return 0
}

type ciCheckFixture struct {
	*readyRepairFixture
	log         string
	fix         string
	failedRuns  string
	runs        func() string
	afterChecks func(*github.PRSnapshot)
}

func newCICheckFixture(t *testing.T, checks ...[2]string) *ciCheckFixture {
	t.Helper()
	f := newReadyCIFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	e := &ciCheckFixture{readyRepairFixture: f, log: filepath.Join(bin, "order")}
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("SETUP_LOG", e.log)
	t.Setenv("FIXTURE_EVENTS", filepath.Join(bin, "events"))
	cfg := f.step.Config
	cfg.Coder = config.AgentConfig{Provider: "claude", Binary: testcmd.Install(t, filepath.Join(bin, "coder"), "check-coder")}
	cfg.Repository = &config.RepositoryConfig{}
	for _, check := range checks {
		name, mode := check[0], check[1]
		program := testcmd.Install(t, filepath.Join(bin, "check-"+name), "check-command", name, mode)
		cfg.Repository.Checks = append(cfg.Repository.Checks, config.Check{Name: name, Run: []string{program, "--check", name}})
	}
	f.wm.AcceptIgnoredFiles(true)
	f.worker.reviewEnabled = false
	e.failedRuns = strings.NewReplacer(publishedSHA(0), f.head, "feat/issue-7-x", rsBranch, `"number": 9`, `"number": 116`).Replace(observedRunsJSON)
	e.runs = func() string { return e.failedRuns }
	f.worker.client = github.NewClient(func(_ context.Context, args ...string) (string, error) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "api repos/o/r/actions/runs?"):
			testcmd.Append(e.log, "runs\n")
			return e.runs(), nil
		case strings.Contains(call, "/attempts/2/jobs?"):
			return ciFailedJobs, nil
		case strings.HasSuffix(call, "--log-failed"):
			return "test failed", nil
		}
		return "", fmt.Errorf("unexpected gh %s", call)
	})
	f.pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		testcmd.Append(e.log, "snapshot\n")
		s := f.snapshot
		if e.checked() && e.afterChecks != nil {
			e.afterChecks(&s)
		}
		return s, nil
	}
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		testcmd.Append(e.log, "agent ci\n")
		commitFix(t, dir, "ci-fix.txt")
		e.fix = gitFixture(t, dir, "rev-parse", "HEAD")
		return fixSuccess()
	})
	return e
}

func (e *ciCheckFixture) fixHead() string {
	e.t.Helper()
	if !git.IsFullCommitSHA(e.fix) || e.fix == e.head {
		e.t.Fatalf("CI fix head = %q, want a new commit on %s", e.fix, e.head)
	}
	return e.fix
}

func (e *ciCheckFixture) request() readypr.Repair {
	return readypr.Repair{Head: e.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}}
}

func (e *ciCheckFixture) lines() []string {
	if !testcmd.Exists(e.log) {
		return nil
	}
	return strings.Split(strings.TrimSuffix(testcmd.Read(e.log), "\n"), "\n")
}

func (e *ciCheckFixture) checkRuns() []string {
	var runs []string
	for _, line := range e.lines() {
		if run, ok := strings.CutPrefix(line, "check "); ok {
			runs = append(runs, run)
		}
	}
	return runs
}

func (e *ciCheckFixture) checked() bool { return len(e.checkRuns()) > 0 }

func (e *ciCheckFixture) checkedHeads() []string {
	var heads []string
	for _, run := range e.checkRuns() {
		if head := strings.Fields(run)[1]; !slices.Contains(heads, head) {
			heads = append(heads, head)
		}
	}
	return heads
}

func (e *ciCheckFixture) count(line string) int {
	n := 0
	for _, got := range e.lines() {
		if got == line {
			n++
		}
	}
	return n
}

func (e *ciCheckFixture) afterLastCheck() []string {
	lines := e.lines()
	last := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "check ") {
			last = i
		}
	}
	return lines[last+1:]
}

func (e *ciCheckFixture) budget(path string) ciBudget {
	e.t.Helper()
	b, err := loadCI(path, rsPR)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *ciCheckFixture) preserved() string {
	return gitFixture(e.t, e.clone, "for-each-ref", "--format=%(objectname)", "refs/dumb-factory/preserved/")
}

func (e *ciCheckFixture) requireRuns(heads []string, names ...string) {
	e.t.Helper()
	var want []string
	for _, head := range heads {
		for _, name := range names {
			want = append(want, name+" "+head)
		}
	}
	if got := e.checkRuns(); !slices.Equal(got, want) {
		e.t.Fatalf("check runs = %q, want %q", got, want)
	}
}

func TestCIFixChecksPassBeforePush(t *testing.T) {
	e := newCICheckFixture(t, [2]string{"lint", "pass"}, [2]string{"test", "pass"})
	if got := e.repair(e.request()); got != "" {
		t.Fatalf("outcome %s", got)
	}
	pushed := e.remoteHead()
	if pushed == e.head || gitFixture(t, e.clone, "rev-parse", pushed+"^") != e.head {
		t.Fatalf("remote head = %s, want the CI fix on top of %s", pushed, e.head)
	}
	e.requireRuns([]string{pushed}, "lint", "test")
	if e.count("agent ci") != 1 || e.count("agent repair 1") != 0 {
		t.Fatalf("order = %q, want one CI turn and no check repair", e.lines())
	}
	if b := e.budget(e.path); b.Attempts != 1 || b.Handoff != "" {
		t.Fatalf("CI state = %+v, want one attempt without a handoff", b)
	}
}

func TestCIFixCheckRepairUsesNoCIAttempt(t *testing.T) {
	e := newCICheckFixture(t, [2]string{"lint", "pass"}, [2]string{"test", "fail-once"})
	if got := e.repair(e.request()); got != "" {
		t.Fatalf("outcome %s", got)
	}
	heads := e.checkedHeads()
	if len(heads) != 2 {
		t.Fatalf("checked heads = %q, want the CI fix and its check repair", heads)
	}
	fix, repaired := heads[0], heads[1]
	e.requireRuns([]string{fix, repaired}, "lint", "test")
	if got := gitFixture(t, e.clone, "rev-parse", repaired+"^"); got != fix {
		t.Fatalf("parent of the repaired head = %s, want the CI fix %s", got, fix)
	}
	if got := e.remoteHead(); got != repaired {
		t.Fatalf("remote head = %s, want the checked head %s", got, repaired)
	}
	if e.count("agent ci") != 1 || e.count("agent repair 1") != 1 || e.count("agent repair 2") != 0 {
		t.Fatalf("order = %q, want one CI turn and one check repair", e.lines())
	}
	if b := e.budget(e.path); b.Attempts != 1 || b.Handoff != "" {
		t.Fatalf("CI state = %+v, want one attempt counted", b)
	}
}

func TestCIFixSpentCheckRepairsFailTheAttempt(t *testing.T) {
	e := newCICheckFixture(t, [2]string{"test", "fail"})
	writes := recordReadyReportWrites(t)
	if got := e.repair(e.request()); got != readypr.Escalated {
		t.Fatalf("outcome %s, want an escalation", got)
	}
	heads := e.checkedHeads()
	if len(heads) != 3 || len(e.checkRuns()) != 3 {
		t.Fatalf("check runs = %q, want one run before and after each of two repairs", e.checkRuns())
	}
	if e.count("agent ci") != 1 || e.count("agent repair 1") != 1 || e.count("agent repair 2") != 1 {
		t.Fatalf("order = %q, want one CI turn and two check repairs", e.lines())
	}
	e.assertNothingPublished()
	if got := e.preserved(); got != heads[2] {
		t.Fatalf("preserved = %q, want the commits kept at %s", got, heads[2])
	}
	b := e.budget(e.path)
	if b.Attempts != 1 || b.Handoff != ciChecksFailed("test") || !strings.Contains(string(b.Handoff), `"test"`) {
		t.Fatalf("CI state = %+v, want the counted attempt stopped with the check named", b)
	}
	if got := testcmd.Read(writes); got != "comment\nlabel\n" {
		t.Fatalf("report writes = %q, want one escalation", got)
	}
	before := e.lines()
	if got := e.repair(e.request()); got != readypr.Escalated {
		t.Fatalf("second outcome %s, want recovery stopped", got)
	}
	for _, line := range e.lines()[len(before):] {
		if strings.HasPrefix(line, "agent ") || strings.HasPrefix(line, "check ") {
			t.Fatalf("recovery continued after spent check repairs: %q", e.lines()[len(before):])
		}
	}
	if b := e.budget(e.path); b.Attempts != 1 {
		t.Fatalf("CI attempts = %d, want one", b.Attempts)
	}
}

func TestCIFixRechecksPRAndFailedRunAfterChecks(t *testing.T) {
	t.Run("order", func(t *testing.T) {
		e := newCICheckFixture(t, [2]string{"test", "pass"})
		if got := e.repair(e.request()); got != "" {
			t.Fatalf("outcome %s", got)
		}
		after := e.afterLastCheck()
		if !slices.Contains(after, "runs") || !slices.Contains(after, "snapshot") {
			t.Fatalf("after the checks = %q, want the failed run and the PR read again", after)
		}
	})
	t.Run("failed run", func(t *testing.T) {
		e := newCICheckFixture(t, [2]string{"test", "pass"})
		recordReadyReportWrites(t)
		e.runs = func() string {
			if e.checked() {
				return strings.Replace(e.failedRuns, `"run_attempt": 2`, `"run_attempt": 3`, 1)
			}
			return e.failedRuns
		}
		if got := e.repair(e.request()); got != readypr.Escalated {
			t.Fatalf("outcome %s, want an escalation", got)
		}
		if len(e.checkRuns()) != 1 {
			t.Fatalf("check runs = %q, want one", e.checkRuns())
		}
		e.assertNothingPublished()
		if b := e.budget(e.path); b.Handoff != ciUnsafe || b.Attempts != 1 {
			t.Fatalf("CI state = %+v, want an unsafe handoff", b)
		}
	})
	t.Run("PR", func(t *testing.T) {
		e := newCICheckFixture(t, [2]string{"test", "pass"})
		e.afterChecks = func(s *github.PRSnapshot) { s.State = "CLOSED" }
		if got := e.repair(e.request()); got != readypr.Closed {
			t.Fatalf("outcome %s, want the closed PR", got)
		}
		if len(e.checkRuns()) != 1 {
			t.Fatalf("check runs = %q, want one", e.checkRuns())
		}
		e.assertNothingPublished()
	})
}

func recordApproval(e *ciCheckFixture, refuse func() bool) func(context.Context, github.Issue) error {
	return func(_ context.Context, issue github.Issue) error {
		testcmd.Append(e.log, "approval\n")
		if issue.Number != 97 {
			e.t.Errorf("approval read for issue #%d", issue.Number)
		}
		if refuse() {
			return github.ErrApprovalRefused
		}
		return nil
	}
}

func (e *ciCheckFixture) afterCIFix() bool { return e.count("agent ci") > 0 }

func (e *ciCheckFixture) requireApprovalAroundChecks(beforeChecks int) {
	e.t.Helper()
	lines := e.lines()
	turn := slices.Index(lines, "agent ci")
	first := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "check ") })
	if turn < 0 || first < turn {
		e.t.Fatalf("order = %q, want the checks after the CI turn", lines)
	}
	reads := 0
	for _, line := range lines[turn:first] {
		if line == "approval" {
			reads++
		}
	}
	after := e.afterLastCheck()
	if lines[first-1] != "approval" || reads != beforeChecks || len(after) == 0 || after[0] != "approval" {
		e.t.Fatalf("order = %q, want %d approval reads after the CI turn, the last right before the checks, and one right after them",
			lines, beforeChecks)
	}
	if slices.Contains(after, "runs") {
		e.t.Fatalf("after the checks = %q, want no recheck after the refused approval", after)
	}
}

func (e *ciCheckFixture) requireReadyWithheld(got readypr.Outcome, runs int) {
	e.t.Helper()
	if got != readypr.Escalated {
		e.t.Fatalf("outcome %s, want the push withheld", got)
	}
	if n := len(e.checkRuns()); n != runs {
		e.t.Fatalf("check runs = %q, want %d", e.checkRuns(), runs)
	}
	e.assertNothingPublished()
	if got := e.preserved(); got != e.fixHead() {
		e.t.Fatalf("preserved = %q, want the CI fix %s", got, e.fixHead())
	}
}

func (e *ciCheckFixture) requireIdleWithheld(action conflictAction, err error, path string, runs int) {
	e.t.Helper()
	if err != nil || !action.stop || action.outcome != monitorEscalated || action.escalate != "" {
		e.t.Fatalf("action %+v, err %v, want the push withheld", action, err)
	}
	if n := len(e.checkRuns()); n != runs {
		e.t.Fatalf("check runs = %q, want %d", e.checkRuns(), runs)
	}
	e.assertNothingPublished()
	if got := gitFixture(e.t, e.clone, "rev-parse", "refs/heads/"+rsBranch); got != e.fixHead() {
		e.t.Fatalf("local branch = %s, want the CI fix %s", got, e.fixHead())
	}
	e.assertGone(e.wm.NamedWorktreePath("repair-pr-116"))
	if b, err := loadCI(path, rsPR); err != nil || b.Attempts != 1 || b.Handoff != "" {
		e.t.Fatalf("CI state = %+v, err %v, want one attempt without a handoff", b, err)
	}
}

func useIdleCI(t *testing.T, e *ciCheckFixture, branch string) (*publishedRepair, string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LocalAppData", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "gh"), "ci-runs-gh")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	runs := filepath.Join(bin, "runs.json")
	writeFixture(t, bin, "runs.json", strings.ReplaceAll(e.failedRuns, rsBranch, branch))
	t.Setenv("CI_RUNS", runs)
	p := idleRepairOf(e.readyRepairFixture)
	p.ci = &github.CIFailure{RunID: 7, Attempt: 2, Evidence: "TestBroken"}
	p.claimCheck = func(issue *github.Issue) claimCheck {
		return func(ctx context.Context, snap github.PRSnapshot) error {
			return verifyRepairClaim(ctx, e.worker.claim, "o/r", issue.Number, snap)
		}
	}
	build := p.newRepairer
	p.newRepairer = func(dir, branch, url, subject string, task taskPrompts, l *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, task, l)
		r.newCICoder = func(int) runner.Coder { return e.coder }
		r.snapshot = e.pending.observer.snapshot
		return r
	}
	path, err := ciPath("o/r", 116)
	if err != nil {
		t.Fatal(err)
	}
	return p, path
}

func TestCIFixApprovalRevokedDuringPassingCheck(t *testing.T) {
	t.Run("Ready PR repair", func(t *testing.T) {
		e := newCICheckFixture(t, [2]string{"test", "pass"})
		writes := recordReadyReportWrites(t)
		e.worker.authorize = recordApproval(e, e.checked)
		e.requireReadyWithheld(e.repair(e.request()), 1)
		e.requireApprovalAroundChecks(2)
		if b := e.budget(e.path); b.Attempts != 1 || b.Handoff != "" {
			t.Fatalf("CI state = %+v, want one attempt without a handoff", b)
		}
		if testcmd.Exists(writes) {
			t.Fatalf("report writes = %q, want none", testcmd.Read(writes))
		}
		if heads := e.checkedHeads(); !slices.Equal(heads, []string{e.fixHead()}) {
			t.Fatalf("checked heads = %q, want the CI fix %s", heads, e.fixHead())
		}
	})
	t.Run("idle repair", func(t *testing.T) {
		e := newCICheckFixture(t, [2]string{"test", "pass"})
		p, path := useIdleCI(t, e, rsBranch)
		p.approve = recordApproval(e, e.checked)
		action, err := p.repair(context.Background(), e.snapshot, &prRepairState{})
		e.requireIdleWithheld(action, err, path, 1)
		e.requireApprovalAroundChecks(1)
		if got := e.count("approval"); got != 2 {
			t.Fatalf("approval reads = %d in %q, want one before and one after the checks", got, e.lines())
		}
	})
}

func TestCIFixApprovalRevokedDuringCoderTurn(t *testing.T) {
	t.Run("Ready PR repair", func(t *testing.T) {
		e := newCICheckFixture(t, [2]string{"test", "pass"})
		recordReadyReportWrites(t)
		e.worker.authorize = recordApproval(e, e.afterCIFix)
		var waits []time.Duration
		build := e.worker.newRepairer
		e.worker.newRepairer = func(dir, branch, url, subject string, task taskPrompts, logger *slog.Logger) *conflictRepairer {
			r := build(dir, branch, url, subject, task, logger)
			r.sleep = func(ctx context.Context, d time.Duration) error {
				waits = append(waits, d)
				return ctx.Err()
			}
			return r
		}
		e.requireReadyWithheld(e.repair(e.request()), 0)
		var want []time.Duration
		for i := 0; i < 3; i++ {
			want = append(want, time.Second, 2*time.Second, 4*time.Second)
		}
		if !slices.Equal(waits, want) {
			t.Fatalf("PR read retries = %v, want %v", waits, want)
		}
		if b := e.budget(e.path); b.Attempts != 1 {
			t.Fatalf("CI state = %+v, want one attempt", b)
		}
	})
	t.Run("idle repair", func(t *testing.T) {
		e := newCICheckFixture(t, [2]string{"test", "pass"})
		p, path := useIdleCI(t, e, rsBranch)
		p.approve = recordApproval(e, e.afterCIFix)
		action, err := p.repair(context.Background(), e.snapshot, &prRepairState{})
		e.requireIdleWithheld(action, err, path, 0)
		if got := e.count("approval"); got != 1 {
			t.Fatalf("approval reads = %d in %q, want one refused read before the checks", got, e.lines())
		}
	})
}

func TestIdleCIRepairOfAMilestoneArchiveRunsNoChecks(t *testing.T) {
	e := newCICheckFixture(t, [2]string{"test", "fail"})
	branch := github.ArchiveBranchName(5)
	gitFixture(t, e.clone, "push", "-q", e.remote, e.head+":refs/heads/"+branch)
	p, _ := useIdleCI(t, e, branch)
	p.issue = func(context.Context, int) (*github.Issue, error) {
		t.Error("an issue was read for an archive PR")
		return nil, errors.New("no issue")
	}
	p.approve = func(context.Context, github.Issue) error {
		t.Error("an issue approval was read for an archive PR")
		return nil
	}
	e.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		testcmd.Append(e.log, "agent ci\n")
		commitFix(t, dir, "ci-fix.txt")
		return &runner.CoderResult{Status: "success", Branch: strPtr(branch)}, nil
	})
	e.snapshot.HeadRefName = branch
	e.snapshot.MilestoneNumber = 5
	action, err := p.repair(context.Background(), e.snapshot, &prRepairState{})
	if err != nil || action.stop {
		t.Fatalf("action %+v, err %v", action, err)
	}
	if runs := e.checkRuns(); len(runs) != 0 {
		t.Fatalf("check runs = %q, want none for an archive PR", runs)
	}
	pushed := gitFixture(t, e.remote, "rev-parse", "refs/heads/"+branch)
	if pushed == e.head || !git.IsFullCommitSHA(pushed) || e.count("agent ci") != 1 {
		t.Fatalf("archive head = %s, order %q, want the unchecked CI fix pushed", pushed, e.lines())
	}
	e.assertGone(e.wm.NamedWorktreePath("repair-pr-116"))
}
