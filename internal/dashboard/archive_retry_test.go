package dashboard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const archivePR = "https://github.com/owner/repo/pull/88"

type archiveReports struct {
	t      *testing.T
	st     *store.Store
	path   string
	static *Static
	live   *Server

	mu       sync.Mutex
	clock    time.Time
	last     *store.Snapshot
	warnings []error
}

func newArchiveReports(t *testing.T) *archiveReports {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir, "owner", "repo")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	a := &archiveReports{
		t:     t,
		st:    st,
		path:  path,
		live:  NewServer(ServerOptions{Repository: "owner/repo", Slots: 1}),
		clock: t0,
	}
	a.static = NewStatic(path, StaticOptions{Repository: "owner/repo", Slots: 1, Warn: a.warn})
	t.Cleanup(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if len(a.warnings) > 0 {
			t.Errorf("dashboard warnings: %v", a.warnings)
		}
	})
	return a
}

func (a *archiveReports) warn(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.warnings = append(a.warnings, err)
}

func (a *archiveReports) publish(s *store.Snapshot) {
	a.static.Publish(s)
	a.live.Publish(s)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.last = s
}

func (a *archiveReports) lastSnapshot() *store.Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.last == nil {
		a.t.Fatal("no snapshot published")
	}
	return a.last
}

func (a *archiveReports) now() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clock = a.clock.Add(time.Second)
	return a.clock
}

func (a *archiveReports) session(record func(w *store.Writer)) {
	a.t.Helper()
	rec, err := a.st.Recover(a.now())
	if err != nil {
		a.t.Fatal(err)
	}
	w, err := store.NewWriter(a.st, rec, store.WriterOptions{
		Repository: "owner/repo", Slots: 1, RecentLimit: 5, Now: a.now,
		OnSnapshot: a.publish,
	})
	if err != nil {
		a.t.Fatal(err)
	}
	record(w)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		a.t.Fatal(err)
	}
}

func (a *archiveReports) begin(w *store.Writer, stage store.Stage) store.RunSummary {
	a.t.Helper()
	r, err := w.Begin(store.RunSummary{
		Kind: store.KindArchive, BlueprintID: store.BlueprintArchive, Milestone: "release/1", MilestoneNumber: 3,
		ArchiveChanges: []string{"group-dashboard-attempts"}, Branch: "spec/archive-milestone-3", Stage: stage,
	})
	if err != nil {
		a.t.Fatal(err)
	}
	w.Update(r, nil)
	return r
}

func (a *archiveReports) failEarly(w *store.Writer) string {
	r := a.begin(w, store.StagePreparingWorktree)
	finished := a.now()
	r.FailureCause, r.FailureStage = store.FailureAttribution(&r, store.StatusFailed)
	r.Status, r.Stage, r.Summary, r.FinishedAt = store.StatusFailed, store.StageFailed, "prepare worktree failed", &finished
	w.Update(r, nil)
	return r.RunID
}

func (a *archiveReports) succeed(w *store.Writer) string {
	r := a.begin(w, store.StageArchiving)
	started := a.now()
	finished := a.now()
	r.Steps = []store.Step{{
		BlueprintID: store.BlueprintArchive, StageID: "archive", Attempt: 1, WorkerID: "coder", Role: "coder", Provider: "claude",
		StartedAt: &started, FinishedAt: &finished, DurationMS: finished.Sub(started).Milliseconds(), Status: "success", CostUSD: ptr(0.25),
	}}
	r.PRURL = archivePR
	merged := a.now()
	r.Status, r.Stage, r.Summary, r.FinishedAt = store.StatusSucceeded, store.StageCompleted, store.SummaryArchiveMerged, &merged
	r.Delivery = &store.DeliveryEvidence{Kind: store.DeliveryMerged, At: merged, PRURL: archivePR}
	w.Update(r, nil)
	return r.RunID
}

func (a *archiveReports) pages() map[string]string {
	a.t.Helper()
	offline, err := os.ReadFile(a.path)
	if err != nil {
		a.t.Fatal(err)
	}
	return map[string]string{"offline": string(offline), "live": liveResponse(a.t, a.live, "/")}
}

func onlyTask(t *testing.T, name, page string) string {
	t.Helper()
	blocks := taskBlocks(t, dashboardSection(t, page, "history"))
	if len(blocks) != 1 {
		t.Fatalf("%s: history rows = %d, want one archive task", name, len(blocks))
	}
	for _, block := range blocks {
		return block
	}
	return ""
}

func onlyCycle(t *testing.T, name, page string) string {
	t.Helper()
	for cycle := range taskBlocks(t, dashboardSection(t, page, "history")) {
		return cycle
	}
	t.Fatalf("%s: no archive task", name)
	return ""
}

func countCard(t *testing.T, page, id string) string {
	t.Helper()
	_, after, ok := strings.Cut(page, `id="`+id+`"`)
	card, _, closed := strings.Cut(after, "</div>\n")
	if !ok || !closed {
		t.Fatalf("missing card %s", id)
	}
	return card
}

func checkReportParity(t *testing.T, pages map[string]string) {
	t.Helper()
	if dashboardSection(t, pages["offline"], "history") != dashboardSection(t, pages["live"], "history") {
		t.Error("history differs between offline and live reports")
	}
	for _, id := range []string{"task-counts", "run-counts"} {
		if countCard(t, pages["offline"], id) != countCard(t, pages["live"], id) {
			t.Errorf("card %s differs between offline and live reports", id)
		}
	}
}

func TestArchiveWithEarlyFailuresRendersOneTaskInBothReports(t *testing.T) {
	a := newArchiveReports(t)
	var ids []string
	a.session(func(w *store.Writer) {
		for i := 0; i < 26; i++ {
			ids = append(ids, a.failEarly(w))
		}
	})

	pages := a.pages()
	checkReportParity(t, pages)
	for name, page := range pages {
		summary := taskRow(t, onlyTask(t, name, page))
		block := taskPage(t, page, onlyCycle(t, name, page))
		for _, want := range []string{`<span class="history-number">archive release/1</span>`, `<span class="chip is-failed"><span aria-hidden="true">✕</span>failed</span>`} {
			if !strings.Contains(summary, want) {
				t.Errorf("%s: failing archive summary lacks %q: %s", name, want, summary)
			}
		}
		for _, want := range []string{
			"0 succeeded · 26 failed · 0 escalated · 0 interrupted · 0 running · 0 executions · 0 logical steps",
			"Retry causes: preparation at preparing_worktree ×25",
			"No pull request recorded.",
		} {
			if !strings.Contains(block, want) {
				t.Errorf("%s: failing archive details lack %q", name, want)
			}
		}
		if n := strings.Count(block, "failure preparation at preparing_worktree"); n != 26 {
			t.Errorf("%s: early failures shown = %d, want 26", name, n)
		}
		if !strings.HasPrefix(taskOutcomes(t, page), "succeeded=0 failed=1 ") || !strings.Contains(countCard(t, page, "run-counts"), "0 succeeded · 26 failed") {
			t.Errorf("%s: cards = %q / %q, want one failed task over 26 failed runs", name, taskOutcomes(t, page), countCard(t, page, "run-counts"))
		}
		if strings.Count(block, "No steps recorded.") != 26 || strings.Contains(block, `<tr class="step"`) {
			t.Errorf("%s: early failures must not invent steps", name)
		}
	}

	a.session(func(w *store.Writer) {
		ids = append(ids, a.succeed(w))
	})

	pages = a.pages()
	checkReportParity(t, pages)
	for name, page := range pages {
		summary := taskRow(t, onlyTask(t, name, page))
		block := taskPage(t, page, onlyCycle(t, name, page))
		for _, want := range []string{
			`<span class="history-number">archive release/1</span>`,
			`<span class="chip is-succeeded"><span aria-hidden="true">✓</span>succeeded</span>`,
			`<a href="` + archivePR + `" target="_blank" rel="noopener"><span class="history-pr-word">PR </span>#88</a>`,
			`<span class="complete" title="$0.2500, 1/1 measured">$0.25</span>`,
		} {
			if !strings.Contains(summary, want) {
				t.Errorf("%s: recovered archive summary lacks %q: %s", name, want, summary)
			}
		}
		for _, want := range []string{
			"1 succeeded · 26 failed · 0 escalated · 0 interrupted · 0 running · 1 execution · 1 logical step",
			"Retry causes: preparation at preparing_worktree ×26",
			`<span data-reason="merged">merged</span>`,
			`<tr class="pr-merged"><td><a href="` + archivePR + `" target="_blank" rel="noopener">`,
			"<td>confirmed merged</td>",
			"Latest 1 of 1 finished tasks",
		} {
			if !strings.Contains(block+dashboardSection(t, page, "history"), want) {
				t.Errorf("%s: recovered archive details lack %q", name, want)
			}
		}
		if n := strings.Count(block, `<details class="attempt"`); n != 27 {
			t.Errorf("%s: archive expands to %d runs, want 27", name, n)
		}
		for i, id := range ids {
			if !strings.Contains(block, `data-run="`+id+`"`) {
				t.Errorf("%s: run %d (%s) missing from the archive task", name, i+1, id)
			}
		}
		if n := strings.Count(block, `<tr class="step"`); n != 1 {
			t.Errorf("%s: step rows = %d, want only the successful archive execution", name, n)
		}
		if !strings.HasPrefix(taskOutcomes(t, page), "succeeded=1 failed=0 ") || !strings.Contains(countCard(t, page, "run-counts"), "1 succeeded · 26 failed") {
			t.Errorf("%s: cards = %q / %q, want one succeeded task over 27 runs", name, taskOutcomes(t, page), countCard(t, page, "run-counts"))
		}
	}

	st, raw := decodeStatus(t, a.live)
	if st.Tasks.Counts != (store.TaskCounts{Total: 1, Succeeded: 1}) || st.Aggregates.Runs.Total != 27 || st.Aggregates.Runs.Failed != 26 {
		t.Errorf("status counts = %+v, runs = %+v", st.Tasks.Counts, st.Aggregates.Runs)
	}
	if len(st.Recent) != 5 || len(st.Tasks.History) != 1 {
		t.Fatalf("status recent = %d, history = %d; want limited runs and one grouped task", len(st.Recent), len(st.Tasks.History))
	}
	task := st.Tasks.History[0]
	if task.Kind != store.KindArchive || task.Status != store.TaskSucceeded || task.Reason != store.DeliveryMerged || task.Inferred {
		t.Errorf("status task = %+v, want a verified merged archive", task)
	}
	if len(task.Attempts) != 27 || task.Runs.Failed != 26 || task.Executions != 1 || len(task.PRs) != 1 || task.PRs[0].Status != store.PRMerged {
		t.Errorf("status task runs = %d (%+v), executions = %d, PRs = %+v", len(task.Attempts), task.Runs, task.Executions, task.PRs)
	}
	for i, attempt := range task.Attempts {
		if attempt.RunID != ids[i] {
			t.Errorf("status attempt %d = %s, want %s", i+1, attempt.RunID, ids[i])
		}
		if i == 26 {
			continue
		}
		if attempt.FailureCause != store.RetryCausePreparation || attempt.FailureStage != store.StagePreparingWorktree || len(attempt.Steps) != 0 {
			t.Errorf("status attempt %d = %+v, want an early preparation failure without steps", i+1, attempt)
		}
		if i > 0 && attempt.RetryCause != store.RetryCausePreparation {
			t.Errorf("status attempt %d retry cause = %q", i+1, attempt.RetryCause)
		}
	}
	if last := task.Attempts[26]; last.RetryCause != store.RetryCausePreparation || last.Status != store.StatusSucceeded {
		t.Errorf("successful attempt = %+v", last)
	}
	want, err := json.Marshal(statusTasks(a.lastSnapshot().Tasks, DefaultHistoryLimit))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw["tasks"]) != string(want) {
		t.Errorf("status tasks differ from the final writer snapshot")
	}
}
