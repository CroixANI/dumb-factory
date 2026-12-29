package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testnet"
)

type onceRun struct {
	issue  int
	status store.Status
	stage  store.Stage
}

var onceCLIRuns = map[string][]onceRun{
	"empty":    nil,
	"merged":   {{1, store.StatusSucceeded, store.StageCompleted}},
	"failed":   {{1, store.StatusFailed, store.StageFailed}},
	"quota":    {{1, store.StatusFailed, store.StageFailed}},
	"mixed":    {{1, store.StatusSucceeded, store.StageCompleted}, {2, store.StatusFailed, store.StageFailed}},
	"canceled": {{1, store.StatusInterrupted, store.StageCoding}},
}

func assertOnceTelemetry(t *testing.T, dir string, want []onceRun, paused, live bool) {
	t.Helper()
	st, err := store.Open(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}

	state, err := st.ReadState()
	if err != nil {
		t.Fatalf("state.json after exit: %v", err)
	}
	if state.Status != store.ProcessStopped || state.BusySlots != 0 || len(state.SlotActivity) != state.Slots {
		t.Errorf("state after exit = %+v, want stopped with idle slots", state)
	}
	for _, slot := range state.SlotActivity {
		if slot.Busy || slot.RunID != "" {
			t.Errorf("slot %d still shows a run after exit: %+v", slot.Slot, slot)
		}
	}
	if !live && state.DashboardAddr != "" {
		t.Errorf("state advertises dashboard %q without --ui", state.DashboardAddr)
	}
	daily, err := store.ReadDaily(st.DailyPath())
	if err != nil {
		t.Fatal(err)
	}
	if daily.SlotTimeStartedAt != nil {
		t.Errorf("--once started recording slot time at %v", daily.SlotTimeStartedAt)
	}
	for _, day := range daily.Days {
		if len(day.Hours) != 0 {
			t.Errorf("--once added time on %s: %+v", day.Day, day.Hours)
		}
	}

	ids, err := st.RunIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != len(want) {
		t.Fatalf("stored runs = %v, want %d", ids, len(want))
	}
	runs := map[int]store.RunSummary{}
	for _, id := range ids {
		sum, err := st.ReadSummary(id)
		if err != nil {
			t.Fatalf("read run %s: %v", id, err)
		}
		runs[sum.IssueNumber] = sum
		if !sum.Finished() || sum.FinishedAt == nil || sum.Repository != "" && sum.Repository != "o/r" {
			t.Errorf("run %s is not a finished o/r run: %+v", id, sum)
		}
		log, err := st.ReadEvents(id)
		if err != nil || log.Malformed != 0 || log.TornTail || len(log.Events) == 0 {
			t.Fatalf("events of %s = %+v, %v", id, log, err)
		}
		if last := log.Events[len(log.Events)-1]; last.Status != sum.Status || last.Stage != sum.Stage {
			t.Errorf("last event of %s = %s/%s, summary %s/%s", id, last.Stage, last.Status, sum.Stage, sum.Status)
		}
	}
	for _, w := range want {
		got, ok := runs[w.issue]
		if !ok || got.Status != w.status || got.Stage != w.stage {
			t.Errorf("run for issue %d = %s/%s (stored: %v), want %s/%s", w.issue, got.Stage, got.Status, ok, w.stage, w.status)
		}
	}

	if raw, err := os.ReadFile(filepath.Join(dir, "worktree")); err == nil {
		worktree := strings.TrimSpace(string(raw))
		runtimeRoot, _, found := strings.Cut(worktree, string(filepath.Separator)+"worktrees"+string(filepath.Separator))
		if !found {
			t.Fatalf("unexpected worktree path %q", worktree)
		}
		edit := filepath.Join(worktree, "edit.txt")
		retained := testcmd.Exists(edit) && testcmd.Read(edit) == "retained"
		for _, gone := range []string{worktree, runtimeRoot} {
			if _, err := os.Stat(gone); !retained && !os.IsNotExist(err) {
				t.Errorf("%s survived shutdown: %v", gone, err)
			}
		}
		if rel, err := filepath.Rel(runtimeRoot, st.Dir()); err == nil && !strings.HasPrefix(rel, "..") {
			t.Errorf("telemetry %s lies inside the runtime directory %s", st.Dir(), runtimeRoot)
		}
	} else if len(want) > 0 {
		t.Fatalf("fake git recorded no worktree: %v", err)
	}

	page, err := os.ReadFile(dashboard.Path(st.Dir()))
	if err != nil {
		t.Fatalf("offline dashboard after exit: %v", err)
	}
	counts := map[store.Status]int{}
	for _, w := range want {
		counts[w.status]++
	}
	wantPage := []string{
		"No active runs.",
		`<strong class="slots-busy">0 / ` + itoa(state.Slots) + `</strong> <span class="cov">busy</span>`,
		itoa(counts[store.StatusSucceeded]) + " succeeded · " + itoa(counts[store.StatusFailed]) + " failed · " +
			itoa(counts[store.StatusEscalated]) + " escalated · " + itoa(counts[store.StatusInterrupted]) + " interrupted",
	}
	for _, w := range want {
		wantPage = append(wantPage, "#"+itoa(w.issue), `class="status-`+string(w.status)+`"`)
	}
	for _, part := range wantPage {
		if !strings.Contains(string(page), part) {
			t.Errorf("offline dashboard lacks %q:\n%s", part, page)
		}
	}

	events, skipped, err := st.ReadProviderEvents(0)
	if err != nil || skipped != 0 {
		t.Fatalf("provider events = %+v, skipped %d, %v", events, skipped, err)
	}
	pauseNotice := `limit-paused" data-provider="claude" data-status="paused" data-reason="quota"`
	if paused {
		if len(events) != 1 || events[0].Kind != "paused" || events[0].Provider != "claude" ||
			!strings.Contains(string(page), pauseNotice) {
			t.Errorf("quota pause not persisted and shown offline: %+v\n%s", events, page)
		}
	} else if len(events) != 0 || strings.Contains(string(page), pauseNotice) {
		t.Errorf("unexpected provider pause: %+v", events)
	}

	lock, err := store.AcquireRepoLock(dir, "o", "r")
	if err != nil {
		t.Fatalf("repository lock still held after exit: %v", err)
	}
	_ = lock.Release()
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestOnceCLILiveDashboardStopsWithProcess(t *testing.T) {
	testnet.RequireLoopback(t)
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	dir := t.TempDir()
	writeOnceFixtures(t, dir, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := onceCLICommand(ctx, dir, "canceled", "--once", "--ui", "127.0.0.1:0")
	st, err := store.Open(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}

	var addr string
	out, err := runUntilCoderReady(ctx, t, cmd, dir, func() {
		var live store.FactoryState
		waitFor(t, "live dashboard address in state.json", func() bool {
			live, _ = st.ReadState()
			return live.DashboardAddr != ""
		})
		addr = live.DashboardAddr
		if live.Status != store.ProcessRunning {
			t.Errorf("state while running = %s, want running", live.Status)
		}
		var status dashboard.Status
		waitFor(t, "running issue on the live dashboard", func() bool {
			status = liveStatus(t, addr)
			return len(status.Active) == 1 && status.Active[0].Stage == store.StageCoding
		})
		if status.Active[0].IssueNumber != 1 || status.Slots != 1 || len(status.Recent) != 0 {
			t.Errorf("live status = %+v, want issue 1 coding in the only slot", status)
		}
		if code, page := get(t, "http://"+addr+"/"); code != 200 || !strings.Contains(page, "#1") {
			t.Errorf("live page = %d, want a page showing issue #1", code)
		}
	}, cliForce)
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure {
		t.Fatalf("exit: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "live dashboard listening") || !strings.Contains(string(out), addr) {
		t.Errorf("live dashboard start not logged for %q:\n%s", addr, out)
	}
	if addr == "" {
		t.Fatal("live dashboard never published its address")
	}
	assertOnceTelemetry(t, dir, onceCLIRuns["canceled"], false, true)
}
