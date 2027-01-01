package delivery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const checkFailureOutput = "FAIL: TestWidget\nwant 2, got 3\n"

func runCheckCommand(c testcmd.Command) int {
	name, mode := c.Data[0], c.Data[1]
	gitPath := os.Getenv("REAL_GIT")
	head, err := exec.Command(gitPath, "rev-parse", "HEAD").Output()
	testcmd.Must(err)
	testcmd.Append(os.Getenv("SETUP_LOG"), "check "+name+" "+strings.TrimSpace(string(head))+"\n")
	runs := c.File(name + ".runs")
	first := !testcmd.Exists(runs)
	testcmd.Append(runs, "run\n")
	switch mode {
	case "lint-busy", "lint-busy-once":
		if mode == "lint-busy-once" && !first {
			return 0
		}
		fmt.Fprintln(os.Stderr, "Error: parallel golangci-lint is running")
		fmt.Fprintln(os.Stderr, "The command is terminated due to an error: parallel golangci-lint is running")
		return 3
	case "fail-once":
		if !first {
			return 0
		}
	case "hold-once":
		if !first {
			return 0
		}
		time.Sleep(30 * time.Second)
		return 0
	case "hold":
		testcmd.Write(c.File(name+".started"), "")
		time.Sleep(30 * time.Second)
		return 0
	case "wait-pass", "wait-fail":
		testcmd.Write(c.File(name+".started"), "")
		awaitRelease(c.File(name + ".release"))
		if mode == "wait-pass" {
			return 0
		}
	case "fail":
	case "revoke":
		testcmd.Write(os.Getenv("APPROVAL_REVOKED"), "")
		return 0
	case "untracked":
		testcmd.Write("check-output.txt", "left behind\n")
		return 0
	case "commit", "commit-fail":
		testcmd.Must(exec.Command(gitPath, "commit", "-q", "--allow-empty", "-m", "moved by a check").Run())
		if mode == "commit" {
			return 0
		}
	default:
		return 0
	}
	fmt.Print(checkFailureOutput)
	return 1
}

func awaitRelease(path string) {
	deadline := time.Now().Add(30 * time.Second)
	for !testcmd.Exists(path) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

func runCheckCoder(c testcmd.Command) int {
	prompt := c.Input()
	testcmd.Write(c.File("last-coder.prompt"), prompt)
	_, rest, _ := strings.Cut(prompt, "has already checked out ")
	branch, _, _ := strings.Cut(rest, ". Edit files")
	testcmd.Write(os.Getenv("FIXTURE_EVENTS")+".branch", branch)
	turn := "implement"
	if strings.Contains(prompt, "## Review fix") {
		turn = "fix"
	}
	if _, after, ok := strings.Cut(prompt, "## Check repair "); ok {
		attempt, _, _ := strings.Cut(after, "/")
		turn = "repair " + attempt
		testcmd.Write(c.File("repair-"+attempt+".prompt"), prompt)
		if len(c.Data) > 0 && c.Data[0] == "quota" && !testcmd.Exists(c.File("quota-done")) {
			testcmd.Write(c.File("quota-done"), "")
			testcmd.Append(os.Getenv("SETUP_LOG"), "quota "+turn+"\n")
			fmt.Println(limitEnvelope)
			return 1
		}
	}
	testcmd.Append(os.Getenv("SETUP_LOG"), "agent "+turn+"\n")
	testcmd.Append("work.txt", turn+"\n")
	fmt.Printf(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","branch":%q,"prUrl":null,"prTitle":"Do X","summary":"done","files":["work.txt"]}}`+"\n", branch)
	return 0
}

type checkEnv struct {
	*setupEnv
	acp bool
}

func newCheckEnv(t *testing.T, transport string) *checkEnv {
	t.Helper()
	s := newSetupEnv(t, "plain")
	c := &checkEnv{setupEnv: s, acp: transport == "acp"}
	if c.acp {
		s.cfg.Coder = config.AgentConfig{Provider: "agy", Binary: testcmd.Install(t, filepath.Join(s.bin, "agy"), "retained-coder")}
		s.w.coderACP = acp.NativeCommand
	} else {
		s.cfg.Coder = config.AgentConfig{Provider: "claude", Binary: testcmd.Install(t, filepath.Join(s.bin, "coder"), "check-coder")}
	}
	return c
}

func (c *checkEnv) check(name, mode string) config.Check {
	c.t.Helper()
	return config.Check{Name: name, Run: []string{testcmd.Install(c.t, filepath.Join(c.bin, "check-"+name), "check-command", name, mode), "--check", name}}
}

func (c *checkEnv) checks(checks ...config.Check) {
	c.cfg.Repository.Checks = checks
}

func (c *checkEnv) runUntilPublished() Result {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	controller := shutdown.New(ctx)
	c.w.onPublished = func(string) { controller.Stop() }
	got, _ := c.run(controller.Execution())
	return got
}

func (c *checkEnv) branch() string {
	return strings.TrimSpace(c.read(c.events + ".branch"))
}

func (c *checkEnv) localHead() string {
	c.t.Helper()
	return gitFixture(c.t, c.repo, "rev-parse", "refs/heads/"+c.branch())
}

func (c *checkEnv) remoteHead() string {
	out, err := gitFixtureErr(c.remote, "rev-parse", "refs/heads/"+c.branch())
	if err != nil {
		return ""
	}
	return out
}

func (c *checkEnv) checkRuns() []string {
	var runs []string
	for _, line := range strings.Split(c.order(), "\n") {
		if strings.HasPrefix(line, "check ") {
			runs = append(runs, strings.TrimPrefix(line, "check "))
		}
	}
	return runs
}

func (c *checkEnv) turns() int {
	if c.acp {
		return strings.Count(c.read(filepath.Join(c.bin, "turns")), "\n")
	}
	return strings.Count(c.order(), "agent ")
}

func (c *checkEnv) requireRuns(heads []string, names ...string) {
	c.t.Helper()
	var want []string
	for _, head := range heads {
		for _, name := range names {
			want = append(want, name+" "+head)
		}
	}
	if got := c.checkRuns(); !slices.Equal(got, want) {
		c.t.Fatalf("check runs = %q, want %q\n%s", got, want, logText(c.logs))
	}
}

func (c *checkEnv) requirePublished(head string) {
	c.t.Helper()
	create := c.created()
	if create == "" || !strings.Contains(create, "--head "+c.branch()) {
		c.t.Fatalf("pr create = %q, want a PR from %s\n%s", create, c.branch(), logText(c.logs))
	}
	if got := c.remoteHead(); got != head {
		c.t.Fatalf("published head = %s, want the checked head %s", got, head)
	}
	c.requireLog("PR published during shutdown; it waits for human review")
}

func (c *checkEnv) requireWithheld(head string) {
	c.t.Helper()
	if create := c.created(); create != "" {
		c.t.Fatalf("pr create = %q, want no publication", create)
	}
	if got := c.remoteHead(); got != "" {
		c.t.Fatalf("branch reached the remote at %s", got)
	}
	if got := c.localHead(); got != head {
		c.t.Fatalf("local branch = %s, want %s", got, head)
	}
	c.requireWorktreeRemoved()
}

func (c *checkEnv) stepsWith(stageID string) []store.Step {
	var steps []store.Step
	for _, step := range c.steps() {
		if step.StageID == stageID {
			steps = append(steps, step)
		}
	}
	return steps
}

func transports() []string { return []string{"subprocess", "acp"} }

func (c *checkEnv) requireFocusedChecks() {
	c.t.Helper()
	prompt := c.read(filepath.Join(c.bin, "last-coder.prompt"))
	for _, want := range []string{"The host runs the declared repository checks", "Run focused tests", "Run any required checks the host does not cover",
		"to repeat those checks. If they include a test command, it also replaces any request for a broader or full run of that test suite.", "do not run the full suite yourself"} {
		if !strings.Contains(prompt, want) {
			c.t.Errorf("coder prompt lacks %q", want)
		}
	}
	for _, unwanted := range []string{"run the full required test suite", "Run every check in the working tree", "every other declared check again", "run them more broadly"} {
		if strings.Contains(prompt, unwanted) {
			c.t.Errorf("coder prompt repeats host checks: %q", unwanted)
		}
	}
}

func TestChecksPassBeforePublication(t *testing.T) {
	for _, transport := range transports() {
		t.Run(transport, func(t *testing.T) {
			c := newCheckEnv(t, transport)
			c.checks(c.check("lint", "pass"), c.check("test", "pass"))
			if got := c.runUntilPublished(); got != ResultCanceled {
				t.Fatalf("result = %v, want the published PR left for review\n%s", got, logText(c.logs))
			}
			head := c.localHead()
			c.requireRuns([]string{head}, "lint", "test")
			c.requirePublished(head)
			c.requireFocusedChecks()
			if c.turns() != 1 {
				t.Fatalf("coder turns = %d, want only the implementation", c.turns())
			}
			checks := c.stepsWith(store.StageIDCheck)
			if len(checks) != 2 {
				t.Fatalf("check steps = %d, want 2", len(checks))
			}
			for i, step := range checks {
				checkStep(t, step, store.BlueprintIssue, store.StageIDCheck, workerHost, roleCheck, i+1, 0, store.StepStatusSuccess)
			}
			if repairs := c.stepsWith(store.StageIDCheckRepair); len(repairs) != 0 {
				t.Fatalf("check repair steps = %d, want none", len(repairs))
			}
		})
	}
}

func (c *checkEnv) busyLint(mode string) config.Check {
	c.t.Helper()
	binary := testcmd.Install(c.t, filepath.Join(c.bin, "golangci-lint"), "check-command", "lint", mode)
	return config.Check{Name: "lint", Run: []string{binary, "run", "./..."}}
}

func TestTransientCheckDefaultWaitStopsOnShutdown(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.checks(c.busyLint("lint-busy-once"))
	head := gitFixture(t, c.repo, "rev-parse", "HEAD")
	verifications := 0
	host := c.w.newHostChecks(c.w.logger, c.repo, func(context.Context, string) error {
		verifications++
		return nil
	})
	controller := shutdown.New(context.Background())
	controller.Stop()
	if _, err := host.run(controller.Execution(), head); !errors.Is(err, errCheckCanceled) || !shutdown.IsStopped(err) {
		t.Fatalf("check error = %v, want retry canceled by shutdown", err)
	}
	c.requireRuns([]string{head}, "lint")
	if verifications != 1 {
		t.Fatalf("checkout verifications = %d, want only the initial verification", verifications)
	}
}

func TestTransientCheckRetriesOnlyBlockedCommand(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.w.checkSleep = noWait
	c.checks(c.check("first", "pass"), c.busyLint("lint-busy-once"), c.check("last", "pass"))
	if got := c.runUntilPublished(); got != ResultCanceled {
		t.Fatalf("result = %v, want the published PR left for review\n%s", got, logText(c.logs))
	}
	head := c.localHead()
	c.requireRuns([]string{head}, "first", "lint", "lint", "last")
	c.requirePublished(head)
	c.requireLog("retrying check after a transient failure", "retry=1")
	if c.turns() != 1 || len(c.stepsWith(store.StageIDCheckRepair)) != 0 {
		t.Fatalf("unexpected repair after a transient failure: %s", c.order())
	}
}

func TestTransientCheckExhaustionWithholdsPublication(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	var waits []time.Duration
	c.w.checkSleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	c.checks(c.busyLint("lint-busy"), c.check("last", "pass"))
	if got := c.runUntilPublished(); got != ResultFailed {
		t.Fatalf("result = %v, want failed\n%s", got, logText(c.logs))
	}
	head := c.localHead()
	c.requireRuns([]string{head}, "lint", "lint", "lint")
	c.requireWithheld(head)
	c.requireLog("still blocked after 2 retries")
	if want := []time.Duration{time.Second, 5 * time.Second}; !slices.Equal(waits, want) {
		t.Fatalf("check retries = %v, want %v", waits, want)
	}
	if c.turns() != 1 || len(c.stepsWith(store.StageIDCheckRepair)) != 0 {
		t.Fatalf("unexpected repair after retries: %s", c.order())
	}
}

func TestTransientCheckRetryRequiresApproval(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.w.checkSleep = noWait
	c.checks(c.busyLint("lint-busy-once"))
	gate := implementationTestGate(nil)
	asked := 0
	gate.authorize = func(context.Context, github.Issue) error {
		asked++
		if asked > 2 {
			return errors.New("approval revoked")
		}
		return nil
	}
	c.w.gate = gate
	if got := c.runUntilPublished(); got != ResultFailed {
		t.Fatalf("result = %v, want failed\n%s", got, logText(c.logs))
	}
	head := c.localHead()
	c.requireRuns([]string{head}, "lint")
	c.requireWithheld(head)
	c.requireLog("approval revoked")
}

func TestCheckRepairBeforePublication(t *testing.T) {
	for _, transport := range transports() {
		t.Run(transport, func(t *testing.T) {
			c := newCheckEnv(t, transport)
			c.checks(c.check("lint", "pass"), c.check("test", "fail-once"))
			if got := c.runUntilPublished(); got != ResultCanceled {
				t.Fatalf("result = %v, want the published PR left for review\n%s", got, logText(c.logs))
			}
			runs := c.checkRuns()
			if len(runs) != 4 {
				t.Fatalf("check runs = %q, want two runs of two checks", runs)
			}
			first, repaired := strings.Fields(runs[0])[1], c.localHead()
			if first == repaired {
				t.Fatalf("the repair left the head at %s", first)
			}
			c.requireRuns([]string{first, repaired}, "lint", "test")
			c.requirePublished(repaired)
			c.requireFocusedChecks()
			if c.turns() != 2 {
				t.Fatalf("coder turns = %d, want the implementation and one check repair", c.turns())
			}
			c.requireLog("check failed", "running coder to repair a failed check", "check repair committed", "new_head="+repaired)
			if !c.acp {
				prompt := c.read(filepath.Join(c.bin, "repair-1.prompt"))
				for _, want := range []string{"## Check repair 1/2", "check `test`", "at " + first + ", and it failed:", "exit code 1", fmt.Sprintf("%q", checkFailureOutput)} {
					if !strings.Contains(prompt, want) {
						t.Fatalf("repair prompt lacks %q:\n%s", want, prompt)
					}
				}
			}
			repairs := c.stepsWith(store.StageIDCheckRepair)
			if len(repairs) != 1 {
				t.Fatalf("check repair steps = %d, want 1", len(repairs))
			}
			checkStep(t, repairs[0], store.BlueprintIssue, store.StageIDCheckRepair, workerCoder, "fixing", 1, 0, store.StepStatusSuccess)
			statuses := []string{}
			for _, step := range c.stepsWith(store.StageIDCheck) {
				statuses = append(statuses, step.Status)
			}
			want := []string{store.StepStatusSuccess, store.StepStatusFailed, store.StepStatusSuccess, store.StepStatusSuccess}
			if !slices.Equal(statuses, want) {
				t.Fatalf("check step statuses = %v, want %v", statuses, want)
			}
		})
	}
}

func TestSpentCheckRepairsWithholdPublication(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.checks(c.check("test", "fail"))
	if got := c.runUntilPublished(); got != ResultFailed {
		t.Fatalf("result = %v, want failed\n%s", got, logText(c.logs))
	}
	runs := c.checkRuns()
	if len(runs) != 3 {
		t.Fatalf("check runs = %q, want one run before and after each of two repairs", runs)
	}
	var heads []string
	for _, run := range runs {
		heads = append(heads, strings.Fields(run)[1])
	}
	if heads[0] == heads[1] || heads[1] == heads[2] {
		t.Fatalf("check repairs did not move the head: %v", heads)
	}
	if got, want := c.order(), "agent implement\ncheck test "+heads[0]+"\nagent repair 1\ncheck test "+heads[1]+"\nagent repair 2\ncheck test "+heads[2]+"\n"; got != want {
		t.Fatalf("order = %q, want %q", got, want)
	}
	c.requireWithheld(heads[2])
	if got := gitFixture(t, c.repo, "show", c.branch()+":work.txt"); got != "implement\nrepair 1\nrepair 2" {
		t.Fatalf("committed work on the local branch = %q", got)
	}
	c.requireLog("withholding publication: host checks did not pass; the commits stay on the local branch",
		"branch="+c.branch(), `still fails on `+heads[2]+` after 2 check repairs`)
}

func TestChecksRequireTheCurrentApproval(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.checks(c.check("test", "pass"))
	gate := implementationTestGate(nil)
	asked := 0
	gate.authorize = func(_ context.Context, issue github.Issue) error {
		asked++
		if issue.Number != matrixIssue {
			return fmt.Errorf("approval asked for #%d", issue.Number)
		}
		if asked > 1 {
			return errors.New("approval revoked")
		}
		return nil
	}
	c.w.gate = gate
	if got := c.runUntilPublished(); got != ResultFailed {
		t.Fatalf("result = %v, want failed\n%s", got, logText(c.logs))
	}
	if runs := c.checkRuns(); len(runs) != 0 || asked != 2 {
		t.Fatalf("check runs = %q after %d approval reads, want none after the implementation and the check step", runs, asked)
	}
	if got := gitFixture(t, c.repo, "show", c.branch()+":work.txt"); got != "implement" {
		t.Fatalf("committed work on the local branch = %q", got)
	}
	c.requireWithheld(c.localHead())
	c.requireLog("confirm the issue approval before the checks", "approval revoked", "withholding publication")
}

func TestChangedHeadIsNotPublished(t *testing.T) {
	t.Run("after passing checks", func(t *testing.T) {
		c := newCheckEnv(t, "subprocess")
		c.checks(c.check("test", "commit"))
		if got := c.runUntilPublished(); got != ResultFailed {
			t.Fatalf("result = %v, want failed\n%s", got, logText(c.logs))
		}
		runs := c.checkRuns()
		if len(runs) != 1 || strings.Fields(runs[0])[1] == c.localHead() {
			t.Fatalf("check runs = %q, local head %s; want one run on the earlier head", runs, c.localHead())
		}
		c.requireWithheld(c.localHead())
		c.requireLog("failed to publish PR from host")
	})
	t.Run("before a check repair", func(t *testing.T) {
		c := newCheckEnv(t, "subprocess")
		c.checks(c.check("test", "commit-fail"))
		if got := c.runUntilPublished(); got != ResultFailed {
			t.Fatalf("result = %v, want failed\n%s", got, logText(c.logs))
		}
		if c.turns() != 1 {
			t.Fatalf("coder turns = %d, want no check repair on a changed head", c.turns())
		}
		c.requireWithheld(c.localHead())
		c.requireLog("verify the worktree before the checks", "want head", "withholding publication")
	})
}

func TestCommandChangesStartNoCheckRepair(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.checks(c.check("test", "untracked"))
	if got := c.runUntilPublished(); got != ResultFailed {
		t.Fatalf("result = %v, want failed\n%s", got, logText(c.logs))
	}
	if c.turns() != 1 || len(c.checkRuns()) != 1 {
		t.Fatalf("order = %q, want one check and no repair", c.order())
	}
	if create := c.created(); create != "" {
		t.Fatalf("pr create = %q, want no publication", create)
	}
	c.requireLog(`\"check-output.txt\"`, "does not ignore", "withholding publication")
}

func newMatrixChecks(t *testing.T, cell matrixCell, mode string) (*matrixEnv, string) {
	t.Helper()
	e := newMatrixEnv(t, cell, "resolve", false)
	log := filepath.Join(t.TempDir(), "order")
	t.Setenv("SETUP_LOG", log)
	program := testcmd.Install(t, filepath.Join(t.TempDir(), "check-test"), "check-command", "test", mode)
	e.cfg.Repository = &config.RepositoryConfig{Checks: []config.Check{{Name: "test", Run: []string{program}}}}
	return e, log
}

func TestSuppliedPRFailingACheckIsEscalated(t *testing.T) {
	e, log := newMatrixChecks(t, matrixCell{supplied: true}, "fail")
	head := e.headLocal()
	_, res, stop := e.publishIssue()
	if !stop || res != ResultEscalated {
		t.Fatalf("result = %v, %v; want escalation", res, stop)
	}
	if got := e.read(log); got != "check test "+head+"\n" {
		t.Fatalf("check runs = %q, want one run on the supplied head", got)
	}
	if e.headLocal() != head || e.headRemote() != head {
		t.Fatalf("heads changed: local %s, remote %s, want %s", e.headLocal(), e.headRemote(), head)
	}
}

func TestMilestoneArchiveRunsNoChecks(t *testing.T) {
	e, log := newMatrixChecks(t, matrixCell{archive: true}, "fail")
	pr, _, err := e.publishArchive()
	if err != nil {
		t.Fatalf("publishArchive: %v", err)
	}
	if pr.URL != testPRURL {
		t.Fatalf("archive PR = %+v", pr)
	}
	if got := e.read(log); got != "" {
		t.Fatalf("check runs = %q, want none", got)
	}
}
