package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const (
	reviewLink = "https://github.com/o/r/pull/42#issuecomment-11"
	fixLink    = "https://github.com/o/r/pull/42/commits/" + slotNext
)

func reviewedRun() store.RunSummary {
	r := slotSecondReviewRun()
	verdict := slotAt(15)
	cost := 0.5
	r.ReviewRounds = []store.ReviewRound{
		{
			PRURL: slotPR, Round: 1, MaxRounds: 3, HeadSHA: slotHead, StartedAt: slotAt(12), UpdatedAt: slotAt(20),
			VerdictAt: &verdict, Outcome: store.ReviewRoundChangesRequested, Verdict: "request_changes",
			Provider: "claude", Model: "opus", Findings: 3, Severities: store.ReviewSeverities{Major: 2, Minor: 1}, Files: 2,
			FixSHA: slotNext, FixURL: fixLink, ReviewURL: reviewLink,
			Review: store.ReviewRoundExecutions{Executions: 1, Measured: 1, DurationMS: (3 * time.Minute).Milliseconds(), CostUSD: &cost},
			Fix:    store.ReviewRoundExecutions{Executions: 1, Measured: 1, DurationMS: (4 * time.Minute).Milliseconds(), CostUSD: &cost},
		},
		{
			PRURL: slotPR, Round: 2, MaxRounds: 3, HeadSHA: slotNext, StartedAt: slotAt(21), UpdatedAt: slotAt(23),
			Outcome: store.ReviewRoundPending, Provider: "codex", Model: "gpt-5", Files: 1,
			Review: store.ReviewRoundExecutions{Executions: 2, Running: 1, Failed: 1, Measured: 1, DurationMS: time.Minute.Milliseconds(), CostUSD: &cost},
		},
	}
	return r
}

func reviewedPages(t *testing.T, r store.RunSummary) map[string]string {
	t.Helper()
	return slotPages(t, 1, groupedSnapshot(slotAt(24), []store.RunSummary{r}))
}

func taskBlock(t *testing.T, page, block string) string {
	t.Helper()
	return between(t, page, `<div class="task-block" data-task-block="`+block+`">`, "\n</div>")
}

func requireAll(t *testing.T, where, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s lacks %q", where, w)
		}
	}
}

func TestTaskPageRendersTotalsLoopsReviewsAndTimeline(t *testing.T) {
	pages := reviewedPages(t, reviewedRun())
	if taskSection(t, pages["offline"]) != taskSection(t, pages["live"]) {
		t.Fatal("task page differs between live and offline views")
	}
	for mode, page := range pages {
		article := taskPage(t, page, "cycle-7")
		requireAll(t, mode+" rail", article,
			`<div class="rail-scroll" data-rail="page:cycle-7" data-focus="review">`,
			`Code <span class="rail-count">(2)</span>`, `Review <span class="rail-count">×2</span>`)

		totals := taskBlock(t, article, "totals")
		requireAll(t, mode+" totals", totals,
			`<div class="stats task-totals">`,
			`data-total="steps" data-started="5" data-finished="4" data-active="1"><span class="label">Steps started</span><span class="stat-value">5</span><span class="stat-sub">4 finished · 1 active at snapshot time</span>`,
			`<span class="label">Code passes</span><span class="stat-value">2</span><span class="stat-sub">1 workflow loop</span>`,
			`data-total="reviews" data-count="2"`, `data-change-requests="1">1 change request</span>`,
			`<span class="stat-sub">5 executions · 1 run</span>`,
			`data-total="cost" data-state="complete"><span class="label">Cost (USD)</span><span class="stat-value complete">$2.0000</span><span class="stat-sub">4/4 measured · <span data-pending>1 active pending</span>`,
			`data-total="input" data-state="unknown"><span class="label">Input tokens</span><span class="stat-value unknown">unknown</span><span class="stat-sub">0/4 measured`,
			`<span class="label">Worker time</span>`)
		if !strings.Contains(totals, `data-total="logical"><span class="label">Logical steps</span><span class="stat-value unknown">unknown</span>`) {
			t.Errorf("%s: steps without occurrence identity must read unknown logical steps: %s", mode, totals)
		}

		workflow := taskBlock(t, article, "workflow")
		if !regexp.MustCompile(`<div class="table-wrap"><table class="table transitions">`).MatchString(workflow) {
			t.Errorf("%s: transitions table is not scrollable inside its block", mode)
		}
		if n := strings.Count(workflow, `<tr class="transition"`); n != 7 {
			t.Errorf("%s: transitions = %d, want 7", mode, n)
		}
		loops := regexp.MustCompile(`<tr class="transition"[^>]* data-loop><td class="mono"><time datetime="([^"]+)"`).FindAllStringSubmatch(workflow, -1)
		if len(loops) != 1 || loops[0][1] != "2026-12-18T09:16:00Z" {
			t.Errorf("%s: loops = %v, want only the requested fix", mode, loops)
		}
		requireAll(t, mode+" workflow", workflow,
			`data-stage="fixing" data-stage-id="fix" data-loop><td class="mono"><time datetime="2026-12-18T09:16:00Z">2026-12-18 09:16:00 UTC</time></td><td>Fix <span class="chip is-waiting"><span aria-hidden="true">↻</span>loop</span></td>`,
			`data-stage="reviewing" data-stage-id="review"><td class="mono"><time datetime="2026-12-18T09:21:00Z">`,
			`<td class="mono num">3</td>`, `<code>run-7</code>`)

		reviews := taskBlock(t, article, "reviews")
		if n := strings.Count(reviews, `<article class="review-card"`); n != 2 {
			t.Fatalf("%s: review cards = %d, want 2", mode, n)
		}
		first := between(t, reviews, `<article class="review-card" data-review-round="1" data-outcome="changes_requested">`, "</article>")
		requireAll(t, mode+" round 1", first,
			`<span class="label">Round 1 of 3</span><span class="chip is-waiting"><span aria-hidden="true">↺</span>changes requested</span>`,
			`<dd class="mono">claude / opus</dd>`, `<code>111111111111</code>`,
			`request_changes <time datetime="2026-12-18T09:15:00Z">`,
			`data-findings="3" data-files="2">3 · 2 major · 1 minor in 2 files</dd>`,
			`<dt>Review runs</dt><dd>1 execution · 3m0s · <span class="complete">$0.5000</span> <span class="cov">1/1 measured</span></dd>`,
			`<dt>Fix runs</dt><dd>1 execution · 4m0s ·`,
			`<a href="`+reviewLink+`">review</a>`, `<a href="`+fixLink+`">fix 222222222222</a>`)
		second := between(t, reviews, `<article class="review-card" data-review-round="2" data-outcome="pending">`, "</article>")
		requireAll(t, mode+" round 2", second,
			`<span class="chip is-running"><span aria-hidden="true">●</span>in review</span>`,
			`<dd class="mono">codex / gpt-5</dd>`, `<span class="cov">none yet</span>`,
			`data-findings="0" data-files="1">0 in 1 file</dd>`,
			`2 executions · <span class="is-failed">1 failed</span> · 1 running`,
			`<dt>Fix runs</dt><dd><span class="cov">none</span></dd>`,
			`<span class="cov">no review link</span>`, `<span class="cov">no fix link</span>`)

		timeline := taskBlock(t, article, "timeline")
		var order []string
		for _, m := range regexp.MustCompile(`<li class="timeline-entry[^"]*" data-execution="([^"]+)" data-result="([^"]+)"`).FindAllStringSubmatch(timeline, -1) {
			order = append(order, m[1]+"="+m[2])
		}
		want := "run-7/implementation/1=success,run-7/review/1=request_changes,run-7/fix/1=success,run-7/review/2=failed,run-7/review/3=running"
		if strings.Join(order, ",") != want {
			t.Errorf("%s: timeline = %s, want %s", mode, strings.Join(order, ","), want)
		}
		requireAll(t, mode+" timeline", timeline,
			`<strong>Review</strong> <span class="cov">attempt 1</span> <span class="cov">round 1</span> <span class="chip is-waiting"><span aria-hidden="true">↺</span>changes requested</span>`,
			`<strong>Review</strong> <span class="cov">attempt 2</span> <span class="cov">round 2</span> <span class="chip is-failed"><span aria-hidden="true">✕</span>failed</span>`,
			`<dt>Worker</dt><dd class="mono">claude / opus</dd><dt>Started</dt><dd><time datetime="2026-12-18T09:01:00Z">`,
			`<dt>Duration</dt><dd class="mono">9m0s</dd><dt>Cost (USD)</dt><dd class="mono"><span class="complete">$0.5000</span> <span class="cov">1/1 measured</span></dd>`,
			`<li class="timeline-entry is-active" data-execution="run-7/review/3" data-result="running" data-active>`,
			`<dt>Log file</dt><dd><code>/logs/review.log</code></dd>`,
			`<span class="cov">no local log</span>`)
	}
}

func TestTaskPageOfflineInspection(t *testing.T) {
	snap := groupedSnapshot(slotAt(24), []store.RunSummary{slotSecondReviewRun()})
	offline := render(t, Input{Repository: "o/r", Slots: 1, Snapshot: snap})
	article := taskPage(t, offline, "cycle-7")
	requireAll(t, "offline totals", taskBlock(t, article, "totals"),
		`data-started="5" data-finished="4" data-active="1"`, `4 finished · 1 active at snapshot time`)
	active := between(t, taskBlock(t, article, "timeline"), `<li class="timeline-entry is-active"`, "</li>")
	requireAll(t, "active execution", active,
		`<dt>Duration</dt><dd class="mono"><span class="unknown" data-pending>pending</span></dd>`,
		`<span class="unknown" data-pending>pending</span> <span class="cov">measured when the step finishes</span>`,
		`<dd class="mono">codex / gpt-5</dd>`)
	if n := strings.Count(taskBlock(t, article, "timeline"), "data-pending"); n != 2 {
		t.Errorf("pending labels in the timeline = %d, want 2 for the only active step", n)
	}
	if strings.Contains(article, "data-since") {
		t.Error("the task page must show frozen times without a countdown")
	}
	for _, bad := range []string{"fetch(", "XMLHttpRequest", "setInterval", "<link rel=\"stylesheet\"", "<script src"} {
		if strings.Contains(offline, bad) {
			t.Errorf("offline report contains %q", bad)
		}
	}
	script := pageAsset(t, "task.js")
	if strings.Count(pageAsset(t, "pages.js"), `revealRails(document.getElementById("task-view"));`) != 2 {
		t.Error("task navigation must reveal the rail on load and on fragment changes")
	}
	if !strings.Contains(between(t, offline, "</head>", "</body>"), script) {
		t.Error("offline report lacks the task navigation script")
	}
}

func TestTaskPageExcludesPrivateText(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "issue-7-review.log")
	const transcript = "TRANSCRIPT-CONTENT-5d21"
	if err := os.WriteFile(logPath, []byte(transcript+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const (
		summary  = "PRIVATE-SUMMARY-77aa"
		progress = "PRIVATE-PROGRESS-19be"
		session  = "PRIVATE-SESSION-c3f0"
	)
	r := reviewedRun()
	r.Summary, r.ProgressNote = summary, progress
	r.Steps[1].Summary, r.Steps[1].LogFile = summary, logPath
	r.Steps[1].ACP = &store.ACPAttempt{SessionID: session, PromptBytes: 64}
	r.ActiveStep.Summary = summary
	for mode, page := range reviewedPages(t, r) {
		section := taskSection(t, page)
		for _, secret := range []string{transcript, summary, progress, session} {
			if strings.Contains(section, secret) {
				t.Errorf("%s: task page leaks %s", mode, secret)
			}
		}
		if !strings.Contains(section, `<dt>Log file</dt><dd><code>`+logPath+`</code></dd>`) {
			t.Errorf("%s: task page does not reference the log path", mode)
		}
	}
}

func TestTaskPageEscapesReviewAndExecutionText(t *testing.T) {
	evil := `<script>alert("x")</script>`
	r := reviewedRun()
	r.ReviewRounds[0].ReviewURL, r.ReviewRounds[0].FixURL = "javascript:alert(1)", "javascript:alert(2)"
	r.ReviewRounds[0].Provider, r.ReviewRounds[0].Verdict = "claude"+evil, evil
	r.Steps[0].LogFile, r.Steps[0].RetryCause = "/logs/"+evil+".log", evil
	r.StageTransitions[0].Reason = evil
	for mode, page := range reviewedPages(t, r) {
		section := taskSection(t, page)
		if strings.Contains(section, evil) || strings.Contains(section, `alert("x")`) {
			t.Fatalf("%s: untrusted text rendered unescaped", mode)
		}
		if strings.Contains(section, `href="javascript:`) {
			t.Errorf("%s: unsafe review link rendered", mode)
		}
		if !strings.Contains(section, "&lt;script&gt;") {
			t.Errorf("%s: escaped text missing", mode)
		}
	}
}

func TestTaskPageEmptyAndUnknownStates(t *testing.T) {
	legacy := finishedRun(1)
	page := render(t, Input{Repository: "o/r", Snapshot: groupedSnapshot(t0, []store.RunSummary{legacy})})
	cycle := issueCycle(t, groupedSnapshot(t0, []store.RunSummary{legacy}), 1001)
	article := taskPage(t, page, cycle)
	requireAll(t, "legacy task page", article,
		`<p class="empty">No workflow transition recorded. Older runs may lack stage history.</p>`,
		`<p class="empty">No review round recorded.</p>`,
		`<p class="empty">No execution recorded yet.</p>`,
		`data-total="steps" data-started="0" data-finished="0" data-active="0"`,
		`data-total="logical" data-count="0"`,
		`data-total="cost" data-state="unknown"><span class="label">Cost (USD)</span><span class="stat-value unknown">unknown</span><span class="stat-sub">0/0 measured</span>`)
	if strings.Contains(article, "$0.0000") || strings.Contains(article, "data-pending") {
		t.Error("an unmeasured task must read unknown without pending labels")
	}

	r := cycleRun("r1", "cycle-u", 1, t0, store.StatusFailed)
	r.Steps[0].CostUSD = nil
	unknown := taskPage(t, render(t, Input{Repository: "o/r", Snapshot: groupedSnapshot(t0.Add(time.Hour), []store.RunSummary{r})}), "cycle-u")
	requireAll(t, "unmeasured cost", unknown,
		`<span class="stat-value unknown">unknown</span><span class="stat-sub">0/1 measured</span>`,
		`<dt>Cost (USD)</dt><dd class="mono"><span class="unknown">unknown</span> <span class="cov">0/1 measured</span></dd>`)
}

func transitionLabels(views []transitionView) string {
	var labels []string
	for _, v := range views {
		label := v.Label + "/" + v.Outcome
		if v.Loop {
			label += "↻"
		}
		labels = append(labels, label)
	}
	return strings.Join(labels, ",")
}

func TestNewTransitionsMarksLoops(t *testing.T) {
	move := func(stage store.Stage, id, reason string, attempt int) store.CycleTransition {
		return store.CycleTransition{RunID: "r", StageTransition: store.StageTransition{Stage: stage, StageID: id, Reason: reason, Attempt: attempt}}
	}
	got, loops := newTransitions([]store.CycleTransition{
		move(store.StagePreparingWorktree, "", "", 0),
		move(store.StageCoding, "implementation", "", 1),
		move(store.StageReviewing, "review", "", 1),
		move(store.StageReviewing, "review", "", 2),
		move(store.StageFixing, "fix", "", 1),
		move(store.StageReviewing, "review", "", 1),
		move(store.StageWaitingMerge, store.StageIDMergeWait, store.ReasonReady, 1),
		move(store.StageFixing, "", store.RetryCauseConflict, 0),
		move(store.StageFixing, store.StageIDConflictRepair, "", 1),
		move(store.StageWaitingMerge, store.StageIDMergeWait, store.ReasonReady, 2),
		move(store.StageCoding, "implementation", "", 2),
		move("mystery", "", "", 0),
		move(store.StageFailed, "", "", 0),
		move("", "", "", 0),
	})
	want := "Prepare/unknown,Code/unknown,Review/unknown,Review/unknown,Fix/unknown↻,Review/unknown,Merge/unknown,Conflict repair/unknown↻,Conflict repair/unknown,Merge/unknown,Code/unknown↻,mystery/unknown,Failed/unknown,unknown/unknown"
	if labels := transitionLabels(got); labels != want || loops != 3 {
		t.Errorf("transitions = %s (%d loops), want %s (3 loops)", labels, loops, want)
	}
	archive, archiveLoops := newTransitions([]store.CycleTransition{
		move(store.StageArchiving, "archive", "", 1),
		move(store.StagePublishingPR, "", "", 0),
		move(store.StageReviewing, "review", "", 1),
		move(store.StagePublishingPR, "", "", 0),
		move(store.StageWaitingMerge, store.StageIDMergeWait, store.ReasonReady, 1),
		move(store.StageArchiving, store.StageIDConflictRepair, "", 1),
		move(store.StageWaitingMerge, store.StageIDMergeWait, store.ReasonReady, 2),
	})
	wantArchive := "Archive/unknown,PR/unknown,Review/unknown,PR/unknown↻,Merge/unknown,Conflict repair/unknown↻,Merge/unknown"
	if labels := transitionLabels(archive); labels != wantArchive || archiveLoops != 2 {
		t.Errorf("archive transitions = %s (%d loops), want %s (2 loops)", labels, archiveLoops, wantArchive)
	}
	fixFirst, fixLoops := newTransitions([]store.CycleTransition{move(store.StageFixing, "fix", "", 1), move(store.StageFixing, "fix", "", 2)})
	if labels := transitionLabels(fixFirst); labels != "Fix/unknown↻,Fix/unknown" || fixLoops != 1 {
		t.Errorf("fix transitions = %s (%d loops), want one loop for a repeated fix", labels, fixLoops)
	}
	if out, n := newTransitions(nil); out != nil || n != 0 {
		t.Errorf("empty transitions = %v, %d", out, n)
	}
}

func TestNewReviewCardOutcomes(t *testing.T) {
	cases := map[string]string{
		store.ReviewRoundApproved:         "approved/succeeded/✓",
		store.ReviewRoundChangesRequested: "changes requested/waiting/↺",
		store.ReviewRoundFailed:           "review failed/failed/✕",
		store.ReviewRoundStopped:          "stopped/interrupted/■",
		store.ReviewRoundPending:          "in review/running/●",
		"":                                "unknown/unknown/?",
		"bogus":                           "unknown/unknown/?",
	}
	for outcome, want := range cases {
		v := newReviewCard(store.CycleReviewRound{ReviewRound: store.ReviewRound{Round: 1, Outcome: outcome}})
		if got := v.Label + "/" + v.Chip.Class + "/" + v.Chip.Glyph; got != want {
			t.Errorf("outcome %q = %s, want %s", outcome, got, want)
		}
		if _, known := reviewOutcomes[v.Outcome]; !known && v.Outcome != "unknown" {
			t.Errorf("outcome %q renders data-outcome %q", outcome, v.Outcome)
		}
	}
	v := newReviewCard(store.CycleReviewRound{ReviewRound: store.ReviewRound{
		Round: 2, Model: "opus", HeadSHA: "abc", Severities: store.ReviewSeverities{Blocker: 1, Critical: 2, Suggestion: 3, Other: 4},
		Review: store.ReviewRoundExecutions{Executions: 2, Measured: 1},
	}})
	var sev []string
	for _, s := range v.Severities {
		sev = append(sev, s.Key+"="+string(rune('0'+s.Count)))
	}
	if strings.Join(sev, ",") != "blocker=1,critical=2,suggestion=3,other=4" || v.Reviewer != "(unknown) / opus" || v.Head != "abc" {
		t.Errorf("review card = %+v", v)
	}
	if v.Review.Cost.Text != "unknown" || v.Review.Cost.State != "partial" || v.Review.Cost.Coverage != "1/2 measured" {
		t.Errorf("round cost without a total = %+v", v.Review.Cost)
	}
}

func TestNewExecutionResults(t *testing.T) {
	cases := []struct {
		step   store.StepAttempt
		active bool
		want   string
	}{
		{store.StepAttempt{StageID: "implementation", Status: "success", Provider: "claude"}, false, "Code/success/succeeded/succeeded/claude"},
		{store.StepAttempt{StageID: "review", Status: "approve", Provider: "codex", Model: "gpt-5"}, false, "Review/approve/approved/succeeded/codex / gpt-5"},
		{store.StepAttempt{StageID: "review", Status: store.StepStatusChangesRequested}, false, "Review/request_changes/changes requested/waiting/"},
		{store.StepAttempt{StageID: "fix", Status: store.StepStatusError}, false, "Fix/error/error/failed/"},
		{store.StepAttempt{StageID: "fix", Status: store.StepStatusQuota}, false, "Fix/quota/quota pause/waiting/"},
		{store.StepAttempt{StageID: "fix", Status: store.StepStatusCanceled}, false, "Fix/canceled/canceled/interrupted/"},
		{store.StepAttempt{StageID: store.StageIDMergeWait, WorkerID: store.WorkerHost, Status: "repair"}, false, "Merge/repair/repair/unknown/host"},
		{store.StepAttempt{StageID: store.StageIDConflictRepair}, true, "Conflict repair/running/running/running/"},
		{store.StepAttempt{Role: "planner"}, false, "planner/unknown/unknown/unknown/"},
	}
	for _, c := range cases {
		v := newExecution(1, store.RunAttempt{RunID: "r"}, c.step, c.active)
		if got := v.Stage + "/" + v.Result + "/" + v.Label + "/" + v.Chip.Class + "/" + v.Worker; got != c.want {
			t.Errorf("execution %+v = %s, want %s", c.step, got, c.want)
		}
	}
	host := newExecution(1, store.RunAttempt{}, store.StepAttempt{WorkerID: store.WorkerHost, WaitMS: 1500}, false)
	if !host.Host || host.Wait != "2s" {
		t.Errorf("host execution = %+v", host)
	}
	timeline := newTimeline([]store.RunAttempt{
		{RunID: "a", Steps: []store.StepAttempt{{ExecutionID: "a1"}}, Active: &store.StepAttempt{ExecutionID: "a2"}},
		{RunID: "b", Steps: []store.StepAttempt{{ExecutionID: "b1"}}},
	})
	var ids []string
	for _, e := range timeline {
		ids = append(ids, e.ExecutionID+"@"+string(rune('0'+e.Run)))
	}
	if strings.Join(ids, ",") != "a1@1,a2@1,b1@2" || !timeline[1].Active {
		t.Errorf("timeline = %v", ids)
	}
}

func TestTaskPageLayoutAndThemeRules(t *testing.T) {
	css := pageAsset(t, "factory-panel.css")
	rules := []string{
		".task-page .task-block{display:flex;flex-direction:column;",
		".task-totals{grid-template-columns:repeat(auto-fit,minmax(160px,1fr))}",
		".review-cards{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));",
		".review-card{border:1px solid var(--line);background:var(--surface-2);",
		`.review-card[data-outcome="changes_requested"]{border-color:var(--warn)}`,
		`.review-card[data-outcome="failed"]{border-color:var(--bad)}`,
		".timeline{list-style:none;", ".timeline-entry.is-active::before{background:var(--info)}",
		".timeline-head{display:flex;flex-wrap:wrap;",
		"@media (max-width:700px){.task-totals,.review-cards{grid-template-columns:minmax(0,1fr)}}",
		".task-page dd{margin:0;min-width:0;overflow-wrap:anywhere}",
	}
	for _, rule := range rules {
		if !strings.Contains(css, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
	_, dark := tokenBlock(t, css, darkTokens)
	_, light := tokenBlock(t, css, lightTokens)
	_, system := tokenBlock(t, css, systemLight)
	for _, rule := range rules {
		for _, m := range regexp.MustCompile(`var\((--[a-z0-9-]+)\)`).FindAllStringSubmatch(rule, -1) {
			if strings.HasPrefix(m[1], "--s-") {
				continue
			}
			if dark[m[1]] == "" || light[m[1]] == "" || system[m[1]] == "" {
				t.Errorf("task page token %s is missing from a theme", m[1])
			}
		}
	}
	page := reviewedPages(t, reviewedRun())["offline"]
	section := taskSection(t, page)
	for _, m := range regexp.MustCompile(`class="chip is-([a-z_]+)"`).FindAllStringSubmatch(section, -1) {
		if !regexp.MustCompile(`(^|[,}\n])\.is-` + m[1] + `[,{]`).MatchString(css) {
			t.Errorf("chip class is-%s has no theme colour", m[1])
		}
	}
	if regexp.MustCompile(`(?i)\sstyle\s*=`).MatchString(section) {
		t.Error("task page uses inline styles")
	}
	if strings.Count(section, "<table") != len(regexp.MustCompile(`<div class="table-wrap"><table`).FindAllString(section, -1)) {
		t.Error("task page tables must scroll inside their block")
	}
	if strings.Contains(section, "<section") {
		t.Error("task page blocks must not nest sections inside the task view")
	}
}
