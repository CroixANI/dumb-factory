package delivery

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func (c *checkEnv) runWithController(signal func(*shutdown.Controller)) Result {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	controller := shutdown.New(ctx)
	if signal != nil {
		go signal(controller)
	}
	got, _ := c.run(controller.Execution())
	return got
}

func (c *checkEnv) quotaOnFirstRepair() {
	c.cfg.Coder.Binary = testcmd.Install(c.t, filepath.Join(c.bin, "coder"), "check-coder", "quota")
}

func (c *checkEnv) checkStatuses() []string {
	var statuses []string
	for _, step := range c.stepsWith(store.StageIDCheck) {
		statuses = append(statuses, step.Status)
	}
	return statuses
}

func (c *checkEnv) requireCheckStatuses(want ...string) {
	c.t.Helper()
	if got := c.checkStatuses(); !slices.Equal(got, want) {
		c.t.Fatalf("check step statuses = %v, want %v", got, want)
	}
}

func (c *checkEnv) checkedHeads() []string {
	var heads []string
	for _, run := range c.checkRuns() {
		heads = append(heads, strings.Fields(run)[1])
	}
	return heads
}

func TestFirstSignalStartsNoCheckRepair(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mode   string
		before bool
	}{
		{"failure after a signal before the checks", "fail", true},
		{"failure after a signal during the checks", "wait-fail", false},
		{"pass after a signal before the checks", "pass", true},
		{"pass after a signal during the checks", "wait-pass", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCheckEnv(t, "subprocess")
			c.checks(c.check("test", tc.mode))
			var signal func(*shutdown.Controller)
			if !tc.before {
				signal = func(controller *shutdown.Controller) {
					testcmd.AwaitFile(t, filepath.Join(c.bin, "test.started"))
					controller.Stop()
					testcmd.Write(filepath.Join(c.bin, "test.release"), "")
				}
			}
			if tc.before {
				gate := implementationTestGate(nil)
				asked := 0
				gate.authorize = func(ctx context.Context, _ github.Issue) error {
					asked++
					if asked == 2 {
						shutdown.From(ctx).Stop()
					}
					return nil
				}
				c.w.gate = gate
			}
			got := c.runWithController(signal)
			if got != ResultCanceled {
				t.Fatalf("result = %v, want canceled\n%s", got, logText(c.logs))
			}
			if c.turns() != 1 || len(c.checkRuns()) != 1 {
				t.Fatalf("order = %q, want the implementation and one check run", c.order())
			}
			head := c.localHead()
			c.requireRuns([]string{head}, "test")
			if strings.HasSuffix(tc.mode, "pass") {
				c.requirePublished(head)
				c.requireCheckStatuses(store.StepStatusSuccess)
				return
			}
			c.requireWithheld(head)
			c.requireCheckStatuses(store.StepStatusFailed)
			if repairs := c.stepsWith(store.StageIDCheckRepair); len(repairs) != 0 {
				t.Fatalf("check repair steps = %d, want none", len(repairs))
			}
			c.requireLog("withholding publication during shutdown: no check repair starts", "branch="+c.branch(), `check \"test\" failed on `+head)
		})
	}
}

func TestSecondSignalCancelsACheck(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.checks(c.check("test", "hold"), c.check("lint", "pass"))
	started := time.Now()
	got := c.runWithController(func(controller *shutdown.Controller) {
		testcmd.AwaitFile(t, filepath.Join(c.bin, "test.started"))
		controller.Force()
	})
	if got != ResultCanceled {
		t.Fatalf("result = %v, want canceled\n%s", got, logText(c.logs))
	}
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Errorf("the check was not stopped: %s", elapsed)
	}
	if c.turns() != 1 || len(c.checkRuns()) != 1 {
		t.Fatalf("order = %q, want the implementation and one canceled check", c.order())
	}
	c.requireWithheld(c.localHead())
	c.requireCheckStatuses(store.StepStatusCanceled)
	if repairs := c.stepsWith(store.StageIDCheckRepair); len(repairs) != 0 {
		t.Fatalf("check repair steps = %d, want none", len(repairs))
	}
	c.requireLog("check stopped by shutdown", "host check canceled by shutdown; it counts as neither a pass nor a failure")
	if text := logText(c.logs); strings.Contains(text, "level=ERROR") || strings.Contains(text, "check failed") {
		t.Fatalf("the canceled check was reported as a failure:\n%s", text)
	}
}

func TestCheckTimeoutUsesACheckRepair(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.checks(c.check("test", "hold-once"))
	c.cfg.Repository.CheckTimeout = 1
	if got := c.runUntilPublished(); got != ResultCanceled {
		t.Fatalf("result = %v, want the published PR left for review\n%s", got, logText(c.logs))
	}
	heads := c.checkedHeads()
	if len(heads) != 2 || heads[0] == heads[1] {
		t.Fatalf("checked heads = %v, want a run before and after one repair", heads)
	}
	c.requirePublished(heads[1])
	if c.turns() != 2 {
		t.Fatalf("coder turns = %d, want the implementation and one check repair", c.turns())
	}
	if prompt := c.read(filepath.Join(c.bin, "repair-1.prompt")); !strings.Contains(prompt, "time limit of 1s") {
		t.Fatalf("repair prompt does not name the time limit:\n%s", prompt)
	}
	c.requireCheckStatuses(store.StepStatusTimedOut, store.StepStatusSuccess)
}

func TestQuotaPauseKeepsTheCheckRepairBudget(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.quotaOnFirstRepair()
	c.checks(c.check("test", "fail"))
	c.w.gate = implementationTestGate(nil)
	revalidated := 0
	c.w.revalidate = func(context.Context, int) error {
		revalidated++
		return nil
	}
	if got := c.runUntilPublished(); got != ResultFailed {
		t.Fatalf("result = %v, want failed after the check repairs\n%s", got, logText(c.logs))
	}
	heads := c.checkedHeads()
	if len(heads) != 3 {
		t.Fatalf("checked heads = %v, want one run before and after each of two repairs", heads)
	}
	want := "agent implement\ncheck test " + heads[0] + "\nquota repair 1\nagent repair 1\ncheck test " + heads[1] +
		"\nagent repair 2\ncheck test " + heads[2] + "\n"
	if got := c.order(); got != want {
		t.Fatalf("order = %q, want %q\n%s", got, want, logText(c.logs))
	}
	if revalidated != 1 {
		t.Errorf("revalidations = %d, want 1", revalidated)
	}
	c.requireWithheld(heads[2])
	c.requireLog("check repair paused by provider quota; keeping worktree and check repair budget",
		"resuming check repair after quota pause", `still fails on `+heads[2]+` after 2 check repairs`)
}

func TestProviderExhaustionDuringACheckRepairUnderOnce(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.quotaOnFirstRepair()
	c.checks(c.check("test", "fail"))
	gate := newProviderGate(nil, nil, true, "claude", discardLogger())
	c.w.gate = gate
	if got := c.runUntilPublished(); got != ResultFailed {
		t.Fatalf("result = %v, want failed\n%s", got, logText(c.logs))
	}
	heads := c.checkedHeads()
	if len(heads) != 1 {
		t.Fatalf("checked heads = %v, want one run", heads)
	}
	if got, want := c.order(), "agent implement\ncheck test "+heads[0]+"\nquota repair 1\n"; got != want {
		t.Fatalf("order = %q, want %q", got, want)
	}
	if exhausted := gate.ExhaustedProviders(); len(exhausted) != 1 || !strings.HasPrefix(exhausted[0], "claude@") {
		t.Fatalf("exhausted providers = %v, want claude", exhausted)
	}
	c.requireWithheld(heads[0])
	c.requireLog("check repair stopped by provider quota; withholding publication", "branch="+c.branch())
	if text := logText(c.logs); strings.Contains(text, "resuming check repair") {
		t.Fatalf("the check repair waited under --once:\n%s", text)
	}
}
