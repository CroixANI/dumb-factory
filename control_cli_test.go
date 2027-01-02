package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

type controlOwnerProcess struct {
	dir    string
	cmd    *exec.Cmd
	output *syncBuffer
}

func controlCLICommand(ctx context.Context, dir, state string, args ...string) *exec.Cmd {
	cmd := onceCLICommand(ctx, dir, "")
	cmd.Args = append([]string{os.Args[0], "-test.run=^TestHelperProcessRun$", "--"}, args...)
	cmd.Env = append(cmd.Env, "XDG_STATE_HOME="+state, "HOME="+dir)
	return cmd
}

func runControl(t *testing.T, dir, state string, wantCode int, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := controlCLICommand(ctx, dir, state, args...)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode {
		t.Fatalf("%q: exit = %v, want %d\n%s", args, err, wantCode, out)
	}
	return string(out)
}

func startControlOwner(t *testing.T, state, repository, batch, configPath, body string, args ...string) *controlOwnerProcess {
	t.Helper()
	dir := t.TempDir()
	writeOnceFixtures(t, dir, 1)
	if err := os.Remove(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, configPath)), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCLIFile(t, dir, configPath, body, 0o600)
	p := &controlOwnerProcess{dir: dir, output: &syncBuffer{}}
	p.cmd = controlCLICommand(context.Background(), dir, state, args...)
	p.cmd.Env = append(p.cmd.Env, "BATCH="+batch, "FAKE_REPOSITORY="+repository, helperControlPollEnv+"=20ms")
	p.cmd.Stdout, p.cmd.Stderr = p.output, p.output
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.kill)
	return p
}

func (p *controlOwnerProcess) kill() {
	if p.cmd.ProcessState == nil {
		testcmd.Write(filepath.Join(p.dir, "release"), "release\n")
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
	}
}

func (p *controlOwnerProcess) await(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ready(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s:\n%s", what, p.output.text())
		}
	}
}

const controlE2EOther = "o/other\n" +
	"  Coder     claude · opus · CLI default · binary claude · transport headless\n" +
	"  Reviewer  Disabled\n"

const controlE2EFirst = "o/r\n" +
	"  Coder     claude · CLI default · CLI default · binary claude · transport headless\n" +
	"  Reviewer  antigravity · gemini · high · binary agy · transport acp\n"

func TestLiveAgentCommandsEndToEnd(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	state, elsewhere := t.TempDir(), t.TempDir()
	const firstConfig = `{"repo":"o/r","workflow_skill":"skill.md","coder":"claude","poll_interval":1,"reviewer":{"provider":"agy","transport":"acp","model":"gemini","effort":"high"}}`
	const otherConfig = `{"repo":"o/other","workflow_skill":"skill.md","coder":{"provider":"claude","model":"opus"},"poll_interval":1}`
	first := startControlOwner(t, state, "o/r", "canceled", "web.json", firstConfig, "--config", "web.json")
	first.await(t, "the occupied slot", func() bool { return testcmd.Exists(filepath.Join(first.dir, "ready")) })
	other := startControlOwner(t, state, "o/other", "quota", ".config/dumb-factory/config.json", otherConfig)
	other.await(t, "the quota pause", func() bool {
		data, err := os.ReadFile(filepath.Join(state, "dumb-factory", "o", "other", "provider-events.jsonl"))
		return err == nil && strings.Contains(string(data), "paused")
	})

	both := controlE2EOther + controlE2EFirst
	other.await(t, "both owners", func() bool { return runControl(t, elsewhere, state, exitOK, "agents") == both })
	if out := runControl(t, elsewhere, state, exitOK, "agents", "--repo", "O/R"); out != controlE2EFirst {
		t.Fatalf("filtered list:\n%s", out)
	}
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "agents", "--repo", "o/missing"), "o/missing: no running continuous factory")

	shown := func() {
		t.Helper()
		want := listedAgentRows(t, runControl(t, elsewhere, state, exitOK, "agents", "--repo", "o/r"))
		first.await(t, "the dashboard to show\n"+want, func() bool {
			page, err := os.ReadFile(filepath.Join(state, "dumb-factory", "o", "r", "dashboard.html"))
			return err == nil && dashboardAgentRows(string(page)) == want
		})
	}
	shown()
	reviewer := func(want string) {
		t.Helper()
		got := runControl(t, elsewhere, state, exitOK, "agents", "--repo", "o/r")
		if !strings.HasSuffix(got, "\n  Reviewer  "+want+"\n") || !strings.Contains(got, strings.Split(controlE2EFirst, "\n")[1]) {
			t.Fatalf("agents = %s\nwant reviewer %s", got, want)
		}
	}
	const fileReviewer = "antigravity · gemini · high · binary agy · transport acp"
	for _, step := range []struct {
		args     []string
		outcome  string
		reviewer string
	}{
		{[]string{"--provider", "codex", "--model", "m"}, "applied", "codex · m · CLI default · binary codex · transport headless (temporary)"},
		{[]string{"--provider", "codex", "--model", "m"}, "unchanged", "codex · m · CLI default · binary codex · transport headless (temporary)"},
		{[]string{"--reset"}, "applied", fileReviewer},
		{[]string{"--provider", "codex", "--transport", "app-server"}, "applied", "codex · CLI default · CLI default · binary codex · transport app-server (temporary)"},
		{[]string{"--transport", "headless"}, "applied", "codex · CLI default · CLI default · binary codex · transport headless (temporary)"},
		{[]string{"--reset"}, "applied", fileReviewer},
		{[]string{"--transport", "headless"}, "applied", "antigravity · gemini · high · binary agy · transport headless (temporary)"},
		{[]string{"--transport", "acp"}, "applied", fileReviewer},
		{[]string{"--reset"}, "unchanged", fileReviewer},
	} {
		args := append([]string{"switch", "reviewer", "--repo", "o/r"}, step.args...)
		if out := runControl(t, elsewhere, state, exitOK, args...); out != "o/r: "+step.outcome+"\n" {
			t.Fatalf("%q = %q, want %s", args, out, step.outcome)
		}
		reviewer(step.reviewer)
		shown()
	}
	if out := runControl(t, first.dir, state, exitOK, "switch", "coder", "--model", "opus"); out != "o/r: applied\n" {
		t.Fatalf("switch coder = %q", out)
	}
	requireCLIText(t, runControl(t, elsewhere, state, exitOK, "agents", "--repo", "o/r"), "  Coder     claude · opus · CLI default · binary claude · transport headless (temporary)\n", "  Reviewer  "+fileReviewer+"\n")
	shown()
	if out := runControl(t, elsewhere, state, exitOK, "agents", "--repo", "o/other"); out != controlE2EOther {
		t.Fatalf("the switch reached another factory:\n%s", out)
	}
	if out := runControl(t, first.dir, state, exitOK, "switch", "coder", "--reset"); out != "o/r: applied\n" {
		t.Fatalf("reset coder = %q", out)
	}
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "switch", "coder", "--repo", "o/other", "--provider", "codex", "--transport", "acp"), `unsupported coder transport "acp"`)
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "switch", "coder", "--repo", "o/r", "--provider", "codex", "--transport", "app-server"), `unsupported coder transport "app-server"`)
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "switch", "reviewer", "--repo", "o/r", "--transport", "app-server"), `unsupported reviewer transport "app-server" for provider "antigravity"`)
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "switch", "reviewer", "--repo", "o/other", "--reset"), "the reviewer is disabled")
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "switch", "coder", "--model", "m"), "--repo <owner/repo>", "dumb-factory agents")

	writeCLIFile(t, first.dir, "web.json", strings.Replace(firstConfig, `"coder":"claude"`, `"coder":"tools/claude"`, 1), 0o600)
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "reload", "--repo", "o/r"), `refused: reload coder: binary "tools/claude"`)
	if out := runControl(t, elsewhere, state, exitOK, "reload", "--repo", "o/other"); out != "o/other: unchanged\n" {
		t.Fatalf("reload of the other factory = %q", out)
	}
	writeCLIFile(t, first.dir, "web.json", strings.Replace(firstConfig, `"poll_interval":1`, `"poll_interval":1,"slots":2`, 1), 0o600)
	runControl(t, elsewhere, state, exitOK, "switch", "coder", "--repo", "o/r", "--provider", "codex")
	if out := runControl(t, elsewhere, state, exitOK, "reload", "--repo", "o/r"); out != "o/r: applied; changed settings that need a restart: slots\n" {
		t.Fatalf("reload = %q", out)
	}
	shown()
	writeCLIFile(t, first.dir, "web.json", otherConfig, 0o600)
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "reload", "--repo", "o/r"), `configuration names repository "o/other"`)
	if err := os.Remove(filepath.Join(first.dir, "web.json")); err != nil {
		t.Fatal(err)
	}
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "reload", "--repo", "o/r"), "refused: reload: read the startup file")
	if out := runControl(t, elsewhere, state, exitOK, "agents"); out != both {
		t.Fatalf("a refused request changed the settings:\n%s", out)
	}
	if testcmd.Exists(filepath.Join(first.dir, "web.json")) {
		t.Error("reload started setup")
	}

	if err := first.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	first.await(t, "the stopping owner to withdraw", func() bool { return runControl(t, elsewhere, state, exitOK, "agents") == controlE2EOther })
	requireCLIText(t, runControl(t, elsewhere, state, exitFailure, "reload", "--repo", "o/r"), "no running continuous factory accepts live changes")
	testcmd.Write(filepath.Join(first.dir, "release"), "release\n")
	if err := first.cmd.Wait(); err != nil {
		t.Fatalf("the drained owner failed: %v\n%s", err, first.output.text())
	}
	other.kill()
	if out := runControl(t, elsewhere, state, exitOK, "agents"); out != "No running continuous factories.\n" {
		t.Fatalf("a crashed owner is listed:\n%s", out)
	}
	if names := dirNames(t, elsewhere); len(names) != 0 {
		t.Errorf("the commands started a factory: %v", names)
	}
}

func TestReloadReadsTheStartedFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	state := t.TempDir()
	const started = `{"repo":"o/r","workflow_skill":"skill.md","coder":"claude","poll_interval":1}`
	const decoy = `{"repo":"o/decoy","workflow_skill":"skill.md","coder":"claude","poll_interval":1}`
	launch, spelling := startupPathFixture(t, started, decoy)
	owner := startControlOwner(t, state, "o/r", "canceled", "unused.json", decoy, "--config", launch+"/"+spelling)
	owner.await(t, "the running coder", func() bool { return testcmd.Exists(filepath.Join(owner.dir, "ready")) })
	requireCLIText(t, runControl(t, t.TempDir(), state, exitOK, "reload", "--repo", "o/r"), "o/r: unchanged")
}

func TestBoundedOwnerAcceptsNoLiveChanges(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	state := t.TempDir()
	owner := startControlOwner(t, state, "o/r", "canceled", "once.json", `{"repo":"o/r","workflow_skill":"skill.md","coder":"claude"}`, "--config", "once.json", "--once")
	owner.await(t, "the running coder", func() bool { return testcmd.Exists(filepath.Join(owner.dir, "ready")) })
	requireCLIText(t, runControl(t, t.TempDir(), state, exitFailure, "switch", "coder", "--repo", "o/r", "--model", "m"), "no running continuous factory accepts live changes")
	if out := runControl(t, t.TempDir(), state, exitOK, "agents"); out != "No running continuous factories.\n" {
		t.Fatalf("--once is listed:\n%s", out)
	}
	testcmd.Write(filepath.Join(owner.dir, "release"), "release\n")
	if err := owner.cmd.Wait(); err != nil {
		t.Fatalf("--once failed: %v\n%s", err, owner.output.text())
	}
	if _, err := os.Stat(filepath.Join(state, "dumb-factory", "o", "r", "control-mailbox")); !os.IsNotExist(err) {
		t.Errorf("--once created a control mailbox: %v", err)
	}
}

func TestUsageNamesTheLiveCommands(t *testing.T) {
	dir := t.TempDir()
	requireCLIText(t, runControl(t, dir, dir, exitOK, "--help"), "switch <coder|reviewer> [--repo <owner/repo>]", "reload [--repo <owner/repo>]")
	requireCLIText(t, runControl(t, dir, dir, exitOK, "switch", "--help"), "switch <coder|reviewer> [--repo <owner/repo>]")
}

func TestLiveAgentCommandsRejectArguments(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	for _, tc := range []struct {
		args string
		want string
	}{
		{"--config x.json agents", "does not accept --config"},
		{"reload --config x.json", "does not accept --config"},
		{"switch coder --config x.json --model m", "does not accept --config"},
		{"--once reload", "cannot be combined with --once"},
		{"--ui 127.0.0.1:1 agents", "cannot be combined with --ui"},
		{"agents extra", `unexpected argument "extra"`},
		{"agents --repo bad", "invalid --repo"},
		{"reload --repo o/r/x", "invalid --repo"},
		{"reload --repo o/r --repo o/r", "supply it once"},
		{"reload --model m", "flag provided but not defined"},
		{"switch", "name the role first"},
		{"switch archive --reset", "name the role first"},
		{"switch coder", "name at least one setting"},
		{"switch coder --reset --model m", "--reset cannot be combined"},
		{"switch coder --model a --model b", "supply it once"},
		{"switch coder --slots 2", "flag provided but not defined"},
	} {
		tc := tc
		t.Run(tc.args, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			requireCLIText(t, runControl(t, dir, dir, exitUsage, strings.Fields(tc.args)...), tc.want, "Usage: dumb-factory ")
			if names := dirNames(t, dir); len(names) != 0 {
				t.Errorf("a rejected command wrote %v", names)
			}
		})
	}
}
