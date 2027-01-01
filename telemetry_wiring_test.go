package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const testFolder = "/work/clone"

type manualTicker struct{ ch chan time.Time }

func newManualTicker() *manualTicker { return &manualTicker{ch: make(chan time.Time, 8)} }

func (m *manualTicker) C() <-chan time.Time { return m.ch }
func (m *manualTicker) Stop()               {}

type teleEnv struct {
	t      *testing.T
	root   string
	logs   *syncBuffer
	logger *slog.Logger
	ticker *manualTicker
	tele   *telemetry
}

func stateRootFunc(root string) func() (string, error) {
	return func() (string, error) { return root, nil }
}

func startTeleEnvAt(t *testing.T, root string, slots int, now func() time.Time) *teleEnv {
	t.Helper()
	return startTeleEnvMode(t, root, slots, now, false)
}

func startTeleEnvMode(t *testing.T, root string, slots int, now func() time.Time, continuous bool) *teleEnv {
	t.Helper()
	if now == nil {
		now = time.Now
	}
	logs := &syncBuffer{}
	env := &teleEnv{t: t, root: root, logs: logs, logger: slog.New(slog.NewTextHandler(logs, nil)), ticker: newManualTicker()}
	env.tele = startTelemetry(env.logger, stateRootFunc(root), "O", "R", testFolder, slots, continuous, &config.Config{}, nil, "", now, func(time.Duration) store.Ticker { return env.ticker })
	if env.tele == nil {
		t.Fatalf("telemetry did not start:\n%s", logText(logs))
	}
	t.Cleanup(func() { env.tele.close(5 * time.Second) })
	return env
}

func (e *teleEnv) store() *store.Store {
	e.t.Helper()
	st, err := store.Open(e.root, "o", "r")
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *teleEnv) runs() []store.RunSummary {
	e.t.Helper()
	e.tele.close(5 * time.Second)
	rec, err := e.store().Recover(time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return rec.Runs
}

func runForIssue(t *testing.T, runs []store.RunSummary, issue int) store.RunSummary {
	t.Helper()
	for _, r := range runs {
		if r.IssueNumber == issue {
			return r
		}
	}
	t.Fatalf("no run for issue %d in %d runs", issue, len(runs))
	return store.RunSummary{}
}

func (e *teleEnv) beginIssueRun(slot, issue int) store.RunSummary {
	e.t.Helper()
	sum, err := e.tele.w.Begin(store.RunSummary{
		BlueprintID: store.BlueprintIssue,
		Kind:        store.KindIssue,
		IssueNumber: issue,
		Slot:        slot,
		Stage:       store.StagePreparingWorktree,
		Status:      store.StatusRunning,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return sum
}

func (e *teleEnv) finishRun(sum store.RunSummary, status store.Status, stage store.Stage) {
	e.t.Helper()
	now := e.tele.w.Now()
	sum.Status, sum.FinishedAt = status, &now
	if stage != "" {
		sum.Stage = stage
	}
	ev := store.Event{Type: store.EventStage, Stage: sum.Stage, Status: status, BlueprintID: sum.BlueprintID}
	if !e.tele.w.Update(sum, &ev) {
		e.t.Fatal("telemetry dropped the run update")
	}
}

func TestStartTelemetryReportsRecovery(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).UTC()
	crashed, err := st.StartRun(store.RunSummary{Kind: store.KindIssue, IssueNumber: 7, Slot: 1, BlueprintID: store.BlueprintIssue, Stage: store.StageCoding}, old)
	if err != nil {
		t.Fatal(err)
	}
	finished := old.Add(time.Minute)
	if _, err := st.StartRun(store.RunSummary{Kind: store.KindIssue, IssueNumber: 3, Status: store.StatusSucceeded, FinishedAt: &finished,
		Steps: []store.Step{{Role: "coding", DurationMS: 1000}}}, old); err != nil {
		t.Fatal(err)
	}
	runDir, err := st.RunDir(crashed.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, store.EventsFileName), []byte(`{"ts":"2026-12-18T02:`), store.FilePerm); err != nil {
		t.Fatal(err)
	}
	bad, err := st.NewRunID(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRunDir(bad); err != nil {
		t.Fatal(err)
	}
	badDir, _ := st.RunDir(bad)
	if err := os.WriteFile(filepath.Join(badDir, store.SummaryFileName), []byte("{not json"), store.FilePerm); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendProviderEvent(store.ProviderEvent{Time: old, Kind: runner.PauseEventPaused, Provider: "claude", Role: "review"}); err != nil {
		t.Fatal(err)
	}

	env := startTeleEnvAt(t, root, 2, nil)
	logs := logText(env.logs)
	if !strings.Contains(logs, "recovered interrupted runs") || !strings.Contains(logs, "telemetry history problem") {
		t.Errorf("recovery was not reported:\n%s", logs)
	}
	snap := env.tele.w.Snapshot()
	if len(snap.Active) != 0 || snap.Aggregates.Runs.Interrupted != 1 || snap.Aggregates.Runs.Succeeded != 1 {
		t.Errorf("after recovery: %d active, %+v", len(snap.Active), snap.Aggregates.Runs)
	}
	if len(snap.Providers) != 1 || snap.Providers[0].Kind != runner.PauseEventPaused {
		t.Errorf("provider history = %+v, want the stored pause", snap.Providers)
	}
	var state store.FactoryState
	waitFor(t, "startup state", func() bool {
		var ok bool
		state, ok = env.tele.w.State()
		return ok
	})
	if state.BusySlots != 0 || state.Slots != 2 {
		t.Errorf("startup state = %+v; want two idle slots, no restored work", state)
	}
	if state.Folder != testFolder {
		t.Errorf("startup state folder = %q, want %q", state.Folder, testFolder)
	}

	env.finishRun(env.beginIssueRun(1, 7), store.StatusSucceeded, store.StageCompleted)
	runs := env.runs()
	var interrupted, succeeded int
	for _, r := range runs {
		if r.IssueNumber != 7 {
			continue
		}
		switch r.Status {
		case store.StatusInterrupted:
			interrupted++
		case store.StatusSucceeded:
			succeeded++
		}
	}
	if len(runs) != 3 || interrupted != 1 || succeeded != 1 {
		t.Errorf("runs = %d (interrupted %d, succeeded %d), want 3 with one retry beside one interrupted run", len(runs), interrupted, succeeded)
	}
	if agg := store.Aggregate(runs, time.Now()); agg.Runs.Total != 3 || agg.Usage.Steps != 1 {
		t.Errorf("rebuilt aggregates = %+v, steps %d", agg.Runs, agg.Usage.Steps)
	}
}

func TestStartTelemetryFailureDisablesRecording(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state-root-is-a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func() (string, error){
		"state directory error": func() (string, error) { return "", errors.New("no home") },
		"unusable state root":   stateRootFunc(file),
	}
	for name, root := range cases {
		t.Run(name, func(t *testing.T) {
			logs := &syncBuffer{}
			tele := startTelemetry(slog.New(slog.NewTextHandler(logs, nil)), root, "o", "r", testFolder, 1, false, &config.Config{}, nil, "", time.Now, nil)
			if tele != nil {
				t.Fatal("telemetry started on an unusable state directory")
			}
			if !strings.Contains(logText(logs), "telemetry disabled") {
				t.Errorf("no warning logged:\n%s", logText(logs))
			}
			if tele.recorder() != nil {
				t.Error("nil telemetry returned a recorder")
			}
			tele.close(time.Second)
		})
	}
}
