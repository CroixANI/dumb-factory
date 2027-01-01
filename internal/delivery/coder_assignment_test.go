package delivery

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func runSettingsAgent(c testcmd.Command) int {
	c.Input()
	attempt := 1
	for testcmd.Exists(c.File(fmt.Sprintf("args-%d", attempt))) {
		attempt++
	}
	testcmd.Write(c.File(fmt.Sprintf("args-%d", attempt)), strings.Join(c.Args, "\n")+"\n")
	switch c.Data[0] {
	case "review":
		fmt.Println(`{"type":"result","subtype":"success","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`)
		return 0
	case "quota":
		if attempt == 1 {
			fmt.Println(limitEnvelope)
			return 1
		}
	}
	fmt.Println(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"work/issue-1-x","summary":"done"}}`)
	return 0
}

func settingsAgentArgs(t *testing.T, binary string, attempt int) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(testcmd.Read(filepath.Join(filepath.Dir(binary), fmt.Sprintf("args-%d", attempt))), "\n"), "\n")
}

func cliSettings(args []string) store.AgentSettings {
	var s store.AgentSettings
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--model":
			s.Model = args[i+1]
		case "--effort":
			s.Effort = args[i+1]
		}
	}
	return s
}

func assignmentConfig() *config.Config {
	return &config.Config{
		Repo:  "o/r",
		Coder: config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
		Reviewer: &config.ReviewerConfig{
			AgentConfig: config.AgentConfig{Provider: "codex", Model: "gpt-review", Effort: "medium"},
			MaxRounds:   2,
		},
		CoderLabelPairs: []config.CoderPair{
			{Model: "sonnet", Effort: "high"},
			{Model: "sonnet", Effort: "medium"},
			{Model: "opus", Effort: "high"},
			{Model: "haiku", Effort: "low"},
		},
	}
}

func issueWithLabels(number int, labels ...string) github.Issue {
	issue := github.Issue{Number: number}
	for _, l := range labels {
		issue.Labels = append(issue.Labels, github.Label{Name: l})
	}
	return issue
}

func innerCoder(t *testing.T, label string, c runner.Coder) *runner.SubprocessCoder {
	t.Helper()
	if fix, ok := c.(reviewFixCoder); ok {
		c = fix.Coder
	}
	if gated, ok := c.(gatedCoder); ok {
		c = gated.inner
	}
	s, ok := c.(*runner.SubprocessCoder)
	if !ok {
		t.Fatalf("%s coder = %T", label, c)
	}
	return s
}

func TestAssignedCoderSettingsStayWithTheAssignment(t *testing.T) {
	cfg := assignmentConfig()
	logger := discardLogger()
	gate := newConfiguredProviderGate(cfg.Coder, false, logger, nil)
	base := &issueWorker{cfg: cfg, logDir: "logs", slots: 2, logger: logger, gate: gate}
	issues := []github.Issue{issueWithLabels(1, "model:HAIKU", "Effort:low"), issueWithLabels(2, "bug")}
	want := []store.AgentSettings{{Model: "haiku", Effort: "low"}, {Model: "sonnet", Effort: "high"}}

	workers := make([]*issueWorker, len(issues))
	var wg sync.WaitGroup
	for i := range issues {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w, err := base.assign(issues[i])
			if err != nil {
				t.Error(err)
			}
			workers[i] = w
		}(i)
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	issues[0].Labels = []github.Label{{Name: "model:opus"}, {Name: "effort:high"}}

	for i, w := range workers {
		issue := &issues[i]
		loop := w.newReviewLoop(issue, testTask("p"), "dir", "branch", "url", logger)
		repair := w.newRepairer(issue, testTask("p"), "dir", "branch", logger)
		acpWorker := *w
		acpWorker.wm, acpWorker.coderACP = &git.WorktreeManager{}, acp.NativeCommand
		session := acpWorker.openIssueCoder(context.Background(), issue.Number, "dir").agent
		coders := map[string]runner.Coder{
			"implementation": w.newCoder("issue", logger),
			"review fix":     loop.newCoder(1),
			"conflict":       repair.newCoder(1),
			"CI fix":         repair.newCICoder(1),
		}
		for label, coder := range coders {
			s := innerCoder(t, label, coder)
			if got := (store.AgentSettings{Model: s.Model, Effort: s.Effort}); got != want[i] || s.EffectiveProvider() != "claude" || s.Binary != "claude" {
				t.Errorf("issue #%d %s coder = %+v, want %+v from provider claude", issue.Number, label, s, want[i])
			}
		}
		if got := (store.AgentSettings{Model: session.Model, Effort: session.Effort}); got != want[i] {
			t.Errorf("issue #%d ACP coder settings = %+v, want %+v", issue.Number, session, want[i])
		}
		if opts := issuePROptions(issue, &runner.CoderResult{}, w.newCoder("issue", logger)); opts.CoderModel != want[i].Model || opts.CoderEffort != want[i].Effort {
			t.Errorf("issue #%d PR labels = %q/%q, want %+v", issue.Number, opts.CoderModel, opts.CoderEffort, want[i])
		}
		r := loop.newReviewer(loop.reviewerCfg.ResolvedReviewer(), 1).(gatedReviewer).inner.(*runner.SubprocessReviewer)
		if r.EffectiveProvider() != "codex" || r.Model != "gpt-review" || r.Effort != "medium" {
			t.Errorf("issue #%d reviewer = %+v, want the configured reviewer", issue.Number, r)
		}
		if loop.coderProvider != "claude" || repair.provider != "claude" {
			t.Errorf("issue #%d quota providers = %q/%q", issue.Number, loop.coderProvider, repair.provider)
		}
	}

	archive := (&archiveRunner{cfg: cfg, logDir: "logs", logger: logger}).newCoder("archive-milestone-5", logger)
	if archive.Model != "sonnet" || archive.Effort != "high" {
		t.Errorf("archive coder = %+v, want the configured coder settings", archive)
	}
	if base.cfg != cfg || cfg.Coder != (config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"}) {
		t.Errorf("shared coder configuration changed: %+v", cfg.Coder)
	}
	if workers[0].cfg == workers[1].cfg || workers[0].cfg == cfg {
		t.Error("assignments share a configuration")
	}
}

func TestAssignmentWithoutAllowlistKeepsTheSharedConfiguration(t *testing.T) {
	cfg := assignmentConfig()
	cfg.CoderLabelPairs = nil
	base := &issueWorker{cfg: cfg, logger: discardLogger()}
	w, err := base.assign(issueWithLabels(1, "model:haiku", "effort:low"))
	if err != nil || w != base {
		t.Fatalf("assign = %p, %v; want the shared worker", w, err)
	}
	if s := w.newCoder("issue-1", discardLogger()); s.Model != "sonnet" || s.Effort != "high" {
		t.Fatalf("coder = %+v, want configured settings", s)
	}
}

func TestAssignedCoderSettingsReachTheCLI(t *testing.T) {
	requireProcessTier(t)
	cases := []struct {
		name   string
		coder  config.AgentConfig
		pairs  []config.CoderPair
		labels []string
		want   store.AgentSettings
	}{
		{"both labels", config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
			[]config.CoderPair{{Model: "sonnet", Effort: "high"}, {Model: "haiku", Effort: "low"}},
			[]string{"model:haiku", "effort:low"}, store.AgentSettings{Model: "haiku", Effort: "low"}},
		{"effort only", config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
			[]config.CoderPair{{Model: "sonnet", Effort: "high"}, {Model: "sonnet", Effort: "medium"}},
			[]string{"effort:Medium"}, store.AgentSettings{Model: "sonnet", Effort: "medium"}},
		{"model only", config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
			[]config.CoderPair{{Model: "sonnet", Effort: "high"}, {Model: "opus", Effort: "high"}},
			[]string{"model:opus"}, store.AgentSettings{Model: "opus", Effort: "high"}},
		{"omitted model stays a CLI default", config.AgentConfig{Provider: "claude", Effort: "high"},
			[]config.CoderPair{{Effort: "high"}, {Effort: "low"}},
			[]string{"effort:low"}, store.AgentSettings{Effort: "low"}},
		{"unlabeled issue keeps omitted defaults", config.AgentConfig{Provider: "claude"},
			[]config.CoderPair{{Model: "haiku"}},
			[]string{"bug"}, store.AgentSettings{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			c.coder.Binary = testcmd.Install(t, filepath.Join(dir, "claude"), "settings-agent", "code")
			cfg := &config.Config{Repo: "o/r", Coder: c.coder, CoderLabelPairs: c.pairs}
			base := &issueWorker{cfg: cfg, logDir: filepath.Join(dir, "logs"), slots: 2, logger: discardLogger()}
			w, err := base.assign(issueWithLabels(1, c.labels...))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.newCoder("issue-1", discardLogger()).Run(context.Background(), "implement #1", dir); err != nil {
				t.Fatal(err)
			}
			args := settingsAgentArgs(t, c.coder.Binary, 1)
			if got := cliSettings(args); got != c.want {
				t.Fatalf("CLI settings = %+v, want %+v in %q", got, c.want, args)
			}
			for flag, value := range map[string]string{"--model": c.want.Model, "--effort": c.want.Effort} {
				if value == "" && strings.Contains(strings.Join(args, "\n"), flag) {
					t.Errorf("CLI received %s for a CLI default: %q", flag, args)
				}
			}
		})
	}
}

func TestAssignedCoderSettingsSurviveQuotaPause(t *testing.T) {
	requireProcessTier(t)
	dir := t.TempDir()
	cfg := assignmentConfig()
	cfg.Coder.Binary = testcmd.Install(t, filepath.Join(t.TempDir(), "claude"), "settings-agent", "quota")
	env := startTeleEnv(t, 2, nil)
	issue := issueWithLabels(1, "model:haiku", "effort:low")
	base := &issueWorker{cfg: cfg, logDir: filepath.Join(dir, "logs"), slots: 2, logger: discardLogger(), gate: implementationTestGate(nil)}
	w, err := base.assign(issue)
	if err != nil {
		t.Fatal(err)
	}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withTrace(context.WithValue(context.Background(), launchIssueKey{}, issue), tr)
	coder := w.newCoder("issue-1", discardLogger())
	issue.Labels = nil
	resp, err := w.implement(ctx, discardLogger(), &issue, "implement #1", dir, coder, "claude", fakeImplementationSnapshot)
	if err != nil || resp.Status != "success" {
		t.Fatalf("implementation = %+v, %v", resp, err)
	}
	want := store.AgentSettings{Model: "haiku", Effort: "low"}
	for attempt := 1; attempt <= 2; attempt++ {
		if got := cliSettings(settingsAgentArgs(t, cfg.Coder.Binary, attempt)); got != want {
			t.Errorf("attempt %d CLI settings = %+v, want %+v", attempt, got, want)
		}
	}
	tr.finishIssue(ResultFailed)

	run := runForIssue(t, env.runs(), 1)
	if len(run.Steps) != 2 {
		t.Fatalf("steps = %+v, want a paused and a resumed attempt", run.Steps)
	}
	for i, step := range run.Steps {
		if step.Settings == nil || *step.Settings != want || step.Model != "haiku" {
			t.Errorf("step %d settings = %+v model %q, want %+v", i+1, step.Settings, step.Model, want)
		}
	}
	if run.Steps[0].Status != stepStatusQuota || run.Steps[1].Status != "success" {
		t.Errorf("step statuses = %q, %q", run.Steps[0].Status, run.Steps[1].Status)
	}
}

func TestTelemetryRecordsSuppliedAgentSettingsPerAttempt(t *testing.T) {
	requireProcessTier(t)
	dir := t.TempDir()
	coderBin := testcmd.Install(t, filepath.Join(t.TempDir(), "claude"), "settings-agent", "code")
	reviewerBin := testcmd.Install(t, filepath.Join(t.TempDir(), "reviewer"), "settings-agent", "review")
	env := startTeleEnv(t, 1, nil)
	issue := github.Issue{Number: 5}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withTrace(context.Background(), tr)

	defaults := runner.NewSubprocessCoder(config.AgentConfig{Provider: "claude", Binary: coderBin}, runner.SubprocessOptions{Logger: discardLogger()})
	if _, err := tracedCoderRun(ctx, defaults, roleImplementation, "claude", "p", dir); err != nil {
		t.Fatal(err)
	}
	reviewer := runner.NewSubprocessReviewer(config.AgentConfig{Provider: "claude", Binary: reviewerBin, Model: "gpt-review", Effort: "medium"}, runner.SubprocessOptions{Logger: discardLogger()})
	if _, err := tracedReviewerRun(withRound(ctx, 1), reviewer, "claude", "p", dir); err != nil {
		t.Fatal(err)
	}
	tr.finishIssue(ResultMerged)

	run := runForIssue(t, env.runs(), 5)
	if len(run.Steps) != 2 {
		t.Fatalf("steps = %+v", run.Steps)
	}
	if s := run.Steps[0].Settings; s == nil || *s != (store.AgentSettings{}) {
		t.Errorf("coder settings = %+v, want recorded CLI defaults", s)
	}
	if s := run.Steps[1].Settings; s == nil || *s != (store.AgentSettings{Model: "gpt-review", Effort: "medium"}) {
		t.Errorf("reviewer settings = %+v", s)
	}
	attempts := env.w.Snapshot().Tasks.History
	if len(attempts) != 1 || len(attempts[0].Attempts) != 1 {
		t.Fatalf("task history = %+v", attempts)
	}
	var got []store.AgentSettings
	for _, step := range attempts[0].Attempts[0].Steps {
		if step.Settings == nil {
			t.Fatalf("attempt step %s lacks settings", step.ExecutionID)
		}
		got = append(got, *step.Settings)
	}
	if want := []store.AgentSettings{{}, {Model: "gpt-review", Effort: "medium"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("attempt settings = %+v, want %+v", got, want)
	}
}

func TestIssueWorkerRefusesInvalidCoderLabelsBeforeWork(t *testing.T) {
	for _, labels := range [][]string{
		{"model:mystery"},
		{"effort:"},
		{"model:haiku", "model:opus"},
		{"model:haiku", "effort:high"},
	} {
		t.Run(strings.Join(labels, ","), func(t *testing.T) {
			var logs bytes.Buffer
			env := startTeleEnv(t, 1, nil)
			w := &issueWorker{cfg: assignmentConfig(), logger: slog.New(slog.NewTextHandler(&logs, nil)), tele: env.tele}
			if res := w.run(context.Background(), 1, issueWithLabels(9, labels...)); res != ResultFailed {
				t.Fatalf("result = %v, want failed", res)
			}
			for _, want := range []string{"refusing issue with invalid coder labels", "issue=9", "issue #9: coder"} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log lacks %q:\n%s", want, logs.String())
				}
			}
			if runs := env.runs(); len(runs) != 0 {
				t.Errorf("runs = %+v, want none before coder invocation", runs)
			}
		})
	}
}
