package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/store"
)

func newTestAgentControl(t *testing.T) *agentControl {
	t.Helper()
	startup := &config.Config{
		Repo:     "o/r",
		Coder:    config.AgentConfig{Provider: "claude", Binary: filepath.Join(t.TempDir(), "claude")},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "antigravity", Transport: "acp"}},
	}
	return &agentControl{startup: startup, live: config.NewLiveAgents(startup), logger: discardLogger()}
}

func controlValue(value string) *string { return &value }

func TestAgentControlPollInterval(t *testing.T) {
	if got := (&agentControl{}).pollInterval(); got != time.Second {
		t.Fatalf("default control poll interval = %v, want 1s", got)
	}
}

func pendingControlRequest(command store.ControlCommand) store.ControlRequest {
	return store.ControlRequest{Deadline: time.Now().Add(store.ControlRequestTimeout), ControlCommand: command}
}

func TestAgentControlValidatesAtTheOwner(t *testing.T) {
	change := &store.ControlChange{Model: controlValue("opus")}
	reloaded := &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "codex"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude"}}}
	for _, tc := range []struct {
		name    string
		command store.ControlCommand
		cfg     *config.Config
		loadErr error
		want    string
	}{
		{name: "switch", command: store.ControlCommand{Name: store.ControlSwitch, Role: "coder", Change: change}},
		{name: "reload", command: store.ControlCommand{Name: store.ControlReload}, cfg: reloaded},
		{name: "unknown command", command: store.ControlCommand{Name: "run"}, want: "unsupported request"},
		{name: "unknown role", command: store.ControlCommand{Name: store.ControlReset, Role: "archive"}, want: "unknown role"},
		{name: "switch without settings", command: store.ControlCommand{Name: store.ControlSwitch, Role: "coder"}, want: "unsupported request"},
		{name: "switch with no value", command: store.ControlCommand{Name: store.ControlSwitch, Role: "coder", Change: &store.ControlChange{}}, want: "at least one setting"},
		{name: "reset with settings", command: store.ControlCommand{Name: store.ControlReset, Role: "coder", Change: change}, want: "unsupported request"},
		{name: "reload of one role", command: store.ControlCommand{Name: store.ControlReload, Role: "coder"}, want: "unsupported request"},
		{name: "unknown program", command: store.ControlCommand{Name: store.ControlSwitch, Role: "coder", Change: &store.ControlChange{Binary: controlValue("/tmp/tool")}}, want: "neither the default program"},
		{name: "unreadable file", command: store.ControlCommand{Name: store.ControlReload}, loadErr: errors.New("parse failed"), want: "reload: parse failed"},
		{name: "reviewer removed", command: store.ControlCommand{Name: store.ControlReload}, cfg: &config.Config{Repo: "o/r"}, want: "needs a restart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestAgentControl(t)
			c.load = func(context.Context) (*config.Config, error) { return tc.cfg, tc.loadErr }
			before := c.live.Snapshot()
			result := c.handle(context.Background(), pendingControlRequest(tc.command))
			if tc.want == "" {
				if result.Outcome != store.ControlApplied || result.Agents == nil || *result.Agents != controlAgents(c.live.Snapshot()) || c.live.Snapshot() == before {
					t.Fatalf("accepted request = %+v", result)
				}
				if again := c.handle(context.Background(), pendingControlRequest(tc.command)); again.Outcome != store.ControlUnchanged {
					t.Fatalf("repeated request = %+v", again)
				}
				return
			}
			if result.Outcome != store.ControlRefused || !strings.Contains(result.Detail, tc.want) || result.Agents != nil || c.live.Snapshot() != before {
				t.Fatalf("refused request = %+v, want %q", result, tc.want)
			}
		})
	}
}

func TestAgentControlReloadsBothRolesTogether(t *testing.T) {
	c := newTestAgentControl(t)
	file := config.Config{Repo: "o/r", Slots: 3, Coder: config.AgentConfig{Provider: "codex", Model: "file"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex", Transport: "acp"}, MaxRounds: 5}}
	c.load = func(context.Context) (*config.Config, error) { return &file, nil }
	change := func(role, model string) {
		t.Helper()
		command := store.ControlCommand{Name: store.ControlSwitch, Role: role, Change: &store.ControlChange{Model: controlValue(model)}}
		if got := c.handle(context.Background(), pendingControlRequest(command)); got.Outcome != store.ControlApplied {
			t.Fatalf("switch %s = %+v", role, got)
		}
	}
	change("coder", "opus")
	change("reviewer", "gemini")
	before := c.live.Snapshot()
	reload := store.ControlCommand{Name: store.ControlReload}
	if got := c.handle(context.Background(), pendingControlRequest(reload)); got.Outcome != store.ControlRefused || c.live.Snapshot() != before {
		t.Fatalf("reload with an invalid reviewer = %+v, settings %+v", got, c.live.Snapshot())
	}
	reset := store.ControlCommand{Name: store.ControlReset, Role: "coder"}
	if got := c.handle(context.Background(), pendingControlRequest(reset)); got.Outcome != store.ControlApplied {
		t.Fatalf("reset coder = %+v", got)
	}
	after := c.live.Snapshot()
	if after.Coder.Temporary || after.Coder.Settings.Binary != c.startup.Coder.Binary || after.Reviewer != before.Reviewer {
		t.Fatalf("a failed reload or the reset of one role changed the wrong settings: %+v", after)
	}

	change("coder", "opus")
	file.Reviewer.Transport = "headless"
	got := c.handle(context.Background(), pendingControlRequest(reload))
	after = c.live.Snapshot()
	if got.Outcome != store.ControlApplied || after.Coder.Temporary || after.Reviewer.Temporary ||
		after.Coder.Settings.Model != "file" || after.Reviewer.Settings.Provider != "codex" {
		t.Fatalf("reload = %+v, settings %+v", got, after)
	}
	if want := "changed settings that need a restart: reviewer.max_rounds, slots"; got.Detail != want {
		t.Fatalf("detail = %q, want %q", got.Detail, want)
	}
	change("coder", "other")
	if got := c.handle(context.Background(), pendingControlRequest(reset)); got.Outcome != store.ControlApplied || c.live.Snapshot().Coder != after.Coder {
		t.Fatalf("reset after the reload = %+v, %+v", got, c.live.Snapshot())
	}
}

func TestAgentControlRefusesAReloadPastItsDeadline(t *testing.T) {
	c := newTestAgentControl(t)
	ctx, cancel := context.WithCancel(context.Background())
	c.load = func(context.Context) (*config.Config, error) {
		cancel()
		return &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "codex"}, Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude"}}}, nil
	}
	if result := c.resolve(ctx, pendingControlRequest(store.ControlCommand{Name: store.ControlReload})); result.Outcome != store.ControlRefused || c.live.Snapshot().Revision != 0 {
		t.Fatalf("late reload = %+v", result)
	}
}

func TestAgentControlChecksTheRequestAfterWaitingForTheSettings(t *testing.T) {
	const shortDeadline = 50 * time.Millisecond
	commands := []store.ControlCommand{
		{Name: store.ControlSwitch, Role: "reviewer", Change: &store.ControlChange{Provider: controlValue("codex")}},
		{Name: store.ControlReset, Role: "reviewer"},
		{Name: store.ControlSwitch, Role: "coder", Change: &store.ControlChange{Provider: controlValue("codex")}},
		{Name: store.ControlReload},
	}
	for _, tc := range []struct {
		name            string
		requestTimeout  time.Duration
		contextTimeout  time.Duration
		cancelWhileHeld bool
		want            store.ControlOutcome
	}{
		{name: "timely", requestTimeout: time.Hour, contextTimeout: time.Hour, want: store.ControlApplied},
		{name: "canceled", requestTimeout: time.Hour, contextTimeout: time.Hour, cancelWhileHeld: true, want: store.ControlRefused},
		{name: "context expired", requestTimeout: time.Hour, contextTimeout: shortDeadline, want: store.ControlRefused},
		{name: "request expired", requestTimeout: shortDeadline, contextTimeout: time.Hour, want: store.ControlRefused},
	} {
		for _, command := range commands {
			t.Run(tc.name+" "+command.Name+" "+command.Role, func(t *testing.T) {
				c := newTestAgentControl(t)
				entered := make(chan struct{})
				c.load = func(context.Context) (*config.Config, error) { return c.startup, nil }
				if _, err := c.live.Switch(config.AgentReviewer, config.AgentChange{Model: controlValue("gemini")}); err != nil {
					t.Fatal(err)
				}
				before, changes := c.live.Snapshot(), c.live.Changes()
				results := make(chan store.ControlResult, 1)
				_ = c.live.Hold(func(config.AgentSnapshot) error {
					ctx, cancel := context.WithTimeout(context.Background(), tc.contextTimeout)
					t.Cleanup(cancel)
					req := store.ControlRequest{Deadline: time.Now().Add(tc.requestTimeout), ControlCommand: command}
					go func() {
						close(entered)
						results <- c.handle(ctx, req)
					}()
					<-entered
					if tc.cancelWhileHeld {
						cancel()
					}
					if tc.contextTimeout == shortDeadline {
						<-ctx.Done()
					}
					if tc.requestTimeout == shortDeadline {
						time.Sleep(time.Until(req.Deadline))
					}
					return nil
				})
				result := <-results
				signaled := false
				select {
				case <-changes:
					signaled = true
				default:
				}
				applied := tc.want == store.ControlApplied
				if result.Outcome != tc.want || (result.Agents != nil) != applied || signaled != applied || (c.live.Snapshot() != before) != applied {
					t.Fatalf("result = %+v, signaled = %t, settings = %+v, before = %+v", result, signaled, c.live.Snapshot(), before)
				}
				if !applied && !strings.Contains(result.Detail, "nothing changed") {
					t.Fatalf("refusal = %q", result.Detail)
				}
			})
		}
	}
}

func TestAgentsShowAnUnconfirmedChange(t *testing.T) {
	root := t.TempDir()
	lock := ownRepo(t, root)
	t.Cleanup(func() { _ = lock.Release() })
	c := newTestAgentControl(t)
	if _, err := c.live.Switch(config.AgentReviewer, config.AgentChange{Model: controlValue("gemini")}); err != nil {
		t.Fatal(err)
	}
	mailbox, err := lock.StartControlMailbox(controlAgents(c.live.Snapshot()))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, step := range []struct {
		role   string
		change store.ControlChange
		want   string
	}{
		{"reviewer", store.ControlChange{Transport: controlValue("headless")}, "  Reviewer  antigravity · gemini · CLI default · binary agy · transport headless (temporary)\n"},
		{"coder", store.ControlChange{Binary: controlValue("claude")}, "  Coder     claude · CLI default · CLI default · binary claude · transport headless (temporary)\n"},
	} {
		ticket, err := store.SubmitControl(ctx, root, "o", "r", store.ControlCommand{Name: store.ControlSwitch, Role: step.role, Change: &step.change})
		if err != nil {
			t.Fatal(err)
		}
		reply := filepath.Join(filepath.Dir(lock.Path()), "control-mailbox", "reply-"+ticket.Request().ID+".json")
		if err := os.Mkdir(reply, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := mailbox.Poll(ctx, c.handle); err == nil {
			t.Fatal("the lost reply was not reported")
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := ticket.Wait(canceled); !errors.Is(err, store.ErrControlUnconfirmed) {
			t.Fatalf("lost reply = %v", err)
		}
		var out bytes.Buffer
		if err := printAgents(&out, root, "o/r"); err != nil || !strings.Contains(out.String(), step.want) {
			t.Fatalf("agents = %v\n%s\nwant %s", err, &out, step.want)
		}
	}
}

func TestAgentControlStopWithdrawsTheOwner(t *testing.T) {
	root := t.TempDir()
	lock := ownRepo(t, root)
	t.Cleanup(func() { _ = lock.Release() })
	stop := startAgentControl(context.Background(), lock, newTestAgentControl(t))
	ticket, err := store.SubmitControl(context.Background(), root, "o", "r", store.ControlCommand{Name: store.ControlReset, Role: "coder"})
	if err != nil {
		t.Fatal(err)
	}
	stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if result, err := ticket.Wait(ctx); err != nil || result.Outcome != store.ControlRefused {
		t.Fatalf("request during shutdown = %+v, %v", result, err)
	}
	if err := printAgents(&bytes.Buffer{}, root, "o/r"); !errors.Is(err, store.ErrControlUnavailable) {
		t.Fatalf("agents after the stop = %v", err)
	}
}

func TestStartupFileReload(t *testing.T) {
	for _, tc := range commandSourceCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandSourceFixture(t)
			file := startupFile{path: tc.path(f, t, tc.body), repoRoot: f.checkout}
			f.useInProcess(t)
			cfg, err := file.load(context.Background())
			if strings.HasPrefix(tc.name, "main checkout") {
				if err != nil || cfg.Repo != "o/r" {
					t.Fatalf("load = %+v, %v", cfg, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "inside a linked worktree") {
				t.Fatalf("a file in a linked worktree = %+v, %v", cfg, err)
			}
		})
	}
	f := newCommandSourceFixture(t)
	f.useInProcess(t)
	path := filepath.Join(f.root, "config.json")
	for name, body := range map[string]string{
		"parse":                 `{"repo":`,
		"slots must be between": `{"repo":"o/r","coder":"claude","slots":65}`,
		"poll_interval":         `{"repo":"o/r","coder":"claude","poll_interval":9300000000}`,
		"acp":                   `{"repo":"o/r","coder":{"provider":"claude"},"reviewer":{"provider":"codex","transport":"acp"}}`,
	} {
		writeConfigAt(t, path, body)
		if _, err := (startupFile{path: path, repoRoot: f.checkout}).load(context.Background()); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("load of %s = %v, want %q", body, err, name)
		}
	}
	if _, err := (startupFile{path: f.root, repoRoot: f.checkout}).load(context.Background()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("load of a directory = %v", err)
	}
}

func TestStartupFileReloadChecksOtherRepositories(t *testing.T) {
	f := newCommandSourceFixture(t)
	other := filepath.Join(f.root, "other")
	gittest.WriteFile(t, other, "config.json", configWithoutCommands)
	gittest.Git(t, other, false, "init", "-q", "-b", "main")
	gittest.CommitAll(t, other, "initial")
	task := filepath.Join(f.root, "other-task")
	gittest.Git(t, other, false, "worktree", "add", "-q", "--detach", task)
	link := filepath.Join(f.root, "linked.json")
	if err := os.Symlink(filepath.Join(task, "config.json"), link); err != nil {
		t.Fatal(err)
	}
	f.useInProcess(t)
	if cfg, err := (startupFile{path: filepath.Join(other, "config.json"), repoRoot: f.checkout}).load(context.Background()); err != nil || cfg.Repo != "o/r" {
		t.Fatalf("a file in the main checkout of another repository = %+v, %v", cfg, err)
	}
	for _, path := range []string{filepath.Join(task, "config.json"), link} {
		if cfg, err := (startupFile{path: path, repoRoot: f.checkout}).load(context.Background()); err == nil || !strings.Contains(err.Error(), "inside a linked worktree") {
			t.Errorf("load of %s = %+v, %v", path, cfg, err)
		}
	}
}

func changeDir(t *testing.T, dir string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(wd); err != nil {
			t.Error(err)
		}
	})
}

func startupPathFixture(t *testing.T, started, decoy string) (launch, spelling string) {
	t.Helper()
	root := t.TempDir()
	launch = filepath.Join(root, "launch")
	team := filepath.Join(root, "configs", "team")
	for _, dir := range []string{launch, team} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeConfigAt(t, filepath.Join(root, "configs", "web.json"), started)
	writeConfigAt(t, filepath.Join(launch, "web.json"), decoy)
	if err := os.Symlink(team, filepath.Join(launch, "link")); err != nil {
		t.Fatal(err)
	}
	return launch, "link/../web.json"
}

func TestStartupPathKeepsTheStartedFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves parent directories before links")
	}
	gittest.Isolate(t)
	launch, spelling := startupPathFixture(t, `{"repo":"o/r","coder":"claude"}`, `{"repo":"o/decoy","coder":"claude"}`)
	gittest.Git(t, launch, false, "init", "-q")
	changeDir(t, launch)
	for _, given := range []string{spelling, launch + "/" + spelling} {
		path, err := absoluteStartupPath(given)
		if err != nil || !filepath.IsAbs(path) {
			t.Fatalf("absoluteStartupPath(%s) = %q, %v", given, path, err)
		}
		changeDir(t, t.TempDir())
		cfg, err := (startupFile{path: path, repoRoot: launch}).load(context.Background())
		if err != nil || cfg.Repo != "o/r" {
			t.Errorf("load of %s = %+v, %v", given, cfg, err)
		}
		changeDir(t, launch)
	}
}

func TestReloadNeedsACheckoutToSelectAFactory(t *testing.T) {
	gittest.Isolate(t)
	root, bare := t.TempDir(), t.TempDir()
	gittest.Git(t, bare, false, "init", "-q", "--bare")
	gittest.Git(t, bare, false, "remote", "add", "origin", "https://github.com/o/r.git")
	lock := ownRepo(t, root)
	t.Cleanup(func() { _ = lock.Release() })
	control := newTestAgentControl(t)
	control.load = func(context.Context) (*config.Config, error) { return nil, errors.New("reached the owner") }
	t.Cleanup(startAgentControl(context.Background(), lock, control))
	changeDir(t, bare)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, command := range []store.ControlCommand{{Name: store.ControlReload}, {Name: store.ControlReset, Role: "coder"}} {
		err := sendControl(ctx, &bytes.Buffer{}, root, controlCall{command: command})
		if err == nil || !strings.Contains(err.Error(), "cannot tell the repository from the current checkout") || !strings.Contains(err.Error(), selectFactoryHint) {
			t.Errorf("%s from a bare clone = %v", command.Name, err)
		}
	}
	for _, name := range dirNames(t, filepath.Join(filepath.Dir(lock.Path()), "control-mailbox")) {
		if strings.HasPrefix(name, "request-") {
			t.Errorf("a bare clone sent %s", name)
		}
	}
}
