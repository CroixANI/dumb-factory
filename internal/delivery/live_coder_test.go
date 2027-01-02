package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/testcmd"
)

const (
	liveEdit      = "edit"
	liveQuota     = "quota"
	liveEditQuota = "edit then quota"
	liveEditMerge = "edit then merge"
	liveHold      = "hold then edit"

	liveIncomplete = "incomplete"
)

func nextLiveAction(c testcmd.Command, name string) string {
	plan := c.File(name + ".plan")
	if !testcmd.Exists(plan) {
		return liveEdit
	}
	action, rest, _ := strings.Cut(testcmd.Read(plan), "\n")
	testcmd.Write(plan, rest)
	if action == "" {
		return liveEdit
	}
	return action
}

func runLiveCoder(c testcmd.Command) int {
	if c.Arg(0) == lateWriterArg {
		return runLateWriter(c)
	}
	name := c.Data[0]
	testcmd.Append(c.File("calls"), name+"\n")
	if name == "agy" && !slices.Contains(c.Args, "--json-schema") {
		c.Data = []string{"planned"}
		return retainedCoderPeer(c)
	}
	testcmd.Append(c.File("headless-models"), c.Option("--model")+"\n")
	action := nextLiveAction(c, name)
	prompt := c.Input()
	for _, arg := range c.Args {
		if inline, ok := strings.CutPrefix(arg, "-p="); ok {
			prompt = inline
		}
	}
	testcmd.Write(c.File(name+".prompt"), prompt)
	_, rest, _ := strings.Cut(prompt, "has already checked out ")
	branch, _, _ := strings.Cut(rest, ". Edit files")
	if events := os.Getenv("FIXTURE_EVENTS"); events != "" {
		testcmd.Write(events+".branch", branch)
	}
	if action == liveEditMerge {
		git := func(args ...string) string {
			out, err := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...).Output()
			testcmd.Must(err)
			return strings.TrimSpace(string(out))
		}
		git("merge", "-q", "--no-ff", "--no-commit", git("commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "someone else"))
	}
	if action == liveIncomplete {
		return 1
	}
	if action != liveQuota {
		testcmd.Append(name+".txt", name+"\n")
	}
	if action == liveWriterQuota {
		startLateWriter(c)
	}
	if action == liveQuota || action == liveEditQuota || action == liveWriterQuota {
		if name == "agy" {
			fmt.Fprint(os.Stderr, agyQuotaStderr)
			return 1
		}
		fmt.Println(limitEnvelope)
		return 1
	}
	changed, err := exec.Command("git", "ls-files", "--modified", "--others", "--exclude-standard", "--deduplicate").Output()
	testcmd.Must(err)
	result, err := json.Marshal(map[string]any{"status": "success", "branch": branch, "prUrl": nil, "prTitle": "Do X", "prBody": nil, "summary": "done", "files": strings.Fields(string(changed))})
	testcmd.Must(err)
	if name == "codex" {
		testcmd.Write(c.Option("-o"), string(result))
		return 0
	}
	fmt.Printf(`{"type":"result","subtype":"success","is_error":false,"structured_output":%s}`+"\n", result)
	return 0
}

type loggedHook struct {
	slog.Handler
	message string
	run     func()
}

func (h loggedHook) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == h.message {
		h.run()
	}
	return h.Handler.Handle(ctx, record)
}

func (h loggedHook) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

type liveCoder struct {
	t     *testing.T
	bin   string
	live  *config.LiveAgents
	clock *firingClock
	gate  *providerGate

	mu     sync.Mutex
	probes []string
}

func (c *liveCoder) observe(ev runner.PauseEvent) {
	if ev.Kind != runner.PauseEventProbe {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.probes = append(c.probes, ev.Provider)
}

func (c *liveCoder) wantProbes(want ...string) {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.probes, want) {
		c.t.Fatalf("probes = %q, want %q", c.probes, want)
	}
}

func newLiveCoder(t *testing.T, cfg *config.Config) *liveCoder {
	t.Helper()
	c := &liveCoder{t: t, bin: t.TempDir(), clock: &firingClock{now: time.Now().Truncate(time.Second)}}
	for _, name := range []string{"claude", "codex", "agy"} {
		testcmd.Install(t, filepath.Join(c.bin, name), "live-coder", name)
	}
	t.Setenv("PATH", c.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	c.live = config.NewLiveAgents(cfg)
	pauses := runner.NewPauseCoordinator(runner.PauseOptions{Clock: c.clock, Logger: discardLogger(), Observer: c.observe})
	c.gate = newProviderGate(pauses, c.clock, false, cfg.Coder.ResolvedCoder().Provider, discardLogger())
	c.gate.follow(c.live)
	return c
}

func (c *liveCoder) plan(name string, actions ...string) {
	testcmd.Write(filepath.Join(c.bin, name+".plan"), strings.Join(actions, "\n"))
}

func (c *liveCoder) use(provider, transport, model string) {
	c.t.Helper()
	if _, err := c.live.Switch(config.AgentCoder, config.AgentChange{Provider: &provider, Transport: &transport, Model: &model}); err != nil {
		c.t.Error(err)
	}
}

func (c *liveCoder) pause(provider string) {
	c.t.Helper()
	pauseProvider(c.t, c.gate.pauses, c.clock.Now().Add(time.Hour))
	if c.gate.pauses.Available(provider) {
		c.t.Fatalf("%s is not paused", provider)
	}
}

func (c *liveCoder) asleep() {
	c.t.Helper()
	waitFor(c.t, "the coder to wait for its provider", func() bool { return c.clock.timerCount() == 1 })
}

func (c *liveCoder) wantCalls(want ...string) {
	c.t.Helper()
	var got []string
	if path := filepath.Join(c.bin, "calls"); testcmd.Exists(path) {
		got = strings.Fields(testcmd.Read(path))
	}
	if !slices.Equal(got, want) {
		c.t.Fatalf("coder calls = %q, want %q", got, want)
	}
}

type liveIssue struct {
	*setupEnv
	*liveCoder
	revalidated int
	done        chan Result
}

func newLiveIssue(t *testing.T, coder config.AgentConfig) *liveIssue {
	t.Helper()
	s := newSetupEnv(t, "plain")
	s.cfg.Coder = coder
	l := &liveIssue{setupEnv: s, liveCoder: newLiveCoder(t, s.cfg), done: make(chan Result, 1)}
	s.w.gate = l.gate
	s.w.revalidate = func(context.Context, int) error { l.revalidated++; return nil }
	return l
}

func (l *liveIssue) start() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	l.setupEnv.t.Cleanup(cancel)
	controller := shutdown.New(ctx)
	l.w.onPublished = func(string) { controller.Stop() }
	go func() { l.done <- l.w.run(controller.Execution(), 1, *l.issue()) }()
}

func (l *liveIssue) finish(want Result) {
	l.setupEnv.t.Helper()
	select {
	case got := <-l.done:
		if got != want {
			l.setupEnv.t.Fatalf("result = %v, want %v\n%s", got, want, logText(l.logs))
		}
	case <-time.After(30 * time.Second):
		l.setupEnv.t.Fatalf("the issue did not finish\n%s", logText(l.logs))
	}
}

func (l *liveIssue) published() string {
	l.setupEnv.t.Helper()
	branch := strings.TrimSpace(l.read(l.events + ".branch"))
	if create := l.created(); !strings.Contains(create, "--head "+branch) {
		l.setupEnv.t.Fatalf("pr create = %q\n%s", create, logText(l.logs))
	}
	return gitFixture(l.setupEnv.t, l.remote, "rev-parse", "refs/heads/"+branch)
}

func (l *liveIssue) wantStepProviders(want ...string) {
	l.setupEnv.t.Helper()
	var got []string
	for _, step := range l.steps() {
		got = append(got, step.Provider+" "+step.Settings.Model)
	}
	if !slices.Equal(got, want) {
		l.setupEnv.t.Fatalf("telemetry steps = %q, want %q", got, want)
	}
}

func (l *liveIssue) wantHeld(files ...string) {
	t := l.setupEnv.t
	t.Helper()
	dir := l.wm.WorktreePath(matrixIssue)
	state := func() string {
		out := gitFixture(t, dir, "symbolic-ref", "HEAD") + gitFixture(t, dir, "rev-parse", "HEAD") + gitFixture(t, dir, "status", "--porcelain", "--untracked-files=all")
		for _, file := range files {
			out += testcmd.Read(filepath.Join(dir, file))
		}
		return out
	}
	before := state()
	if base := gitFixture(t, l.repo, "rev-parse", "origin/main"); !strings.Contains(before, "refs/heads/work/issue-") || !strings.Contains(before, base) {
		t.Fatalf("held checkout = %s, want an issue branch at %s", before, base)
	}
	l.requireLog(dir, "stay for inspection")
	if err := l.wm.Cleanup(matrixIssue); !errors.Is(err, git.ErrWorktreeRetained) {
		t.Fatalf("cleanup = %v", err)
	}
	if _, _, err := l.wm.PrepareIssue(context.Background(), matrixIssue); err == nil {
		t.Fatal("the held worktree was prepared again")
	}
	if err := l.wm.Close(); err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("close = %v, want the held path", err)
	}
	if after := state(); after != before {
		t.Fatalf("held checkout changed\nbefore %s\nafter %s", before, after)
	}
	if l.created() != "" {
		t.Fatal("the held work was published")
	}
}

func TestInterruptedImplementationContinuesWithAnotherHeadlessCoder(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude", Model: "opus"})
	l.plan("claude", liveEditQuota)
	l.start()
	l.asleep()
	l.use("codex", "", "gpt")
	l.finish(ResultCanceled)
	l.wantCalls("claude", "codex")
	head := l.published()
	message := gitFixture(t, l.repo, "log", "-1", "--format=%B", head)
	files := gitFixture(t, l.repo, "show", "--name-only", "--format=", head)
	if !strings.Contains(message, "Co-Authored-By: Codex") || !strings.Contains(files, "claude.txt") || !strings.Contains(files, "codex.txt") {
		t.Errorf("commit = %s\n%s", message, files)
	}
	if prompt := testcmd.Read(filepath.Join(l.liveCoder.bin, "codex.prompt")); !strings.Contains(prompt, `"??" "claude.txt"`) {
		t.Errorf("the new coder did not get the verified edits:\n%s", prompt)
	}
	if calls := l.read(l.gh); !strings.Contains(calls, "--add-label agent:codex") || strings.Contains(calls, "agent:claude") {
		t.Errorf("gh calls = %q", calls)
	}
	l.wantStepProviders("claude opus", "codex gpt")
	if st := l.gate.pauses.Status("claude"); !st.Paused || !st.NextAttempt.After(l.clock.Now()) || l.revalidated != 1 {
		t.Errorf("former provider = %+v, revalidations = %d", st, l.revalidated)
	}
}

func TestImplementationWaitingForItsFirstCallUsesTheNewCoder(t *testing.T) {
	for _, tc := range []struct{ provider, transport string }{{"codex", ""}, {"agy", "acp"}} {
		t.Run(tc.provider, func(t *testing.T) {
			l := newLiveIssue(t, config.AgentConfig{Provider: "claude", Model: "opus"})
			l.pause("claude")
			l.start()
			l.asleep()
			l.wantCalls()
			l.use(tc.provider, tc.transport, "")
			l.finish(ResultCanceled)
			l.wantCalls(tc.provider)
			l.published()
			if l.revalidated != 1 || len(l.steps()) != 1 {
				t.Errorf("revalidations = %d, steps = %d", l.revalidated, len(l.steps()))
			}
		})
	}
}

func TestSwitchDuringPreparationStartsOnlyTheNewCoder(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude", Model: "opus"})
	starts := 0
	l.w.logger = slog.New(loggedHook{Handler: l.w.logger.Handler(), message: "starting coder subprocess", run: func() {
		if starts++; starts == 1 {
			l.use("codex", "", "gpt")
		}
	}})
	l.start()
	l.finish(ResultCanceled)
	l.wantCalls("codex")
	l.published()
	l.wantStepProviders("codex gpt")
	if starts != 2 || l.revalidated != 1 {
		t.Errorf("preparations = %d, revalidations = %d", starts, l.revalidated)
	}
}

func TestSwitchDuringTheCallKeepsTheRunningCoder(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude", Model: "opus"})
	l.w.logger = slog.New(loggedHook{Handler: l.w.logger.Handler(), message: "coder finished", run: func() { l.use("codex", "", "gpt") }})
	l.start()
	l.finish(ResultCanceled)
	l.wantCalls("claude")
	if message := gitFixture(t, l.repo, "log", "-1", "--format=%B", l.published()); !strings.Contains(message, "Co-Authored-By: Claude") {
		t.Errorf("commit = %s", message)
	}
	l.wantStepProviders("claude opus")
}

func TestInterruptedHeadlessImplementationIsNotPassedToACP(t *testing.T) {
	for _, action := range []string{liveEditQuota, liveQuota} {
		t.Run(action, func(t *testing.T) {
			l := newLiveIssue(t, config.AgentConfig{Provider: "claude"})
			l.plan("claude", action)
			l.start()
			l.asleep()
			l.use("agy", "acp", "")
			l.finish(ResultHeld)
			l.wantCalls("claude")
			if action == liveEditQuota {
				l.wantHeld("claude.txt")
			} else {
				l.wantHeld()
			}
			if st := l.gate.pauses.Status("antigravity"); st.Paused || st.Probing {
				t.Errorf("the refused handoff reached the provider: %+v", st)
			}
			l.use("codex", "", "")
			l.wantCalls("claude")
		})
	}
}

func TestInterruptedACPImplementationKeepsUncertainEdits(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "agy", Transport: "acp"})
	l.plan("agy", liveEditQuota)
	l.start()
	l.finish(ResultHeld)
	l.wantCalls("agy")
	l.wantHeld("partial.txt")
}

func TestACPImplementationWaitsAndSwitchesToHeadless(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "agy", Transport: "acp"})
	permit, ok := l.gate.pauses.TryAcquire("antigravity", roleImplementation)
	if !ok {
		t.Fatal("antigravity is not available")
	}
	permit.Done(&runner.QuotaError{Provider: "antigravity", Reason: runner.QuotaReasonUsageLimit, ResetAt: l.clock.Now().Add(time.Hour)})
	l.start()
	l.asleep()
	l.use("claude", "", "opus")
	l.finish(ResultCanceled)
	l.wantCalls("claude")
	l.wantStepProviders("claude opus")
}

func TestStoppedImplementationWaitReleasesItsWork(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude"})
	l.pause("claude")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { l.done <- l.w.run(ctx, 1, *l.issue()) }()
	l.asleep()
	cancel()
	l.finish(ResultCanceled)
	l.use("codex", "", "")
	l.wantCalls()
	l.requireWorktreeRemoved()
}

func TestIdleACPSessionClosesWhenTheCoderChanges(t *testing.T) {
	e, w, bin := retainedWorker(t)
	l := newLiveCoder(t, &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "agy", Binary: w.cfg.Coder.Binary, Transport: "acp"}})
	w.gate = l.gate
	gitFixture(t, e.dir, "checkout", "--detach", "-q")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	turn := l.gate.coderTurn(ctx)
	sessions := &coderSessions{worker: w, issue: matrixIssue, dir: e.dir}
	session := sessions.open(ctx, turn.agent, "", "")
	if _, err := session.run(turn.enter(ctx), stepImplement, matrixIssue, e.dir, "", "", "implement", nil); err != nil {
		t.Fatal(err)
	}
	closed := filepath.Join(bin, "closed")
	if _, err := l.live.Switch(config.AgentReviewer, config.AgentChange{Model: strPtr("m")}); err == nil || testcmd.Exists(closed) {
		t.Fatal("an unrelated request closed the session")
	}
	if _, err := l.live.Switch(config.AgentCoder, config.AgentChange{Effort: strPtr("low")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the idle session to close", func() bool { return testcmd.Exists(closed) })

	next, err := selectSession(ctx, session, l.gate.coderTurn(ctx), sessions.open, session.branch, session.head)
	if err != nil || next == session || next.agent.Effort != "low" || next.head != session.head {
		t.Fatalf("next session = %+v, %v", next, err)
	}
	if err := sessions.close(); err != nil {
		t.Fatal(err)
	}
	if starts := testcmd.Read(filepath.Join(bin, "starts")); starts != "start\n" {
		t.Fatalf("starts = %q", starts)
	}
}

func TestDispatchFollowsTheCurrentCoder(t *testing.T) {
	l := newLiveCoder(t, &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude"}})
	l.pause("claude")
	ready, changed, next := l.gate.DispatchReady()
	if ready || next.IsZero() {
		t.Fatalf("dispatch during the pause = %t, %v", ready, next)
	}
	l.use("codex", "", "")
	select {
	case <-changed:
	default:
		t.Fatal("the switch did not wake the dispatcher")
	}
	if ready, _, _ := l.gate.DispatchReady(); !ready {
		t.Fatal("an available coder is not dispatched")
	}
	if _, err := l.live.Reset(config.AgentCoder); err != nil {
		t.Fatal(err)
	}
	if ready, _, again := l.gate.DispatchReady(); ready || !again.Equal(next) {
		t.Fatalf("the former pause changed: %t, %v, want %v", ready, again, next)
	}
}

func TestLabelledAssignmentKeepsItsCoder(t *testing.T) {
	l := newLiveIssue(t, config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"})
	l.cfg.CoderLabelPairs = []config.CoderPair{{Model: "sonnet", Effort: "high"}, {Model: "opus", Effort: "high"}}
	l.pause("claude")
	issue := *l.issue()
	issue.Labels = issueWithLabels(1, "model:opus").Labels
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	controller := shutdown.New(ctx)
	l.w.onPublished = func(string) { controller.Stop() }
	go func() { l.done <- l.w.run(controller.Execution(), 1, issue) }()
	l.asleep()
	l.use("codex", "", "gpt")
	time.Sleep(20 * time.Millisecond)
	l.asleep()
	l.wantCalls()
	l.clock.advance(l.clock.Now().Add(time.Hour))
	l.finish(ResultCanceled)
	l.wantCalls("claude")
	l.wantStepProviders("claude opus")

	if got := l.w.run(context.Background(), 1, issue); got != ResultCanceled {
		t.Fatalf("labelled issue with another provider = %v", got)
	}
	l.requireLog("its coder labels do not fit the current coder", "startup provider")
	l.wantCalls("claude")

	assigned, err := l.w.assign(issueWithLabels(2, "bug"))
	if err != nil || assigned.pinned != nil {
		t.Fatalf("issue without coder labels = %+v, %v", assigned.pinned, err)
	}
}

func TestPinnedCoderReachesTheReadyRepair(t *testing.T) {
	l := newLiveCoder(t, &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude"}})
	pin := config.AgentConfig{Provider: "claude", Binary: "claude", Transport: "headless", Model: "opus", Effort: "high"}
	l.use("codex", "", "")
	ctx := withPinnedCoder(context.Background(), &pin)
	if turn := l.gate.coderTurn(ctx); turn.agent != pin || turn.refresh() || turn.verifyLaunch() != nil {
		t.Fatalf("pinned turn = %+v", turn)
	}
	if turn := l.gate.coderTurn(withPinnedCoder(context.Background(), nil)); turn.agent.Provider != "codex" {
		t.Fatalf("turn without a pin = %+v", turn)
	}
	l.gate.agents = nil
	if l.gate.coderTurn(ctx) != nil {
		t.Fatal("a bounded run got a live turn")
	}
}
