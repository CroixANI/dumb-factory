package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func viewOf(t *testing.T, page string) string {
	t.Helper()
	_, after, ok := strings.Cut(page, `<main id="view" class="blocks">`)
	view, _, closed := strings.Cut(after, "</main>")
	if !ok || !closed {
		t.Fatal("page has no view")
	}
	return view
}

func factoryBanner(t *testing.T, page string) string {
	t.Helper()
	_, after, ok := strings.Cut(viewOf(t, page), `<div class="banner factory-state" id="factory-state"`)
	banner, _, closed := strings.Cut(after, "</div>")
	if !ok || !closed {
		t.Fatalf("view has no factory state:\n%s", viewOf(t, page))
	}
	return banner
}

func slotRun(issue, slot int, stage store.Stage) store.RunSummary {
	return store.RunSummary{
		RunID: "run-" + string(rune('a'+issue)), CycleID: "cycle-" + string(rune('a'+issue)), Kind: store.KindIssue, IssueNumber: issue, Slot: slot,
		Status: store.StatusRunning, Stage: stage, StartedAt: t0.Add(-time.Hour), UpdatedAt: t0,
		Steps: []store.Step{{Role: "coder", Provider: "claude"}},
	}
}

func drainingSnap(since time.Time) *store.Snapshot {
	snap := groupedSnapshot(t0, []store.RunSummary{slotRun(7, 1, store.StageCoding), slotRun(9, 3, store.StageReviewing)})
	snap.Status, snap.DrainingSince = store.ProcessDraining, &since
	return snap
}

func TestStoppingFactoryShowsSinceWhenAndItsWorkingSlots(t *testing.T) {
	since := t0.Add(-2 * time.Minute)
	banner := factoryBanner(t, render(t, Input{Repository: "o/r", Slots: 3, Snapshot: drainingSnap(since)}))
	for _, want := range []string{
		` data-factory-state="stopping" role="status"><strong class="is-stopping"><span aria-hidden="true">◐</span> Stopping</strong>`,
		`since <time datetime="2026-12-18T10:28:00Z">`,
		`<span data-working="2">Slots 1, 3 still working. The factory exits when their turns finish and deliver their results.</span>`,
	} {
		if !strings.Contains(banner, want) {
			t.Errorf("stopping banner lacks %q:\n%s", want, banner)
		}
	}

	idle := &store.Snapshot{GeneratedAt: t0, Status: store.ProcessDraining, DrainingSince: &since}
	if banner := factoryBanner(t, render(t, Input{Slots: 2, Snapshot: idle})); !strings.Contains(banner, `<span data-working="0">No slot is working.`) {
		t.Errorf("stopping without busy slots:\n%s", banner)
	}
	unknown := &store.Snapshot{GeneratedAt: t0, Status: store.ProcessDraining}
	if banner := factoryBanner(t, render(t, Input{Slots: 1, Snapshot: unknown})); !strings.Contains(banner, `since <span class="unknown">unknown</span>`) {
		t.Errorf("stopping without a start time:\n%s", banner)
	}
}

func TestRunningFactoryHasNoStateBanner(t *testing.T) {
	for name, status := range map[string]store.ProcessStatus{"running": store.ProcessRunning, "older snapshot": ""} {
		snap := activeSnap(7, t0)
		snap.Status = status
		if page := render(t, Input{Slots: 1, Snapshot: snap}); strings.Contains(page, "data-factory-state") {
			t.Errorf("%s: factory state shown", name)
		}
	}
}

func TestLiveDashboardShowsTheStopWithoutAReload(t *testing.T) {
	server := NewServer(ServerOptions{Repository: "o/r", Slots: 3})
	running := drainingSnap(t0)
	running.Status, running.DrainingSince = store.ProcessRunning, nil
	server.Publish(running)
	before := liveStatus(t, server)
	if before.Factory != store.ProcessRunning || before.Draining != nil || strings.Contains(liveResponse(t, server, "/"), "data-factory-state") {
		t.Fatalf("running status = %+v", before)
	}

	since := t0.Add(time.Second)
	server.Publish(drainingSnap(since))
	after := liveStatus(t, server)
	if after.Version <= before.Version || after.InstanceID != before.InstanceID || after.Factory != store.ProcessDraining || after.Draining == nil || !after.Draining.Equal(since) {
		t.Fatalf("draining status = %+v", after)
	}
	page := liveResponse(t, server, "/")
	if !strings.Contains(factoryBanner(t, page), "Slots 1, 3 still working") || !strings.Contains(page, `data-live="1"`) {
		t.Errorf("live page after the first signal:\n%s", viewOf(t, page))
	}
	if cards := strings.Count(dashboardSection(t, page, "active"), `data-state="running"`); cards != 2 {
		t.Errorf("working slot cards = %d, want 2", cards)
	}
}

func liveStatus(t *testing.T, s *Server) Status {
	t.Helper()
	var st Status
	if err := json.Unmarshal([]byte(liveResponse(t, s, StatusPath)), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestStoppedReportShowsTheOutcomeOfEachStep(t *testing.T) {
	done := t0.Add(-time.Minute)
	succeeded := slotRun(7, 1, store.StageCompleted)
	succeeded.Status, succeeded.FinishedAt, succeeded.Summary = store.StatusSucceeded, &done, store.SummaryMerged
	stopped := slotRun(9, 2, store.StageReviewing)
	stopped.Status, stopped.FinishedAt, stopped.Summary = store.StatusInterrupted, &done, "stopped by shutdown"
	stopped.FailureCause, stopped.FailureStage = store.ShutdownAttribution(&stopped)
	snap := groupedSnapshot(t0, []store.RunSummary{succeeded, stopped})
	since := t0.Add(-10 * time.Minute)
	snap.Status, snap.DrainingSince = store.ProcessStopped, &since
	page := render(t, Input{Repository: "o/r", Slots: 2, Snapshot: snap})
	banner := factoryBanner(t, page)
	for _, want := range []string{
		`data-factory-state="stopped" role="status"><strong class="is-stopped"><span aria-hidden="true">○</span> Stopped</strong>`,
		`at <time datetime="2026-12-18T10:30:00Z">`, "This snapshot shows the outcome of each finished step.",
	} {
		if !strings.Contains(banner, want) {
			t.Errorf("stopped banner lacks %q:\n%s", want, banner)
		}
	}
	history := dashboardPage(t, page, "history")
	for _, want := range []string{"#7", "#9", "succeeded", "interrupted"} {
		if !strings.Contains(history, want) {
			t.Errorf("history lacks %q", want)
		}
	}
	if task := taskPage(t, page, stopped.CycleID); !strings.Contains(task, "failure shutdown at reviewing") {
		t.Errorf("task page lacks the shutdown failure:\n%s", task)
	}
}
