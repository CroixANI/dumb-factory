package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/store"
)

func newTestAgentControl(effective bool) *agentControl {
	return &agentControl{
		live: config.NewLiveAgents(&config.Config{
			Repo:     "o/r",
			Coder:    config.AgentConfig{Provider: "claude", Binary: "/opt/claude"},
			Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "antigravity", Transport: "acp"}},
		}),
		effective: func(store.ControlCommand) bool { return effective },
		logger:    discardLogger(),
	}
}

func controlValue(value string) *string { return &value }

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
			for _, effective := range []bool{false, true} {
				c := newTestAgentControl(effective)
				c.load = func(context.Context) (*config.Config, error) { return tc.cfg, tc.loadErr }
				before := c.live.Snapshot()
				result := c.handle(context.Background(), store.ControlRequest{ControlCommand: tc.command})
				if effective && tc.want == "" {
					if result.Outcome != store.ControlApplied || result.Agents == nil || *result.Agents != controlAgents(c.live.Snapshot()) || c.live.Snapshot() == before {
						t.Fatalf("accepted request = %+v", result)
					}
					if again := c.handle(context.Background(), store.ControlRequest{ControlCommand: tc.command}); again.Outcome != store.ControlUnchanged {
						t.Fatalf("repeated request = %+v", again)
					}
					continue
				}
				want := tc.want
				if want == "" {
					want = "cannot apply " + tc.command.Name + " yet; nothing changed"
				}
				if result.Outcome != store.ControlRefused || !strings.Contains(result.Detail, want) || result.Agents != nil || c.live.Snapshot() != before {
					t.Fatalf("effective = %t: refused request = %+v, want %q", effective, result, want)
				}
			}
		})
	}
}

func TestAgentControlRefusesAReloadPastItsDeadline(t *testing.T) {
	c := newTestAgentControl(true)
	ctx, cancel := context.WithCancel(context.Background())
	c.load = func(context.Context) (*config.Config, error) {
		cancel()
		return &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "codex"}, Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude"}}}, nil
	}
	if result := c.resolve(ctx, store.ControlCommand{Name: store.ControlReload}); result.Outcome != store.ControlRefused || c.live.Snapshot().Revision != 0 {
		t.Fatalf("late reload = %+v", result)
	}
}

func TestAgentsShowAnUnconfirmedChange(t *testing.T) {
	root := t.TempDir()
	lock := ownRepo(t, root)
	t.Cleanup(func() { _ = lock.Release() })
	c := newTestAgentControl(true)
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
	stop := startAgentControl(context.Background(), lock, newTestAgentControl(false))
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
