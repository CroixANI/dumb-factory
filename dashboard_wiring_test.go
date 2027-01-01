package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testnet"
)

const transcriptSecret = "TRANSCRIPT-SECRET-7f3a"

func TestValidateUIAddr(t *testing.T) {
	for _, ok := range []string{"127.0.0.1:8080", "localhost:0", ":9000", "[::1]:8080", "[::]:8080", "[fe80::1%eth0]:8080", "mini-pc.example_net.:80", "10.example:80", "pc2:80", strings.Repeat("a", 63) + ".b:80"} {
		if err := validateUIAddr(ok); err != nil {
			t.Errorf("validateUIAddr(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "8080", "127.0.0.1", "127.0.0.1:", "127.0.0.1:http", "127.0.0.1:70000", "a:b:c", "[]:0", "[:::]:8080", "bad host:8080", "[127.0.0.1]:80", "[localhost]:80", "a..b:80", "http://a:80", "a/b:80", "127.0.0.999:80", "127.0.1:80", "1.2.3.4.5:80", "1234:80", "bad-:80", "-bad:80", "a.-b:80", ".:80", strings.Repeat("a", 64) + ":80", strings.Repeat("a.", 127) + "b:80"} {
		if err := validateUIAddr(bad); err == nil {
			t.Errorf("validateUIAddr(%q) = nil, want an error", bad)
		}
	}
}

type uiEnv struct {
	*teleEnv
	addr string
}

func startUIEnv(t *testing.T, slots int) *uiEnv {
	t.Helper()
	env := startTeleEnvUI(t, t.TempDir(), slots, "127.0.0.1:0")
	st := env.store()
	var state store.FactoryState
	waitFor(t, "initial state.json", func() bool {
		s, err := st.ReadState()
		state = s
		return err == nil
	})
	if state.DashboardAddr == "" {
		t.Fatalf("state.json has no dashboard address:\n%s", logText(env.logs))
	}
	return &uiEnv{teleEnv: env, addr: state.DashboardAddr}
}

func startTeleEnvUI(t *testing.T, root string, slots int, ui string) *teleEnv {
	t.Helper()
	if ui != "" {
		testnet.RequireLoopback(t)
	}
	logs := &syncBuffer{}
	env := &teleEnv{t: t, root: root, logs: logs, logger: textLogger(logs), ticker: newManualTicker()}
	cfg := &config.Config{
		Coder:    config.AgentConfig{Binary: "claude", Model: "claude-sonnet-4-5", Effort: "medium"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude", Model: "opus", Effort: "high"}},
	}
	env.tele = startTelemetry(env.logger, stateRootFunc(root), "O", "R", testFolder, slots, false, cfg, nil, ui, time.Now, func(time.Duration) store.Ticker { return env.ticker })
	if env.tele == nil {
		t.Fatalf("telemetry did not start:\n%s", logText(logs))
	}
	t.Cleanup(func() { env.tele.close(5 * time.Second) })
	return env
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp.StatusCode, string(body)
}

func liveStatus(t *testing.T, addr string) dashboard.Status {
	t.Helper()
	code, body := get(t, "http://"+addr+dashboard.StatusPath)
	if code != http.StatusOK {
		t.Fatalf("status API = %d", code)
	}
	var st dashboard.Status
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatalf("decode status API: %v\n%s", err, body)
	}
	return st
}

func listening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func TestNoDefaultListener(t *testing.T) {
	env := startTeleEnvUI(t, t.TempDir(), 1, "")
	if env.tele.dash == nil || env.tele.dash.server != nil {
		t.Fatalf("dashboard feed = %+v, want an offline feed without a server", env.tele.dash)
	}
	st := env.store()
	file := dashboard.Path(st.Dir())
	waitFor(t, "startup dashboard.html", func() bool {
		_, err := os.Stat(file)
		return err == nil
	})
	var state store.FactoryState
	waitFor(t, "state.json", func() bool {
		s, err := st.ReadState()
		state = s
		return err == nil
	})
	if state.DashboardAddr != "" {
		t.Errorf("state = %+v, want no dashboard address", state)
	}
	if strings.Contains(logText(env.logs), "live dashboard") {
		t.Errorf("live dashboard mentioned without --ui:\n%s", logText(env.logs))
	}
}

func TestLiveAndOfflineViewsAgree(t *testing.T) {
	env := startUIEnv(t, 2)
	st := env.store()
	file := dashboard.Path(st.Dir())

	transcript := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(transcript, []byte("prompt and tool output "+transcriptSecret), 0o600); err != nil {
		t.Fatal(err)
	}

	issueRun := env.beginIssueRun(2, 7)
	prURL, branch := "https://example.test/o/r/pull/70", "feat/issue-7-x"
	started := time.Now().UTC().Add(-time.Second)
	finishedStep := started.Add(time.Second)
	issueRun.Steps = append(issueRun.Steps, store.Step{
		BlueprintID: store.BlueprintIssue, StageID: "implementation", WorkerID: "coder", Attempt: 1, Role: "coding",
		Provider: "claude", StartedAt: &started, FinishedAt: &finishedStep, DurationMS: 1000,
		Status: "success", LogFile: transcript, Summary: "implemented",
	})
	issueRun.PRURL, issueRun.Branch = prURL, branch
	if !env.tele.w.Update(issueRun, &store.Event{Type: store.EventStep, Stage: issueRun.Stage, Status: store.StatusRunning, BlueprintID: issueRun.BlueprintID, Step: &issueRun.Steps[0]}) {
		t.Fatal("telemetry dropped the step")
	}
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	pause := runner.PauseEvent{
		Kind: runner.PauseEventPaused, Time: time.Now().UTC(), Provider: "claude", Role: "coder",
		Reason: runner.QuotaReasonUsageLimit, NextAttempt: reset, ResetAt: reset,
	}
	env.tele.dash.observePause(pause, delivery.PauseImpact{Slots: []int{2}})
	env.tele.w.RecordProvider(store.ProviderEvent{
		Time: pause.Time, Kind: pause.Kind, Provider: pause.Provider, Role: pause.Role, Reason: pause.Reason,
		Slots: []int{2}, NextAttempt: &reset, ResetAt: &reset,
	})
	env.finishRun(issueRun, store.StatusSucceeded, store.StageCompleted)

	var live dashboard.Status
	waitFor(t, "live view of the finished run", func() bool {
		live = liveStatus(t, env.addr)
		return len(live.Recent) == 1 && live.Recent[0].Status == store.StatusSucceeded && len(live.Providers) == 1
	})
	code, livePage := get(t, "http://"+env.addr+"/")
	if code != http.StatusOK {
		t.Fatalf("live page = %d", code)
	}
	offlineBytes, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	offline := string(offlineBytes)

	run := live.Recent[0]
	if run.IssueNumber != 7 || run.PRURL != prURL || len(run.Steps) != 1 || run.Steps[0].LogFile != transcript {
		t.Errorf("live run = %+v", run)
	}
	if p := live.Providers[0]; p.Provider != "claude" || p.Status != "paused" || len(p.Slots) != 1 || p.Slots[0] != 2 {
		t.Errorf("live provider = %+v, want claude paused for slot 2", p)
	}
	if live.GeneratedAt == nil {
		t.Fatal("live status has no generation time")
	}
	generated := live.GeneratedAt.UTC().Format("2006-01-02 15:04:05 UTC")
	for name, page := range map[string]string{"live page": livePage, "offline file": offline} {
		for _, want := range []string{
			prURL, "#7", transcript, runner.QuotaReasonUsageLimit, generated,
			`<strong>Coder</strong> <span>claude · <span class="muted">model</span> claude-sonnet-4-5 · <span class="muted">effort</span> medium`,
			`<strong>Reviewer</strong> <span>claude · <span class="muted">model</span> opus · <span class="muted">effort</span> high`,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("%s does not show %q", name, want)
			}
		}
		if strings.Contains(page, transcriptSecret) {
			t.Errorf("%s leaks transcript content", name)
		}
	}
	_, api := get(t, "http://"+env.addr+dashboard.StatusPath)
	if strings.Contains(api, transcriptSecret) {
		t.Error("status API leaks transcript content")
	}
	if got, _ := st.ReadState(); got.DashboardAddr != env.addr {
		t.Errorf("state.json dashboard address = %q, want %q", got.DashboardAddr, env.addr)
	}
}

func TestHeartbeatDoesNotRewriteDashboard(t *testing.T) {
	env := startUIEnv(t, 1)
	st := env.store()
	file := dashboard.Path(st.Dir())
	waitFor(t, "startup dashboard.html", func() bool {
		_, err := os.Stat(file)
		return err == nil
	})
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := st.ReadState()
	version := liveStatus(t, env.addr).Version
	time.Sleep(20 * time.Millisecond)
	env.ticker.ch <- time.Now()
	waitFor(t, "heartbeat", func() bool {
		s, err := st.ReadState()
		return err == nil && s.HeartbeatAt.After(first.HeartbeatAt)
	})
	after, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("a heartbeat alone rewrote dashboard.html")
	}
	if v := liveStatus(t, env.addr).Version; v != version {
		t.Errorf("a heartbeat alone changed the live version %d -> %d", version, v)
	}
}

func TestBindFailureIsIsolated(t *testing.T) {
	testnet.RequireLoopback(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	env := startTeleEnvUI(t, t.TempDir(), 1, busy.Addr().String())
	if env.tele.dash.server != nil {
		t.Error("a server exists after a bind failure")
	}
	if !strings.Contains(logText(env.logs), "live dashboard not started") {
		t.Errorf("bind failure not reported:\n%s", logText(env.logs))
	}
	st := env.store()
	waitFor(t, "state.json", func() bool {
		s, err := st.ReadState()
		return err == nil && s.DashboardAddr == ""
	})
	env.finishRun(env.beginIssueRun(1, 3), store.StatusSucceeded, store.StageCompleted)
	if run := runForIssue(t, env.runs(), 3); run.Status != store.StatusSucceeded {
		t.Errorf("run after bind failure = %+v", run)
	}
	if _, err := os.Stat(dashboard.Path(st.Dir())); err != nil {
		t.Errorf("offline dashboard missing after bind failure: %v", err)
	}
}

func TestDashboardWriteFailureIsIsolated(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dashboard.Path(st.Dir()), "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := startTeleEnvUI(t, root, 1, "127.0.0.1:0")
	state := waitState(t, st)
	env.finishRun(env.beginIssueRun(1, 5), store.StatusSucceeded, store.StageCompleted)
	waitFor(t, "live view despite a failing static page", func() bool {
		return len(liveStatus(t, state.DashboardAddr).Recent) == 1
	})
	if n := strings.Count(logText(env.logs), "dashboard update failed, continuing without it"); n != 1 {
		t.Errorf("write failure warned %d times, want once per streak:\n%s", n, logText(env.logs))
	}
	if run := runForIssue(t, env.runs(), 5); run.Status != store.StatusSucceeded {
		t.Errorf("run = %+v", run)
	}
}

func waitState(t *testing.T, st *store.Store) store.FactoryState {
	t.Helper()
	var state store.FactoryState
	waitFor(t, "state.json", func() bool {
		s, err := st.ReadState()
		state = s
		return err == nil && s.DashboardAddr != ""
	})
	return state
}

func TestDashboardPanicIsContained(t *testing.T) {
	logs := &syncBuffer{}
	feed := &dashboardFeed{logger: textLogger(logs)}
	feed.publish(&store.Snapshot{})
	if !strings.Contains(logText(logs), "dashboard update failed") {
		t.Errorf("panic not reported:\n%s", logText(logs))
	}
}

func TestShutdownStopsDashboardBeforeLockRelease(t *testing.T) {
	root := t.TempDir()
	lock, err := store.AcquireRepoLock(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	env := startTeleEnvUI(t, root, 1, "127.0.0.1:0")
	st := env.store()
	addr := waitState(t, st).DashboardAddr
	if !listening(addr) {
		t.Fatal("live dashboard is not listening")
	}
	env.finishRun(env.beginIssueRun(1, 9), store.StatusInterrupted, "")

	env.tele.close(5 * time.Second)

	if listening(addr) {
		t.Error("dashboard still listening after telemetry closed")
	}
	if s, err := st.ReadState(); err != nil || s.Status != store.ProcessStopped {
		t.Errorf("state after close = %+v, %v; want stopped", s, err)
	}
	page, err := os.ReadFile(dashboard.Path(st.Dir()))
	if err != nil || !strings.Contains(string(page), "#9") || !strings.Contains(string(page), "interrupted") {
		t.Errorf("final dashboard does not show the interrupted run (%v):\n%s", err, page)
	}
	if _, err := store.AcquireRepoLock(root, "o", "r"); err == nil {
		t.Fatal("repository lock was free before release")
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	again, err := store.AcquireRepoLock(root, "o", "r")
	if err != nil {
		t.Fatalf("lock not reacquirable after release: %v", err)
	}
	_ = again.Release()
	env.tele.close(time.Second)
}

func TestUIFlagUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"empty":        {"--ui", ""},
		"port only":    {"--ui", "8080"},
		"missing port": {"--ui=127.0.0.1"},
		"bad port":     {"--ui", "127.0.0.1:web"},
	} {
		t.Run(name, func(t *testing.T) {
			runHelperExpectExit(t, args, exitUsage)
		})
	}
}

func textLogger(w io.Writer) *slog.Logger { return slog.New(slog.NewTextHandler(w, nil)) }

func runHelperExpectExit(t *testing.T, args []string, want int) {
	t.Helper()
	cfg := t.TempDir() + "/missing/config.json"
	cmdArgs := append([]string{"-test.run=^TestHelperProcessRun$", "--", "--config", cfg}, args...)
	cmd := exec.Command(os.Args[0], cmdArgs...)
	cmd.Env = append(os.Environ(), helperRunEnv+"=1")
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected exit error, got %v:\n%s", err, out)
	}
	if code := exitErr.ExitCode(); code != want {
		t.Errorf("exit code = %d, want %d:\n%s", code, want, out)
	}
	if _, statErr := os.Stat(cfg); !os.IsNotExist(statErr) {
		t.Errorf("config was created before argument validation: %v", statErr)
	}
}

func TestDashboardShowsTheConfiguredRepositoryName(t *testing.T) {
	env := startTeleEnvUI(t, t.TempDir(), 1, "127.0.0.1:0")
	st := env.store()
	var state store.FactoryState
	waitFor(t, "state.json", func() bool {
		s, err := st.ReadState()
		state = s
		return err == nil
	})
	if state.Repository != "o/r" {
		t.Errorf("stored repository = %q, want the canonical name", state.Repository)
	}
	if got := liveStatus(t, state.DashboardAddr).Repository; got != "O/R" {
		t.Errorf("API repository = %q, want the configured name", got)
	}
	_, live := get(t, "http://"+state.DashboardAddr+"/")
	var offline string
	waitFor(t, "dashboard.html", func() bool {
		data, err := os.ReadFile(dashboard.Path(st.Dir()))
		offline = string(data)
		return err == nil
	})
	for mode, page := range map[string]string{"live": live, "offline": offline} {
		if !strings.Contains(page, "<h1>O/R</h1>") {
			t.Errorf("%s: the header lacks the configured name", mode)
		}
	}
}
