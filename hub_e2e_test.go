package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/fleet"
	"dumb-factory/internal/hub"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testnet"
)

type hubFactory struct {
	t          *testing.T
	repository string
	batch      string
	dir        string
	stateRoot  string
	cmd        *exec.Cmd
	output     *syncBuffer
}

func newHubFactory(t *testing.T, stateRoot, repository, batch string) *hubFactory {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &hubFactory{t: t, repository: repository, batch: batch, dir: dir, stateRoot: stateRoot}
	writeOnceFixtures(t, f.dir, 2)
	editCLIConfig(t, f.dir, func(cfg *config.Config) {
		cfg.Repo = repository
		cfg.PollInterval = 60
		cfg.ProviderLimits = &config.ProviderLimitsConfig{Providers: []string{}}
	})
	return f
}

func (f *hubFactory) start() {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	f.t.Cleanup(cancel)
	cmd, output := onceCLICommand(ctx, f.dir, f.batch, "--ui", "127.0.0.1:0"), &syncBuffer{}
	cmd.Env = append(cmd.Env, "XDG_STATE_HOME="+f.stateRoot, "FAKE_REPOSITORY="+f.repository)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdout, cmd.Stderr = output, output
	if err := os.Remove(filepath.Join(f.dir, "events")); err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.cmd, f.output = cmd, output
	f.t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Signal(os.Interrupt)
			_ = cmd.Wait()
		}
		if f.t.Failed() {
			f.t.Logf("output of %s:\n%s", f.repository, output.text())
		}
	})
}

func (f *hubFactory) waitForDiscovery() {
	f.t.Helper()
	waitForResumeE2E(f.t, "the issue discovery of "+f.repository, func() bool {
		events, err := os.ReadFile(filepath.Join(f.dir, "events"))
		return err == nil && strings.Contains(string(events), "discovery\n")
	})
}

func (f *hubFactory) stop(force bool) {
	f.t.Helper()
	if err := f.cmd.Process.Signal(os.Interrupt); err != nil {
		f.t.Fatal(err)
	}
	want := exitOK
	if force {
		want = exitFailure
		waitForResumeE2E(f.t, "the first shutdown signal", func() bool { return strings.Contains(f.output.text(), shutdownRequestedMessage) })
		if err := f.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			f.t.Fatal(err)
		}
	}
	_ = f.cmd.Wait()
	if code := f.cmd.ProcessState.ExitCode(); code != want {
		f.t.Fatalf("%s stopped with exit code %d, want %d", f.repository, code, want)
	}
	if !strings.Contains(f.output.text(), "no workable open issues") {
		f.t.Errorf("%s never completed its issue discovery", f.repository)
	}
}

func (f *hubFactory) crash() {
	f.t.Helper()
	if err := f.cmd.Process.Kill(); err != nil {
		f.t.Fatal(err)
	}
	_ = f.cmd.Wait()
}

func (f *hubFactory) statePath() string {
	return filepath.Join(f.stateRoot, store.AppDirName, filepath.FromSlash(f.repository), store.StateFileName)
}

func (f *hubFactory) state() store.FactoryState {
	f.t.Helper()
	data, err := os.ReadFile(f.statePath())
	if err != nil {
		f.t.Fatal(err)
	}
	st, err := store.DecodeState(data)
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

func (f *hubFactory) ageHeartbeat(age time.Duration) {
	f.t.Helper()
	st := f.state()
	st.HeartbeatAt = time.Now().Add(-age)
	data, err := json.Marshal(st)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := store.WriteFileAtomic(f.statePath(), data); err != nil {
		f.t.Fatal(err)
	}
}

type hubOverview struct {
	InstanceID string `json:"instance_id"`
	Summary    struct {
		Active         int `json:"active"`
		BusySlots      int `json:"busy_slots"`
		Capacity       int `json:"capacity"`
		NeedsAttention int `json:"needs_attention"`
	} `json:"summary"`
	Repositories []struct {
		Repository string      `json:"repository"`
		Folder     string      `json:"folder"`
		State      fleet.State `json:"state"`
		Slots      struct {
			Working int `json:"working"`
			Free    int `json:"free"`
		} `json:"slots"`
	} `json:"repositories"`
}

func readHubOverview(t *testing.T, base string) hubOverview {
	t.Helper()
	code, body := get(t, base+hub.OverviewPath)
	var overview hubOverview
	if code == http.StatusServiceUnavailable {
		return overview
	}
	if err := json.Unmarshal([]byte(body), &overview); err != nil || code != http.StatusOK {
		t.Fatalf("overview = %d, %v: %s", code, err, body)
	}
	return overview
}

func liveThroughHub(t *testing.T, base, repository string) (dashboard.Status, bool) {
	t.Helper()
	code, body := get(t, base+"/r/"+repository+"/api/status")
	var status dashboard.Status
	if code == http.StatusServiceUnavailable {
		return status, false
	}
	if err := json.Unmarshal([]byte(body), &status); err != nil || code != http.StatusOK || status.Repository != repository {
		t.Fatalf("status of %s = %d, %v: %s", repository, code, err, body)
	}
	return status, true
}

func expectDashboardPage(t *testing.T, base, repository, mode string) string {
	t.Helper()
	code, page := get(t, base+"/r/"+repository+"/")
	if code != http.StatusOK || !strings.Contains(page, `data-mode="`+mode+`"`) || !strings.Contains(page, repository) {
		t.Errorf("page of %s = %d, want the %s dashboard:\n%.2000s", repository, code, mode, page)
	}
	return page
}

func TestHubFollowsTwoFactories(t *testing.T) {
	testnet.RequireLoopback(t)
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	home := t.TempDir()
	busy := newHubFactory(t, home, "o/r", "canceled")
	idle := newHubFactory(t, home, "o/idle", "empty")
	hubProcess, base := startHubCLI(t, home)
	waitForResumeE2E(t, "an empty overview", func() bool { return hubRepositories(t, base) == "ready" })

	busy.start()
	idle.start()
	var overview hubOverview
	waitForResumeE2E(t, "two active factories with one busy slot", func() bool {
		overview = readHubOverview(t, base)
		return overview.Summary.Active == 2 && overview.Summary.BusySlots == 1
	})
	if overview.Summary.Capacity != 4 || overview.Summary.NeedsAttention != 0 {
		t.Errorf("summary = %+v", overview.Summary)
	}
	for i, f := range []*hubFactory{idle, busy} {
		repo := overview.Repositories[i]
		if repo.Repository != f.repository || repo.Folder != f.dir || repo.Slots.Working != i || repo.Slots.Free != 2-i {
			t.Errorf("repository %d = %+v, want %s in %s", i, repo, f.repository, f.dir)
		}
	}
	waitForResumeE2E(t, "the running issue on the live dashboard", func() bool {
		status, live := liveThroughHub(t, base, busy.repository)
		return live && len(status.Active) == 1 && status.Active[0].IssueNumber == 1
	})
	if page := expectDashboardPage(t, base, busy.repository, "live"); !regexp.MustCompile(`<a class="mono row-task" href="#task=[^"]+" data-task-link="row:slot:1:[^"]+">#1</a>`).MatchString(page) {
		t.Error("the live dashboard lacks issue #1 in its slot card")
	}
	busy.waitForDiscovery()
	idle.waitForDiscovery()
	first, live := liveThroughHub(t, base, idle.repository)
	if !live {
		t.Fatal("the idle factory has no live dashboard")
	}
	expectDashboardPage(t, base, idle.repository, "live")

	idle.crash()
	if _, live := liveThroughHub(t, base, idle.repository); live {
		t.Error("the dashboard of a killed factory still answers")
	}
	expectDashboardPage(t, base, idle.repository, "offline")
	idle.ageHeartbeat(2 * fleet.SignalTimeout)
	waitForResumeE2E(t, "the crash", func() bool { return hubRepositories(t, base) == "ready, o/idle no signal, o/r active" })
	if attention := readHubOverview(t, base).Summary.NeedsAttention; attention != 1 {
		t.Errorf("%d repositories need attention after a crash, want 1", attention)
	}

	idle.start()
	waitForResumeE2E(t, "the restarted factory under the same address", func() bool {
		status, live := liveThroughHub(t, base, idle.repository)
		return live && status.InstanceID != first.InstanceID
	})

	idle.waitForDiscovery()

	busy.stop(true)
	waitForResumeE2E(t, "the orderly stop", func() bool { return hubRepositories(t, base) == "ready, o/idle active, o/r stopped" })
	if _, live := liveThroughHub(t, base, busy.repository); live {
		t.Error("the dashboard of a stopped factory still answers")
	}
	if page := expectDashboardPage(t, base, busy.repository, "offline"); !strings.Contains(page, `class="status-interrupted"`) {
		t.Error("the saved report lacks the interrupted run")
	}

	before, beforeStop := readHubOverview(t, base), idle.state()
	if err := hubProcess.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := hubProcess.Wait(); err != nil {
		t.Fatalf("hub did not stop cleanly: %v", err)
	}
	if code, _ := get(t, "http://"+beforeStop.DashboardAddr+dashboard.StatusPath); code != http.StatusOK {
		t.Errorf("the factory dashboard = %d without a hub", code)
	}
	if _, restarted := startHubCLIAt(t, home, strings.TrimPrefix(base, "http://")); restarted != base {
		t.Fatalf("the restarted hub listens on %s, want %s", restarted, base)
	}
	waitForResumeE2E(t, "the restarted hub", func() bool { return hubRepositories(t, base) == "ready, o/idle active, o/r stopped" })
	if after := readHubOverview(t, base); after.InstanceID == before.InstanceID {
		t.Error("the restarted hub kept its instance ID, so an open page would not update")
	}
	if _, live := liveThroughHub(t, base, idle.repository); !live {
		t.Error("the restarted hub does not open the live dashboard")
	}
	if after := idle.state(); after.PID != beforeStop.PID || after.Status != store.ProcessRunning {
		t.Errorf("the factory changed with the hub: %+v", after)
	}
	idle.stop(false)
}
