package delivery

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/repocmd"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func TestRepositoryCommandsAreHostSteps(t *testing.T) {
	requireProcessTier(t)
	gittest.Isolate(t)
	work := t.TempDir()
	gittest.Git(t, work, false, "init", "-q")
	gittest.WriteFile(t, work, ".gitignore", "node_modules/\n")
	gittest.CommitAll(t, work, "initial")
	bin := t.TempDir()
	setup := testcmd.Install(t, filepath.Join(bin, "setup"), "touch", filepath.Join(work, "node_modules", "dep"))
	gittest.WriteFile(t, work, "node_modules/.keep", "")
	check := testcmd.Install(t, filepath.Join(bin, "check"), "fail")

	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	ctx := withTrace(context.Background(), tr)
	r := repocmd.Runner{Dir: work, Timeout: time.Minute}

	if res := tracedRepositoryCommand(ctx, roleSetup, "", r, []string{setup, "ci"}); !res.Passed() {
		t.Fatalf("setup = %+v, err %v, want a pass", res, res.Err())
	}
	tr.stage(store.StagePublishingPR)
	if res := tracedRepositoryCommand(ctx, roleCheck, "test", r, []string{check}); res.Outcome != repocmd.Failed {
		t.Fatalf("check = %+v, want a failure", res)
	}
	tracedRepositoryCommand(ctx, roleCheck, "lint", r, []string{check})
	tr.finish(store.StatusFailed, store.StageFailed, "checks failed")

	run := runForIssue(t, env.runs(), 7)
	if len(run.Steps) != 3 {
		t.Fatalf("steps = %d, want 3", len(run.Steps))
	}
	checkStep(t, run.Steps[0], store.BlueprintIssue, store.StageIDSetup, workerHost, roleSetup, 1, 0, store.StepStatusSuccess)
	checkStep(t, run.Steps[1], store.BlueprintIssue, store.StageIDCheck, workerHost, roleCheck, 1, 0, store.StepStatusFailed)
	checkStep(t, run.Steps[2], store.BlueprintIssue, store.StageIDCheck, workerHost, roleCheck, 2, 0, store.StepStatusFailed)
	if got := run.Steps[0].Summary; got != setup+" ci: passed" {
		t.Errorf("setup summary = %q", got)
	}
	if got := run.Steps[1].Summary; !strings.HasPrefix(got, "test: ") || !strings.Contains(got, "exit code 7") {
		t.Errorf("check summary = %q, want the name and the exit code", got)
	}
	for _, s := range run.Steps {
		if s.Provider != "" || s.Model != "" {
			t.Errorf("host step %s names a provider %q or model %q", stepSummary(s), s.Provider, s.Model)
		}
	}
	stages := map[string]store.Stage{}
	for _, transition := range run.StageTransitions {
		if transition.StageID != "" {
			stages[transition.StageID] = transition.Stage
		}
	}
	if stages[store.StageIDSetup] != store.StagePreparingWorktree || stages[store.StageIDCheck] != store.StagePublishingPR {
		t.Errorf("stages = %v, want setup while preparing and checks in the current stage", stages)
	}
}

func TestRepositoryCommandStepWithoutTrace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := tracedRepositoryCommand(ctx, roleCheck, "test", repocmd.Runner{Dir: t.TempDir()}, []string{"check"})
	if res.Outcome != repocmd.Canceled || !errors.Is(res.Err(), context.Canceled) {
		t.Fatalf("result = %+v, want a cancellation", res)
	}
}

func TestRepositoryCommandStatus(t *testing.T) {
	cases := []struct {
		res  repocmd.Result
		want string
	}{
		{repocmd.Result{Outcome: repocmd.Passed}, store.StepStatusSuccess},
		{repocmd.Result{Outcome: repocmd.Failed}, store.StepStatusFailed},
		{repocmd.Result{Outcome: repocmd.TimedOut}, store.StepStatusTimedOut},
		{repocmd.Result{Outcome: repocmd.Canceled}, store.StepStatusCanceled},
		{repocmd.Result{Outcome: repocmd.Passed, Changed: []string{"new.txt"}}, store.StepStatusError},
		{repocmd.Result{Outcome: repocmd.Failed, Changed: []string{"new.txt"}}, store.StepStatusError},
		{repocmd.Result{Outcome: repocmd.Failed, Cause: errors.New("start")}, store.StepStatusError},
	}
	for _, c := range cases {
		if got := repositoryCommandStatus(c.res); got != c.want {
			t.Errorf("status(%+v) = %q, want %q", c.res, got, c.want)
		}
	}
	changed := repocmd.Result{Args: []string{"npm"}, Outcome: repocmd.Passed, Changed: []string{"a.txt"}}
	if got := repositoryCommandSummary("setup", changed); !strings.Contains(got, `"a.txt"`) {
		t.Errorf("summary = %q, want the path", got)
	}
}
