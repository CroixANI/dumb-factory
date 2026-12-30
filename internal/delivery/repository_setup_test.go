package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const setupFailedResult = `{"type":"result","subtype":"success","structured_output":{"status":"failed","branch":null,"prUrl":null,"summary":"stop","files":[]}}`

func runSetupCommand(c testcmd.Command) int {
	testcmd.Append(os.Getenv("SETUP_LOG"), strings.Join(append([]string{c.Data[0]}, c.Args...), " ")+"\n")
	switch c.Data[1] {
	case "fail":
		fmt.Fprintln(os.Stderr, "setup broke")
		return 3
	case "ignored":
		testcmd.Must(os.MkdirAll("node_modules", 0o700))
		testcmd.Write(filepath.Join("node_modules", "dep.js"), "dependency\n")
	case "untracked":
		testcmd.Write("setup-output.txt", "left behind\n")
	case "hold":
		testcmd.Write(c.File(c.Data[0]+".started"), "")
		time.Sleep(30 * time.Second)
	}
	return 0
}

func runSetupGit(c testcmd.Command) int {
	for i, arg := range c.Args {
		if arg == "remote" && c.Arg(i+1) == "get-url" {
			fmt.Println("https://github.com/o/r.git")
			return 0
		}
	}
	return testcmd.Run(os.Getenv("REAL_GIT"), c.Args...)
}

func runSetupCoder(c testcmd.Command) int {
	c.Input()
	testcmd.Append(os.Getenv("SETUP_LOG"), "agent\n")
	if c.Data[0] == "quota" && !testcmd.Exists(c.File("quota-done")) {
		testcmd.Write(c.File("quota-done"), "")
		fmt.Println(limitEnvelope)
		return 1
	}
	fmt.Println(setupFailedResult)
	return 0
}

type setupEnv struct {
	*matrixEnv
	t    *testing.T
	w    *issueWorker
	bin  string
	log  string
	logs *syncBuffer
	tele *teleEnv
}

func newSetupEnv(t *testing.T, coder string) *setupEnv {
	t.Helper()
	e := newMatrixEnv(t, matrixCell{}, "", false)
	writeFixture(t, e.repo, filepath.Join(".git", "info", "exclude"), "node_modules/\n")
	s := &setupEnv{matrixEnv: e, t: t, bin: t.TempDir(), log: filepath.Join(t.TempDir(), "order"), logs: &syncBuffer{}, tele: startTeleEnv(t, 1, nil)}
	t.Setenv("SETUP_LOG", s.log)
	gitBin := t.TempDir()
	testcmd.Install(t, filepath.Join(gitBin, "git"), "setup-git")
	t.Setenv("PATH", gitBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	e.cfg.Coder = config.AgentConfig{Provider: "claude", Binary: testcmd.Install(t, filepath.Join(s.bin, "coder"), "setup-coder", coder)}
	e.cfg.Repository = &config.RepositoryConfig{}
	e.wm.AcceptIgnoredFiles(true)
	s.w = &issueWorker{cfg: e.cfg, repoRoot: e.repo, logDir: e.logDir, wm: e.wm, registry: e.registry,
		logger: slog.New(slog.NewTextHandler(s.logs, nil)), tele: s.tele.tele}
	return s
}

func (s *setupEnv) command(name, action string) []string {
	s.t.Helper()
	return []string{testcmd.Install(s.t, filepath.Join(s.bin, name), "setup-command", name, action), "--step", name}
}

func (s *setupEnv) setup(commands ...[]string) {
	s.cfg.Repository.SetupCommands = commands
}

func (s *setupEnv) order() string {
	b, err := os.ReadFile(s.log)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		s.t.Fatal(err)
	}
	return string(b)
}

func (s *setupEnv) run(ctx context.Context) (Result, *launch.Attempt) {
	s.t.Helper()
	ctx, attempt := launch.Track(ctx, nil)
	return s.w.run(ctx, 1, *s.issue()), attempt
}

func (s *setupEnv) runWithTimeout() (Result, *launch.Attempt) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return s.run(ctx)
}

func (s *setupEnv) steps() []store.Step {
	s.t.Helper()
	return runForIssue(s.t, s.tele.runs(), matrixIssue).Steps
}

func (s *setupEnv) requireLog(parts ...string) {
	s.t.Helper()
	text := logText(s.logs)
	for _, part := range parts {
		if !strings.Contains(text, part) {
			s.t.Fatalf("missing %q in the log:\n%s", part, text)
		}
	}
}

func (s *setupEnv) requireWorktreeRemoved() {
	s.t.Helper()
	if _, err := os.Stat(s.wm.WorktreePath(matrixIssue)); !errors.Is(err, os.ErrNotExist) {
		s.t.Fatalf("worktree after the attempt: %v", err)
	}
}

func setupLine(name string) string {
	return name + " --step " + name + "\n"
}

func TestSetupRunsInOrderOnceBeforeTheAgent(t *testing.T) {
	s := newSetupEnv(t, "plain")
	s.setup(s.command("first", "pass"), s.command("second", "ignored"))
	if got, _ := s.runWithTimeout(); got != ResultFailed {
		t.Fatalf("result = %v, want the failed coder result\n%s", got, logText(s.logs))
	}
	if got, want := s.order(), setupLine("first")+setupLine("second")+"agent\n"; got != want {
		t.Fatalf("order = %q, want %q", got, want)
	}
	s.requireLog("setup command passed", "coder did not produce a mergeable PR")
	s.requireWorktreeRemoved()
	steps := s.steps()
	if len(steps) != 3 {
		t.Fatalf("steps = %d, want two setup commands and the agent", len(steps))
	}
	checkStep(t, steps[0], store.BlueprintIssue, store.StageIDSetup, workerHost, roleSetup, 1, 0, store.StepStatusSuccess)
	checkStep(t, steps[1], store.BlueprintIssue, store.StageIDSetup, workerHost, roleSetup, 2, 0, store.StepStatusSuccess)
	if steps[2].StageID != stageIDImplementation || steps[2].WorkerID == workerHost {
		t.Errorf("third step = %s, want the implementation", stepSummary(steps[2]))
	}
}

func TestSetupFailureEndsTheAttemptBeforeTheAgent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		commands func(*setupEnv) [][]string
		timeout  int
		order    string
		statuses []string
		log      []string
	}{
		{"first failure", func(s *setupEnv) [][]string {
			return [][]string{s.command("first", "pass"), s.command("second", "fail"), s.command("third", "pass")}
		}, 0, setupLine("first") + setupLine("second"), []string{store.StepStatusSuccess, store.StepStatusFailed},
			[]string{"exit code 3", "setup broke", "command 2 of 3"}},
		{"time limit", func(s *setupEnv) [][]string {
			return [][]string{s.command("first", "hold"), s.command("second", "pass")}
		}, 1, setupLine("first"), []string{store.StepStatusTimedOut}, []string{"time limit of 1s", "command 1 of 2"}},
		{"file that Git does not ignore", func(s *setupEnv) [][]string {
			return [][]string{s.command("first", "untracked"), s.command("second", "pass")}
		}, 0, setupLine("first"), []string{stepStatusError}, []string{`\"setup-output.txt\"`, "does not ignore"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSetupEnv(t, "plain")
			s.setup(tc.commands(s)...)
			s.cfg.Repository.CheckTimeout = tc.timeout
			started := time.Now()
			got, attempt := s.runWithTimeout()
			if got != ResultFailed {
				t.Fatalf("result = %v, want failed\n%s", got, logText(s.logs))
			}
			if elapsed := time.Since(started); elapsed > 20*time.Second {
				t.Errorf("the attempt took %s", elapsed)
			}
			if s.order() != tc.order {
				t.Fatalf("order = %q, want %q", s.order(), tc.order)
			}
			if err := attempt.FailureBeforeStart(); err == nil || !errors.Is(err, errSetupFailed) {
				t.Errorf("failure before start = %v, want a setup failure", err)
			}
			s.requireLog(append([]string{"failed to set up worktree"}, tc.log...)...)
			s.requireWorktreeRemoved()
			steps := s.steps()
			if len(steps) != len(tc.statuses) {
				t.Fatalf("steps = %d, want %d setup commands", len(steps), len(tc.statuses))
			}
			for i, status := range tc.statuses {
				checkStep(t, steps[i], store.BlueprintIssue, store.StageIDSetup, workerHost, roleSetup, i+1, 0, status)
			}
		})
	}
}

func TestSetupRunsOnceAcrossAQuotaPause(t *testing.T) {
	s := newSetupEnv(t, "quota")
	s.setup(s.command("first", "pass"))
	s.w.gate = implementationTestGate(nil)
	revalidated := 0
	s.w.revalidate = func(context.Context, int) error {
		revalidated++
		return nil
	}
	if got, _ := s.runWithTimeout(); got != ResultFailed {
		t.Fatalf("result = %v, want the failed coder result\n%s", got, logText(s.logs))
	}
	if got, want := s.order(), setupLine("first")+"agent\nagent\n"; got != want {
		t.Fatalf("order = %q, want %q\n%s", got, want, logText(s.logs))
	}
	if revalidated != 1 {
		t.Errorf("revalidations = %d, want 1", revalidated)
	}
	s.requireLog("resuming implementation after quota pause")
}

func TestSetupRequiresTheCurrentApproval(t *testing.T) {
	s := newSetupEnv(t, "plain")
	s.setup(s.command("first", "pass"))
	gate := newProviderGate(nil, nil, false, "claude", discardLogger())
	var asked []int
	gate.authorize = func(_ context.Context, issue github.Issue) error {
		asked = append(asked, issue.Number)
		return errors.New("approval revoked")
	}
	s.w.gate = gate
	got, attempt := s.runWithTimeout()
	if got != ResultFailed {
		t.Fatalf("result = %v, want failed", got)
	}
	if s.order() != "" || len(asked) != 1 || asked[0] != matrixIssue {
		t.Fatalf("order = %q, approvals asked for %v, want no command and one check of #%d", s.order(), asked, matrixIssue)
	}
	if err := attempt.FailureBeforeStart(); err == nil || !strings.Contains(err.Error(), "approval revoked") {
		t.Errorf("failure before start = %v", err)
	}
	s.requireLog("confirm the issue approval before setup")
	s.requireWorktreeRemoved()
	if steps := s.steps(); len(steps) != 0 {
		t.Errorf("steps = %d, want none", len(steps))
	}
}

func TestSetupRequiresTheVerifiedBaseCommit(t *testing.T) {
	s := newSetupEnv(t, "plain")
	s.setup(s.command("first", "pass"))
	dir, base, err := s.wm.PrepareIssue(context.Background(), matrixIssue)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, "moved.txt", "moved\n")
	gitFixture(t, dir, "add", "moved.txt")
	gitFixture(t, dir, "commit", "-q", "-m", "moved")
	err = s.w.setUpWorktree(context.Background(), discardLogger(), matrixIssue, dir, base)
	if err == nil || !strings.Contains(err.Error(), "want base commit") || errors.Is(err, errSetupFailed) {
		t.Fatalf("setup = %v, want a refused checkout", err)
	}
	if s.order() != "" {
		t.Fatalf("order = %q, want no command", s.order())
	}
}

func TestSetupStopsOnShutdownSignals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal func(*shutdown.Controller)
		before bool
	}{
		{"first signal before setup", func(c *shutdown.Controller) { c.Stop() }, true},
		{"first signal during setup", func(c *shutdown.Controller) { c.Stop() }, false},
		{"second signal during setup", func(c *shutdown.Controller) { c.Force() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSetupEnv(t, "plain")
			s.setup(s.command("first", "hold"), s.command("second", "pass"))
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			controller := shutdown.New(ctx)
			if tc.before {
				tc.signal(controller)
			} else {
				go func() {
					testcmd.AwaitFile(t, filepath.Join(s.bin, "first.started"))
					tc.signal(controller)
				}()
			}
			started := time.Now()
			got, _ := s.run(controller.Execution())
			if got != ResultCanceled {
				t.Fatalf("result = %v, want canceled\n%s", got, logText(s.logs))
			}
			if elapsed := time.Since(started); elapsed > 20*time.Second {
				t.Errorf("the setup command was not stopped: %s", elapsed)
			}
			want := setupLine("first")
			if tc.before {
				want = ""
			}
			if s.order() != want {
				t.Fatalf("order = %q, want %q", s.order(), want)
			}
			if text := logText(s.logs); strings.Contains(text, "level=ERROR") || strings.Contains(text, "level=WARN msg=\"failed to set up worktree") {
				t.Fatalf("the stop was reported as a setup failure:\n%s", text)
			}
			s.requireWorktreeRemoved()
			steps := s.steps()
			if tc.before {
				if len(steps) != 0 {
					t.Fatalf("steps = %d, want none", len(steps))
				}
				return
			}
			s.requireLog("setup command stopped by shutdown")
			if len(steps) != 1 {
				t.Fatalf("steps = %d, want one setup command", len(steps))
			}
			checkStep(t, steps[0], store.BlueprintIssue, store.StageIDSetup, workerHost, roleSetup, 1, 0, store.StepStatusCanceled)
		})
	}
}

func TestArchivesRunNoSetupOrChecks(t *testing.T) {
	for _, feature := range []bool{false, true} {
		t.Run(fmt.Sprintf("feature %t", feature), func(t *testing.T) {
			s := newSetupEnv(t, "plain")
			s.setup(s.command("first", "pass"))
			s.cfg.Repository.Checks = []config.Check{{Name: "test", Run: s.command("check", "pass")}}
			gate := newProviderGate(nil, nil, true, "claude", discardLogger())
			a := archiveRunner{cfg: s.cfg, repoRoot: s.repo, logDir: s.logDir, wm: s.wm, logger: s.w.logger, registry: s.registry, gate: gate}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			var err error
			if feature {
				_, err = a.runFeature(ctx, FeatureArchiveAssignment{
					Feature:       9,
					Changes:       []string{"alpha"},
					Authorize:     func(context.Context) error { return nil },
					BeforePublish: func(context.Context, string) error { return nil },
				})
			} else {
				_, err = a.run(ctx, github.MilestoneInfo{Number: matrixMilestone, Title: "release/1.0.0"}, []string{"alpha"}, nil)
			}
			if err == nil {
				t.Fatal("archive succeeded with a failed coder result")
			}
			if got := s.order(); got != "agent\n" {
				t.Fatalf("order = %q, want only the archive agent\n%v", got, err)
			}
		})
	}
}
