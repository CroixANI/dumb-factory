package dashboard

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func taskBlocks(t *testing.T, section string) map[string]string {
	t.Helper()
	blocks := map[string]string{}
	parts := strings.Split(section, `<div class="task" `)
	for _, part := range parts[1:] {
		_, rest, ok := strings.Cut(part, `data-cycle="`)
		id, _, closed := strings.Cut(rest, `"`)
		if !ok || !closed {
			t.Fatalf("task row without a cycle: %s", part)
		}
		blocks[id] = part
	}
	return blocks
}

func taskRow(t *testing.T, block string) string {
	t.Helper()
	_, after, ok := strings.Cut(block, ">\n")
	row, _, closed := strings.Cut(after, "\n</div>")
	if !ok || !closed {
		t.Fatalf("task row without content: %s", block)
	}
	return row
}

func manyRetriesSnapshot() *store.Snapshot {
	var runs []store.RunSummary
	for i := 0; i < 51; i++ {
		runs = append(runs, cycleRun(fmt.Sprintf("retry-%02d", i), "cycle-retry", i+1, t0.Add(time.Duration(i)*time.Minute), store.StatusFailed))
	}
	for i := 0; i < 49; i++ {
		runs = append(runs, cycleRun(fmt.Sprintf("single-%02d", i), fmt.Sprintf("cycle-single-%02d", i), 1, t0.Add(-time.Duration(i+1)*time.Hour), store.StatusFailed))
	}
	return groupedSnapshot(t0.Add(2*time.Hour), runs)
}

func TestTaskHistoryShowsManyRetriesAlongsideOtherTasks(t *testing.T) {
	snap := manyRetriesSnapshot()
	s := NewServer(ServerOptions{Repository: "o/r", HistoryLimit: 50})
	s.Publish(snap)
	pages := map[string]string{
		"offline": render(t, Input{Repository: "o/r", Snapshot: snap, HistoryLimit: 50}),
		"live":    liveResponse(t, s, "/"),
	}
	for name, page := range pages {
		history := dashboardSection(t, page, "history")
		blocks := taskBlocks(t, history)
		if len(blocks) != 50 {
			t.Fatalf("%s: history rows = %d, want 50", name, len(blocks))
		}
		if !strings.Contains(history, "Latest 50 of 50 finished tasks") {
			t.Errorf("%s: history count missing", name)
		}
		retry := blocks["cycle-retry"]
		if strings.Contains(retry, "<details") || strings.Contains(taskRow(t, retry), "runs") {
			t.Errorf("%s: a history row must neither expand nor count runs: %s", name, retry)
		}
		records := taskPage(t, page, "cycle-retry")
		if n := strings.Count(records, `<details class="attempt"`); n != 51 {
			t.Errorf("%s: repeated task shows %d runs on its page, want 51", name, n)
		}
		for i := 0; i < 51; i++ {
			if !strings.Contains(records, fmt.Sprintf(`data-run="retry-%02d"`, i)) {
				t.Errorf("%s: repeated task lacks run retry-%02d", name, i)
			}
		}
		for i := 0; i < 49; i++ {
			id := fmt.Sprintf("cycle-single-%02d", i)
			if _, ok := blocks[id]; !ok {
				t.Errorf("%s: missing task %s", name, id)
				continue
			}
			if strings.Count(taskPage(t, page, id), `<details class="attempt"`) != 1 {
				t.Errorf("%s: single-run task %s shows extra runs", name, id)
			}
		}
	}
	st, _ := decodeStatus(t, s)
	if len(st.Tasks.History) != 50 || len(st.Recent) != 50 || st.Aggregates.Runs.Total != 100 {
		t.Errorf("status history = %d tasks, %d recent runs, %d runs", len(st.Tasks.History), len(st.Recent), st.Aggregates.Runs.Total)
	}
	if !strings.Contains(countCard(t, pages["offline"], "task-counts"), `<strong>50</strong> tasks`) || !strings.Contains(countCard(t, pages["offline"], "run-counts"), `<span class="stat-value">100</span>`) {
		t.Errorf("cards do not show 50 tasks and 100 physical runs")
	}
}

func TestTaskSectionsMatchBetweenOfflineAndLive(t *testing.T) {
	waiting := cycleRun("waiting", "cycle-waiting", 1, t0.Add(-time.Hour), store.StatusRunning)
	waiting.Stage, waiting.PRURL = store.StageWaitingMerge, taskPR
	waiting.SlotTransitions = []store.SlotTransition{{Time: t0.Add(-time.Hour), Slot: 1}, {Time: t0.Add(-30 * time.Minute), Slot: 0}}
	active := cycleRun("active", "cycle-active", 1, t0, store.StatusRunning)
	active.Stage, active.Slot = store.StageCoding, 1
	runs := []store.RunSummary{
		cycleRun("a1", "cycle-a", 1, t0.Add(-3*time.Hour), store.StatusFailed),
		cycleRun("a2", "cycle-a", 2, t0.Add(-2*time.Hour), store.StatusFailed),
		cycleRun("b1", "cycle-b", 1, t0.Add(-90*time.Minute), store.StatusEscalated),
		waiting, active,
	}
	snap := groupedSnapshot(t0.Add(time.Hour), runs)
	s := NewServer(ServerOptions{Repository: "o/r", Slots: 1})
	s.Publish(snap)
	offline := render(t, Input{Repository: "o/r", Slots: 1, Snapshot: snap})
	live := liveResponse(t, s, "/")
	for _, id := range []string{"tasks", "history"} {
		if dashboardSection(t, offline, id) != dashboardSection(t, live, id) {
			t.Errorf("section %s differs between offline and live views", id)
		}
	}
	counts := countCard(t, offline, "task-counts")
	if counts != countCard(t, live, "task-counts") {
		t.Errorf("task distribution differs: offline %q live %q", counts, countCard(t, live, "task-counts"))
	}
	if !strings.Contains(counts, `<p class="distribution-total" id="task-total" data-finished="2" data-open="2"><strong>4</strong> tasks · 2 finished · 2 open</p>`) {
		t.Errorf("task total = %q", counts)
	}
	if got := taskOutcomes(t, offline); got != "succeeded=0 failed=1 escalated=1 interrupted=0 waiting=1 running=1" {
		t.Errorf("task outcomes = %q", got)
	}
	tasks := dashboardSection(t, offline, "tasks")
	open := taskBlocks(t, tasks)
	if _, ok := open["cycle-waiting"]; !ok {
		t.Errorf("waiting task missing from open tasks")
	}
	if _, ok := open["cycle-active"]; !ok {
		t.Errorf("active task missing from open tasks")
	}
	history := taskBlocks(t, dashboardSection(t, offline, "history"))
	if _, ok := history["cycle-waiting"]; ok || len(history) != 2 {
		t.Errorf("history = %d rows, waiting task must stay outside history", len(history))
	}
	if strings.Contains(dashboardSection(t, offline, "active"), "cycle-waiting") || strings.Contains(dashboardSection(t, offline, "active"), "<code>waiting</code>") {
		t.Errorf("waiting task appears in occupied slots")
	}
	w := open["cycle-waiting"]
	if !strings.Contains(taskRow(t, w), `title="$0.1000, 1/1 measured">$0.10<`) || !strings.Contains(w, `href="`+taskPR+`"`) || !strings.Contains(taskRow(t, w), " so far") {
		t.Errorf("waiting task lost usage, PR link or open elapsed time: %s", w)
	}
}

func TestTaskExpansionKeysSurviveRefresh(t *testing.T) {
	running := cycleRun("r1", "cycle-keep", 1, t0, store.StatusRunning)
	running.Stage, running.Slot = store.StageCoding, 1
	other := cycleRun("o1", "cycle-other", 1, t0.Add(-time.Hour), store.StatusFailed)
	s := NewServer(ServerOptions{})
	s.Publish(groupedSnapshot(t0.Add(time.Minute), []store.RunSummary{running, other}))
	before := liveResponse(t, s, "/")
	if !strings.Contains(dashboardSection(t, before, "tasks"), `data-key="task:cycle-keep"`) {
		t.Fatalf("running task lacks its row key")
	}

	failed := cycleRun("r1", "cycle-keep", 1, t0, store.StatusFailed)
	retry := cycleRun("r2", "cycle-keep", 2, t0.Add(5*time.Minute), store.StatusFailed)
	s.Publish(groupedSnapshot(t0.Add(time.Hour), []store.RunSummary{failed, retry, other}))
	after := liveResponse(t, s, "/")
	history := dashboardSection(t, after, "history")
	for _, key := range []string{`data-key="task:cycle-keep"`, `data-key="task:cycle-other"`} {
		if strings.Count(history, key) != 1 {
			t.Errorf("refreshed history has %d copies of %s", strings.Count(history, key), key)
		}
	}
	records := taskPage(t, after, "cycle-keep")
	for _, key := range []string{`data-key="page-run:cycle-keep:r1"`, `data-key="page-run:cycle-keep:r2"`} {
		if strings.Count(records, key) != 1 {
			t.Errorf("refreshed task page has %d copies of %s", strings.Count(records, key), key)
		}
	}
	if strings.Contains(history, "<details") || strings.Contains(records, " open>") {
		t.Errorf("history rows must not expand and task page details must start closed")
	}
	_, swap, ok := strings.Cut(after, "function swap(html){")
	if !ok {
		t.Fatal("live script lacks swap")
	}
	keep := strings.Index(swap, "keepExpanded(next);")
	replace := strings.Index(swap, `document.getElementById("view").replaceWith(next)`)
	if keep < 0 || replace < 0 || keep > replace {
		t.Errorf("live refresh must restore expansion before replacing the view")
	}
	for _, hook := range []string{`querySelectorAll("details[data-key]")`, `getAttribute("data-key")`, "ds[i].open=true"} {
		if !strings.Contains(after, hook) {
			t.Errorf("live script missing %q", hook)
		}
	}
	if strings.Contains(render(t, Input{}), "keepExpanded") {
		t.Errorf("offline report must not include live refresh hooks")
	}
}

func TestTaskDetailsShowIndependentCoverage(t *testing.T) {
	run := cycleRun("r1", "cycle-mixed", 1, t0, store.StatusFailed)
	second := run.Steps[0]
	run.Steps[0].ReasoningTokens, run.Steps[0].CacheReadTokens, run.Steps[0].InputTokens = ptr[int64](0), ptr[int64](40), ptr[int64](100)
	second.StageID, second.Role, second.WorkerID = "review", "reviewer", "reviewer"
	second.Provider, second.Model, second.CostUSD, second.CacheWriteTokens = "codex", "gpt", nil, ptr[int64](7)
	second.LogFile = "/logs/codex.log"
	run.Steps = append(run.Steps, second)
	out := render(t, Input{Snapshot: groupedSnapshot(t0.Add(time.Hour), []store.RunSummary{run})})
	block := taskPage(t, out, "cycle-mixed")
	for _, want := range []string{
		`<span class="partial">0</span> <span class="cov">partial, 1/2 measured</span>`,
		`<span class="partial">40</span> <span class="cov">partial, 1/2 measured</span>`,
		`<span class="partial">7</span> <span class="cov">partial, 1/2 measured</span>`,
		`<span class="partial">$0.1000</span> <span class="cov">partial, 1/2 measured</span>`,
		"<th>Cache read tokens</th><th>Cache write tokens</th><th>Reasoning tokens</th>",
		"<code>/logs/codex.log</code>",
		"codex<div class=\"cov\">gpt</div>",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("task details missing %q", want)
		}
	}
	steps := strings.Split(block, `<tr class="step"`)
	if len(steps) != 3 {
		t.Fatalf("step rows = %d, want 2", len(steps)-1)
	}
	if !strings.Contains(steps[1], `<td><span class="complete">0</span></td>`) {
		t.Errorf("measured zero reasoning missing from the first execution: %s", steps[1])
	}
	if strings.Count(steps[2], `<span class="unknown">unknown</span>`) < 3 {
		t.Errorf("unmeasured counters of the second execution must read unknown: %s", steps[2])
	}
}

func TestTaskDetailsExplainDeliveryAndWaits(t *testing.T) {
	resolved := t0.Add(2 * time.Hour)
	started := t0
	finished := t0.Add(10 * time.Minute)
	usage := store.Usage{Steps: 2, CostUSD: store.Metric[float64]{Total: ptr(0.5), Measured: 2, Eligible: 2}}
	cycle := store.CycleOutcome{
		CycleID: "cycle-delivered", Kind: store.KindIssue, IssueNumber: 9, PRURL: taskPR,
		Status: store.TaskSucceeded, Reason: store.DeliveryMerged, StartedAt: t0, EffectiveAt: resolved,
		RunIDs: []string{"r1", "r2"}, Runs: store.RunCounts{Total: 2, Succeeded: 1, Failed: 1}, Executions: 2, Occurrences: 1,
		Usage: usage,
		PRs: []store.PRUsage{{Number: 42, URL: taskPR, Status: store.PRMerged, ResolvedAt: &resolved, Executions: 2, Usage: usage,
			Durations: store.Durations{WorkerMS: 20 * time.Minute.Milliseconds(), ReadyWaitMS: time.Hour.Milliseconds()}}},
		Timing: store.TaskTiming{ElapsedMS: 2 * time.Hour.Milliseconds(), Durations: store.Durations{
			WorkerMS: 20 * time.Minute.Milliseconds(), HostMS: 30 * time.Second.Milliseconds(),
			QuotaWaitMS: 5 * time.Minute.Milliseconds(), ReadyWaitMS: time.Hour.Milliseconds(),
		}},
		Attempts: []store.RunAttempt{
			{RunID: "r1", Sequence: 1, Status: store.StatusFailed, Stage: store.StageFailed, StartedAt: t0, FailureCause: "worker_failure", FailureStage: store.StageCoding,
				Steps: []store.StepAttempt{{ExecutionID: "e1", StageID: "implementation", Attempt: 1, Provider: "claude", Status: "failed", StartedAt: &started, DurationMS: 60_000, WaitMS: 300_000}}},
			{RunID: "r2", Sequence: 2, Status: store.StatusSucceeded, Stage: store.StageCompleted, StartedAt: finished, RetryCause: store.RetryCauseWorkerFailure, RetryStage: store.StageCoding, PRURL: taskPR,
				Steps: []store.StepAttempt{{ExecutionID: "e2", StageID: "implementation", Attempt: 2, Provider: "claude", Status: "succeeded", RetryCause: store.RetryCauseWorkerFailure}}},
		},
	}
	snap := &store.Snapshot{GeneratedAt: resolved, Tasks: store.TaskSummary{Counts: store.TaskCounts{Total: 1, Succeeded: 1}, History: []store.CycleOutcome{cycle}}}
	out := render(t, Input{Snapshot: snap})
	row := taskRow(t, taskBlocks(t, dashboardSection(t, out, "history"))["cycle-delivered"])
	requireAll(t, "history row", row, `<span aria-hidden="true">✓</span>succeeded</span></span>`, `>2h</span>`)
	if strings.Contains(row, "merged") || strings.Contains(row, "runs") {
		t.Errorf("the history row must keep only the chip: %s", row)
	}
	block := taskPage(t, out, "cycle-delivered")
	for _, want := range []string{
		"<th>Elapsed Ready wait</th>",
		"elapsed 2h · ", "worker time ", "host time 30s", "<td>20m0s</td><td>0s</td><td>1h0m0s</td>",
		"Ready wait is wall-clock time between Ready and merge or closure; CI and review may overlap it.",
		`<tr class="pr-merged"><td><a href="` + taskPR + `">`,
		"<td>confirmed merged</td>",
		"Retry causes: worker_failure at coding, worker_failure at implementation",
		"failure worker_failure at coding",
		"quota pause 5m0s",
		"<dt>Run 2</dt><dd><code>r2</code></dd>",
		`<span data-reason="merged">merged</span>`,
		"<td>PR #42</td>",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("task details missing %q", want)
		}
	}
	for _, wrong := range []string{"human review", "review wait"} {
		if strings.Contains(strings.ToLower(block), wrong) {
			t.Errorf("Ready wait must not be attributed to %q", wrong)
		}
	}

	cycle.PRs[0].Status, cycle.PRs[0].Inferred = store.PRMerged, true
	cycle.Status, cycle.Reason = store.TaskWaiting, ""
	cycle.Timing.ReadyWaitOpen = true
	inferred := newTask(cycle)
	if inferred.PRs[0].Merge != "merge inferred" || !inferred.Durations.ReadyOpen {
		t.Errorf("inferred merge = %+v", inferred.PRs[0])
	}
	cycle.PRs[0].Status = store.PRClosed
	if newTask(cycle).PRs[0].Merge != "closed without merge" {
		t.Errorf("closed PR misreported")
	}
	cycle.PRs[0].Status = ""
	if p := newTask(cycle).PRs[0]; p.Merge != "merge not confirmed" || p.Status != string(store.PRUnresolved) {
		t.Errorf("unresolved PR = %+v", p)
	}
}

func TestTaskRowsEscapeUntrustedText(t *testing.T) {
	evil := `<script>alert("t")</script>`
	cycle := store.CycleOutcome{
		CycleID: "cycle-" + evil, Kind: evil, PRURL: "javascript:alert(3)", Status: store.TaskStatus(evil),
		RunIDs: []string{evil},
		PRs:    []store.PRUsage{{Number: 1, URL: "javascript:alert(4)", Status: store.PRUnresolved}},
		Attempts: []store.RunAttempt{{RunID: evil, Branch: evil, PRURL: "javascript:alert(5)", FailureCause: evil,
			Steps: []store.StepAttempt{{ExecutionID: evil, StageID: evil, Provider: evil, Model: evil, RetryCause: evil, LogFile: "/logs/" + evil}}}},
	}
	snap := &store.Snapshot{GeneratedAt: t0, Tasks: store.TaskSummary{History: []store.CycleOutcome{cycle}, Waiting: []store.CycleOutcome{cycle}}}
	out := render(t, Input{Snapshot: snap})
	if strings.Contains(out, evil) || strings.Contains(out, `alert("t")`) {
		t.Fatalf("untrusted task text rendered unescaped")
	}
	if strings.Contains(out, `href="javascript:`) {
		t.Fatalf("unsafe task link rendered")
	}
	if n := strings.Count(out, "<script"); n != 2 {
		t.Fatalf("script elements = %d, want 2", n)
	}
}

func TestTaskSectionsShowEmptyStates(t *testing.T) {
	for name, snap := range map[string]*store.Snapshot{"no snapshot": nil, "bare snapshot": {GeneratedAt: t0}} {
		out := render(t, Input{Snapshot: snap})
		if strings.Contains(out, `<section id="tasks">`) || strings.Contains(out, "No open tasks") {
			t.Errorf("%s: a page without open tasks must leave the section out", name)
		}
		history := dashboardSection(t, out, "history")
		if !strings.Contains(history, "No finished tasks.") || !strings.Contains(history, "Latest 0 of 0 finished tasks") {
			t.Errorf("%s: history empty state missing", name)
		}
		if strings.Contains(out, `<div class="task"`) {
			t.Errorf("%s: empty snapshot renders task rows", name)
		}
	}
	p := buildPage(Input{Snapshot: &store.Snapshot{Tasks: store.TaskSummary{History: []store.CycleOutcome{{CycleID: "c"}}}}})
	if p.Tasks.Finished != 1 || p.Tasks.History[0].Status != string(store.TaskUnknown) || p.Tasks.History[0].Target != "(unknown)" {
		t.Errorf("bare cycle = %+v", p.Tasks)
	}
}
