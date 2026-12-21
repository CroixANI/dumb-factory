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
	"dumb-factory/internal/testnet"
)

// onceRun is the terminal run a CLI case must leave in the telemetry history.
type onceRun struct {
	issue  int
	status store.Status
	stage  store.Stage
}

// onceCLIRuns maps each TestOnceCLIFinalLine case to the runs its process must
// have persisted before exiting. A canceled batch is interrupted at the stage
// the coder was in, not left running.
var onceCLIRuns = map[string][]onceRun{
	"empty":    nil,
	"merged":   {{1, store.StatusSucceeded, store.StageCompleted}},
	"failed":   {{1, store.StatusFailed, store.StageFailed}},
	"quota":    {{1, store.StatusFailed, store.StageFailed}},
	"mixed":    {{1, store.StatusSucceeded, store.StageCompleted}, {2, store.StatusFailed, store.StageFailed}},
	"canceled": {{1, store.StatusInterrupted, store.StageCoding}},
}

// assertOnceTelemetry inspects what an exited CLI left on disk under its
// state root dir: every run is terminal and stored outside the removed
// worktree and runtime directory, state.json says stopped with no busy slot,
// the offline dashboard shows the same outcome and the repository lock is
// free. It only reads the history, so it cannot hide a run the process left
// unfinished by recovering it.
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
		// The last event is the terminal transition stored with the summary.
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

	// History lives under the state root, not in the worktree or the
	// runtime directory that shutdown removed.
	if raw, err := os.ReadFile(filepath.Join(dir, "worktree")); err == nil {
		worktree := strings.TrimSpace(string(raw))
		runtimeRoot, _, found := strings.Cut(worktree, string(filepath.Separator)+"worktrees"+string(filepath.Separator))
		if !found {
			t.Fatalf("unexpected worktree path %q", worktree)
		}
		for _, gone := range []string{worktree, runtimeRoot} {
			if _, err := os.Stat(gone); !os.IsNotExist(err) {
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
		"0 / " + itoa(state.Slots),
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
	if paused {
		if len(events) != 1 || events[0].Kind != "paused" || events[0].Provider != "claude" ||
			!strings.Contains(string(page), "<strong>claude</strong> paused") {
			t.Errorf("quota pause not persisted and shown offline: %+v\n%s", events, page)
		}
	} else if len(events) != 0 || strings.Contains(string(page), "<strong>claude</strong> paused") {
		t.Errorf("unexpected provider pause: %+v", events)
	}

	// Nothing keeps writing: the lock is free for the next factory.
	lock, err := store.AcquireRepoLock(dir, "o", "r")
	if err != nil {
		t.Fatalf("repository lock still held after exit: %v", err)
	}
	_ = lock.Release()
}

func itoa(n int) string { return strconv.Itoa(n) }

// TestOnceCLILiveDashboardStopsWithProcess runs the CLI with --ui while a coder
// works, interrupts it and checks that the live view showed the running issue,
// then that the interrupted run and the stopped state are stored and the
// offline dashboard keeps the final outcome. Closing the port before the
// repository lock is released is covered by TestShutdownStopsDashboardBeforeLockRelease.
func TestOnceCLILiveDashboardStopsWithProcess(t *testing.T) {
	testnet.RequireLoopback(t)
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux shell and XDG paths")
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
	})
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitOK {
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
