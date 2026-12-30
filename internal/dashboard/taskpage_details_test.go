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
	_, after, ok := strings.Cut(page, `<div class="task-block" data-task-block="`+block+`">`)
	if !ok {
		t.Fatalf("no task block %s", block)
	}
	body, _, _ := strings.Cut(after, `<div class="task-block"`)
	return body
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

		summary := taskBlock(t, article, "summary")
		requireAll(t, mode+" summary", summary,
			backLink+`<span class="chip is-running"><span aria-hidden="true">●</span>running</span>`,
			`<a class="mono" href="https://github.com/o/r/issues/7" target="_blank" rel="noopener">#7</a>`,
			`<p class="task-facts"><a class="mono" href="`+slotPR+`" target="_blank" rel="noopener">PR #42 <span aria-hidden="true">↗</span></a> · issue workflow · started <time datetime="2026-12-18T09:00:00Z" title="2026-12-18 09:00:00 UTC" data-short>Dec 18, 2026, 09:00 UTC</time> · 24m so far</p>`)

		totals := taskBlock(t, article, "totals")
		requireAll(t, mode+" totals", totals,
			`data-total="steps" data-started="5" data-finished="4" data-active="1"><span class="label">Steps</span><span class="stat-value">5</span><span class="stat-sub">4 finished · 1 active · <span data-count="2">2 code passes</span> · 2 review rounds · 1 loop</span>`,
			`data-total="cost" data-state="complete"><span class="label">Cost (USD)</span><span class="stat-value complete" title="$2.0000">$2.00</span><span class="stat-sub">4 of 4 steps measured · <span data-pending>1 active pending</span>`,
			`data-total="tokens" data-state="unknown" data-output-state="unknown"><span class="label">Tokens</span><span class="stat-value unknown" title="0 of 4 steps measured">unknown</span><span class="stat-sub">in · <span class="unknown" title="0 of 4 steps measured">unknown</span> out · 0 of 4 steps measured · <span data-pending>1 active pending</span>`,
			`<span class="stat-value">24m <span class="cov">so far</span></span>`,
			`agents <span class="complete">17m</span> <span class="unknown" data-pending>+ active pending</span>`,
			`Code <span class="complete">13m</span></span> · <span data-time="review" data-state="complete">Review <span class="complete">4m</span> <span class="unknown" data-pending>+ active pending</span></span> · <span data-time="ready" data-state="complete">Ready wait <span class="complete">0s</span></span> · <span data-time="quota" data-state="complete">Quota pauses <span class="complete">0s</span></span></p>`)

		timelineBlock := taskBlock(t, article, "timeline")
		workflow := between(t, timelineBlock, `<details class="task-more" data-key="page-transitions:cycle-7">`, "\n</details>")
		requireAll(t, mode+" identifiers", workflow, "<summary>All transitions (7), review times and identifiers</summary>",
			`<dt>Cycle</dt><dd><code>cycle-7</code></dd><dt>Run</dt><dd><code>run-7</code></dd><dt>Branch</dt><dd><code>work/issue-7</code></dd><dt>Slot</dt><dd>1</dd>`)
		records := between(t, timelineBlock, `<details class="task-more" data-key="page-records:cycle-7">`, "\n</details>\n</div>")
		requireAll(t, mode+" records", records, `5 executions · logical steps <span class="unknown">unknown</span> · 1 change request · elapsed 24m so far · <span data-time="worker" data-state="complete">worker time <span class="complete">17m</span> <span class="unknown" data-pending>+ active pending</span></span> · host time 0s`)
		requireAll(t, mode+" review times", workflow,
			`<tr data-round-times="1"><td class="mono">1</td><td class="mono"><span title="`+slotHead+`">1111111</span></td><td class="mono"><time datetime="2026-12-18T09:12:00Z">2026-12-18 09:12:00 UTC</time></td><td class="mono"><time datetime="2026-12-18T09:15:00Z">2026-12-18 09:15:00 UTC</time></td></tr>`,
			`<td class="mono"><time datetime="2026-12-18T09:21:00Z">2026-12-18 09:21:00 UTC</time></td><td class="mono"><span class="cov">no verdict</span></td></tr>`)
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
			`<td class="mono num">3</td>`)

		reviews := taskBlock(t, article, "reviews")
		if n := strings.Count(reviews, `<li class="task-tile" data-review-round=`); n != 2 || !strings.Contains(reviews, "<h3>Review rounds · 2</h3>") {
			t.Fatalf("%s: review tiles = %d, want 2", mode, n)
		}
		first := between(t, reviews, `<li class="task-tile" data-review-round="1" data-outcome="changes_requested">`, "</li>")
		requireAll(t, mode+" round 1", first,
			`<strong class="mono" title="Round 1 of 3">Round 1</strong><span class="chip is-waiting"><span aria-hidden="true">↺</span>changes requested</span>`,
			`<p class="task-facts">claude / opus · head <span title="`+slotHead+`">1111111</span> · 3m · <span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span></p>`,
			`<p><span data-findings="3" data-files="2">3 findings (2 major, 1 minor) in 2 files</span> · <a href="`+reviewLink+`" target="_blank" rel="noopener">review <span aria-hidden="true">↗</span></a></p>`,
			`<p class="task-facts" data-fix><a href="`+fixLink+`" target="_blank" rel="noopener">fix 2222222 <span aria-hidden="true">↗</span></a> · 4m · <span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span></p>`)
		second := between(t, reviews, `<li class="task-tile" data-review-round="2" data-outcome="pending">`, "</li>")
		requireAll(t, mode+" round 2", second,
			`<span class="chip is-running"><span aria-hidden="true">●</span>in review</span>`,
			`codex / gpt-5 · head`, `>No verdict yet</span></p>`,
			` · 2 executions · <span class="is-failed">1 failed</span> · 1 running · 1m · cost <span class="partial" title="$0.5000">$0.50</span> <span class="cov">partial, 1/2 measured</span></p>`)
		if strings.Contains(second, "fix") || strings.Contains(second, "<a ") {
			t.Errorf("%s: a round without a fix or a review link names one: %s", mode, second)
		}

		timeline := taskBlock(t, article, "timeline")
		var order []string
		for _, m := range regexp.MustCompile(`<li class="task-tile" data-execution="([^"]+)" data-key="execution:cycle-7:[^"]+" data-result="([^"]+)"`).FindAllStringSubmatch(timeline, -1) {
			order = append(order, m[1]+"="+m[2])
		}
		want := "run-7/implementation/1=success,run-7/review/1=request_changes,run-7/fix/1=success,run-7/review/2=failed,run-7/review/3=running"
		if strings.Join(order, ",") != want {
			t.Errorf("%s: timeline = %s, want %s", mode, strings.Join(order, ","), want)
		}
		requireAll(t, mode+" timeline", timeline,
			`<strong>Code</strong> <span class="task-tile-note">attempt 1</span></span><span class="chip is-succeeded">`,
			`<strong>Review</strong> <span class="task-tile-note">round 1</span></span><span class="chip is-waiting"><span aria-hidden="true">↺</span>changes requested</span>`,
			`<strong>Review</strong> <span class="task-tile-note">round 2 · attempt 3</span></span><span class="chip is-running">`,
			`<span class="chip is-failed"><span aria-hidden="true">✕</span>failed</span>`,
			`<p class="task-facts">claude / opus · <time datetime="2026-12-18T09:01:00Z" title="2026-12-18 09:01:00 UTC" data-clock="2026-12-18T09:00:00Z">09:01 UTC</time> · 9m · <span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span></p>`,
			`data-execution="run-7/review/3" data-key="execution:cycle-7:run-7/review/3" data-result="running" data-active>`,
			`<code class="task-log-path" title="/logs/review.log" data-copy-source="/logs/review.log">/logs/review.log</code><button class="btn" type="button" data-copy>Copy path</button><span class="sr-only" role="status" data-copy-status></span>`)
		if n := strings.Count(timeline, "data-copy>"); n != 1 {
			t.Errorf("%s: copy buttons = %d, want one for the only log", mode, n)
		}
		if strings.Contains(timeline, `title="run-7">run 1<`) {
			t.Errorf("%s: a task with one run labels its tiles with the run", mode)
		}
	}
}

func TestTaskPageOfflineInspection(t *testing.T) {
	snap := groupedSnapshot(slotAt(24), []store.RunSummary{slotSecondReviewRun()})
	offline := render(t, Input{Repository: "o/r", Slots: 1, Snapshot: snap})
	article := taskPage(t, offline, "cycle-7")
	requireAll(t, "offline totals", taskBlock(t, article, "totals"),
		`data-started="5" data-finished="4" data-active="1"`, `4 finished · 1 active`)
	active := between(t, taskBlock(t, article, "timeline"), `data-result="running" data-active>`, "</li>")
	requireAll(t, "active execution", active,
		`codex / gpt-5 · <time`, `<span class="unknown" data-pending>duration pending</span> · <span class="unknown" data-pending>cost pending</span></p>`)
	tiles, _, _ := strings.Cut(taskBlock(t, article, "timeline"), `<details class="task-more"`)
	if n := strings.Count(tiles, "data-pending"); n != 2 {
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
		if !strings.Contains(section, ` title="`+logPath+`" data-copy-source="`+logPath+`">`+logPath+`</code>`) {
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
		`<p class="cov">No workflow transition recorded. Older runs may lack stage history.</p>`,
		`<h3>Review rounds · 0</h3>`, `<p class="cov">No review round recorded.</p>`,
		`<p class="cov">No execution recorded yet.</p>`,
		`data-total="steps" data-started="0" data-finished="0" data-active="0"`,
		`0 executions · 0 logical steps`, `no PR · `,
		`data-total="cost" data-state="unknown"><span class="label">Cost (USD)</span><span class="stat-value unknown">unknown</span><span class="stat-sub">0 of 0 steps measured</span>`,
		`agents <span class="unknown">unknown</span>`, `Code <span class="unknown">unknown</span>`, `Quota pauses <span class="unknown">unknown</span>`)
	if strings.Contains(article, "<svg") {
		t.Error("a task without recorded time draws a time bar")
	}
	if strings.Contains(article, "$0.0000") || strings.Contains(article, "data-pending") {
		t.Error("an unmeasured task must read unknown without pending labels")
	}

	r := cycleRun("r1", "cycle-u", 1, t0, store.StatusFailed)
	r.Steps[0].CostUSD = nil
	unknown := taskPage(t, render(t, Input{Repository: "o/r", Snapshot: groupedSnapshot(t0.Add(time.Hour), []store.RunSummary{r})}), "cycle-u")
	requireAll(t, "unmeasured cost", unknown,
		`<span class="stat-value unknown">unknown</span><span class="stat-sub">0 of 1 step measured</span>`,
		` · cost <span class="unknown">unknown</span> <span class="cov">0/1 measured</span></p>`)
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
	card := func(r store.ReviewRound, status store.TaskStatus, steps ...store.StepAttempt) reviewCardView {
		c := store.CycleOutcome{Status: status, ReviewRounds: []store.CycleReviewRound{{RunID: "r", ReviewRound: r}}, Attempts: []store.RunAttempt{{RunID: "r", Steps: steps}}}
		return newTaskPage(c).Reviews[0]
	}
	for outcome, want := range cases {
		v := card(store.ReviewRound{Round: 1, Outcome: outcome}, store.TaskRunning)
		if got := v.Label + "/" + v.Chip.Class + "/" + v.Chip.Glyph; got != want {
			t.Errorf("outcome %q = %s, want %s", outcome, got, want)
		}
		if _, known := reviewOutcomes[v.Outcome]; !known && v.Outcome != "unknown" {
			t.Errorf("outcome %q renders data-outcome %q", outcome, v.Outcome)
		}
		if outcome == store.ReviewRoundPending {
			continue
		}
		if closed := card(store.ReviewRound{Round: 1, Outcome: outcome}, store.TaskInterrupted); closed.Label != v.Label || closed.Chip != v.Chip {
			t.Errorf("outcome %q depends on whether its round is open", outcome)
		}
	}
	tokensOnly := store.StepAttempt{StageID: "review", Round: 2, Usage: store.Usage{InputTokens: store.Metric[int64]{Total: ptr(int64(9)), Measured: 1, Eligible: 1}}}
	v := card(store.ReviewRound{
		Round: 2, Model: "opus", HeadSHA: "abc", Severities: store.ReviewSeverities{Blocker: 1, Critical: 2, Suggestion: 3, Other: 4},
	}, store.TaskInterrupted, tokensOnly, store.StepAttempt{StageID: "review", Round: 2, DurationMS: 1000})
	var sev []string
	for _, s := range v.Severities {
		sev = append(sev, s.Key+"="+string(rune('0'+s.Count)))
	}
	if strings.Join(sev, ",") != "blocker=1,critical=2,suggestion=3,other=4" || v.Reviewer != "(unknown) / opus" || v.Head != "abc" {
		t.Errorf("review card = %+v", v)
	}
	if v.Review.Cost.Text != "unknown" || v.Review.Cost.State != "unknown" || v.Review.Cost.Coverage != "0/2 measured" {
		t.Errorf("round cost without a total = %+v", v.Review.Cost)
	}
	if d := v.Review.Duration; d.State != "partial" || d.Text != "1s" || d.Timed != 1 || d.Steps != 2 {
		t.Errorf("round duration with one timed execution = %+v", d)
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
		{store.StepAttempt{StageID: store.StageIDMergeWait, WorkerID: store.WorkerHost, Status: "merged"}, false, "Merge/merged/merged/succeeded/host"},
		{store.StepAttempt{StageID: store.StageIDMergeWait, WorkerID: store.WorkerHost, Status: "closed"}, false, "Merge/closed/closed/failed/host"},
		{store.StepAttempt{StageID: store.StageIDConflictRepair}, true, "Conflict repair/running/running/running/"},
		{store.StepAttempt{Role: "planner"}, false, "planner/unknown/unknown/unknown/"},
	}
	for _, c := range cases {
		v := newExecution(store.CycleOutcome{}, 1, store.RunAttempt{RunID: "r"}, c.step, c.active)
		if got := v.Stage + "/" + v.Result + "/" + v.Label + "/" + v.Chip.Class + "/" + v.Worker; got != c.want {
			t.Errorf("execution %+v = %s, want %s", c.step, got, c.want)
		}
	}
	host := newExecution(store.CycleOutcome{}, 1, store.RunAttempt{}, store.StepAttempt{WorkerID: store.WorkerHost, WaitMS: 1500}, false)
	if !host.Host || host.Wait != "2s" {
		t.Errorf("host execution = %+v", host)
	}
	timeline := newTimeline(store.CycleOutcome{Attempts: []store.RunAttempt{
		{RunID: "a", Steps: []store.StepAttempt{{ExecutionID: "a1"}}, Active: &store.StepAttempt{ExecutionID: "a2"}},
		{RunID: "b", Steps: []store.StepAttempt{{ExecutionID: "b1"}}},
	}})
	var ids []string
	for _, e := range timeline {
		ids = append(ids, e.ExecutionID+"@"+string(rune('0'+e.Run)))
	}
	if strings.Join(ids, ",") != "a1@1,a2@1,b1@2" || !timeline[1].Active || !timeline[0].ShowRun || timeline[0].Duration != "" {
		t.Errorf("timeline = %v", ids)
	}
}

func TestTaskPageLayoutAndThemeRules(t *testing.T) {
	css := pageAsset(t, "factory-panel.css") + pageAsset(t, "limits.css") + pageAsset(t, "dashboard.css")
	rules := []string{
		".task-page{display:flex;flex-direction:column;gap:var(--s-3);",
		".task-block{display:flex;flex-direction:column;gap:var(--s-3);min-width:0;border:1px solid var(--line);background:var(--band);padding:20px}",
		".task-block:nth-child(even){background:var(--bg)}",
		".task-page .rail{align-items:stretch;gap:3px;width:auto;min-width:420px;",
		".task-page .rail-stage{flex:1 1 0;align-items:baseline;border-top:4px solid currentColor;",
		".task-page :is(.stage-pending,.stage-skipped){border-top-color:var(--line)}",
		".task-metrics{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:var(--s-4) var(--s-8)}",
		".time-code,.time-review{fill:var(--info)}", ".time-review{fill-opacity:.6}", ".time-ready{fill:var(--line)}", ".time-gap{fill:var(--bg)}",
		".task-tile{display:flex;flex-direction:column;gap:6px;min-width:0;background:var(--tile);padding:var(--s-3) 14px;",
		".task-tile>p{overflow-wrap:anywhere}",
		".task-log-path{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;",
		".task-log-path[data-open]{white-space:normal;",
		"@media (max-width:700px){\n.task-block{padding:var(--s-4) 14px}",
	}
	requireAll(t, "embedded styles", css, rules...)
	for _, line := range strings.Split(css, "\n") {
		if strings.HasPrefix(line, ".task-") && strings.Contains(line, "var(--gutter)") {
			t.Errorf("the task page uses the gutter: %s", line)
		}
	}
	for _, removed := range []string{".review-card", ".timeline", ".task-totals", ".task-nav"} {
		if strings.Contains(css, removed) {
			t.Errorf("unused rule %s is still embedded", removed)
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
	if strings.Count(section, "<table") != len(regexp.MustCompile(`<div class="(?:table-wrap|scroll)"><table`).FindAllString(section, -1)) {
		t.Error("task page tables must scroll inside their block")
	}
	if strings.Contains(section, "<section") {
		t.Error("task page blocks must not nest sections inside the task view")
	}
}
