package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const mergedLog = "/home/user/.local/state/dumb-factory/repositories/example/logs/20261228-034046-767588084-issue-520-implementation.log"

func mergedRuns() []store.RunSummary {
	first := cycleRun("run-520-a", "cycle-520", 1, slotAt(-10), store.StatusInterrupted)
	first.Steps[0].Status, first.Steps[0].RetryCause = "quota", "quota"
	r := slotCodingRun()
	r.RunID, r.CycleID, r.RunSequence, r.ActiveStep = "run-520-b", "cycle-520", 2, nil
	r.PRURL, r.Branch = slotPR, "work/issue-7"
	code := slotStep("implementation", 1, 0, 1, 22, "success")
	code.DurationMS, code.WaitMS, code.LogFile, code.CostUSD = 1280000, 120000, mergedLog, ptr(5.4512)
	code.InputTokens, code.OutputTokens = ptr(int64(11600000)), ptr(int64(65000))
	review := slotStep("review", 1, 1, 23, 24, "approve")
	review.DurationMS, review.CostUSD, review.LogFile = 39000, ptr(0.33), "/logs/review.log"
	wait := slotStep(store.StageIDMergeWait, 1, 0, 25, 336, "merged")
	wait.DurationMS, wait.CostUSD, wait.Provider, wait.Model = 18644000, nil, "", ""
	r.Steps = []store.Step{code, review, wait}
	r.StageTransitions = append(r.StageTransitions,
		slotMove(store.StagePublishingPR, "", 22), slotMove(store.StageReviewing, "review", 23), slotMove(store.StageWaitingMerge, store.StageIDMergeWait, 25))
	r.DeliveryMilestones = []store.DeliveryMilestone{
		slotMark(store.MilestonePublished, 22, slotHead), slotMark(store.MilestoneApproved, 24, slotHead),
		slotMark(store.MilestoneReady, 25, slotHead), slotMark(store.MilestoneMerged, 336, slotHead),
	}
	r.CIObservations = []store.CIObservation{{Time: slotAt(24), PRURL: slotPR, HeadSHA: slotHead, Conclusion: "passed"}}
	cost := 0.33
	r.ReviewRounds = []store.ReviewRound{{
		PRURL: slotPR, Round: 1, HeadSHA: slotHead, StartedAt: slotAt(23), UpdatedAt: slotAt(24), Outcome: store.ReviewRoundApproved, Verdict: "approve",
		Provider: "claude", Model: "sonnet", Findings: 2, Severities: store.ReviewSeverities{Suggestion: 2}, Files: 2, ReviewURL: reviewLink,
		Review: store.ReviewRoundExecutions{Executions: 1, Measured: 1, DurationMS: 39000, CostUSD: &cost},
	}}
	finished := slotAt(336)
	r.Delivery = &store.DeliveryEvidence{Kind: store.DeliveryMerged, At: finished, PRURL: slotPR}
	r.Status, r.Stage, r.FinishedAt, r.UpdatedAt = store.StatusSucceeded, store.StageCompleted, &finished, finished
	return []store.RunSummary{first, r}
}

func partTexts(v timeSpentView) string {
	var out []string
	for _, p := range v.Parts {
		text := p.Label + " " + p.Text + "/" + p.State
		if p.Pending {
			text += "+"
		}
		out = append(out, text)
	}
	return strings.Join(out, ", ")
}

func segmentKeys(v timeSpentView) string {
	var out []string
	for _, s := range v.Segments {
		out = append(out, s.Key)
	}
	return strings.Join(out, ",")
}

func TestTimeSpentGroupsStepsAndWaits(t *testing.T) {
	at, end := slotAt(0), slotAt(1)
	step := func(stage, worker string, ms, wait int64) store.StepAttempt {
		return store.StepAttempt{StageID: stage, WorkerID: worker, DurationMS: ms, WaitMS: wait, StartedAt: &at, FinishedAt: &end}
	}
	untimed := store.StepAttempt{StageID: "implementation", WorkerID: "coder"}
	ready := store.StageRail{Workflow: store.KindIssue, Stages: []store.RailStage{{Key: store.RailReady, State: store.RailDone}}}
	cycle := func(rail store.StageRail, quota, readyWait int64, active *store.StepAttempt, steps ...store.StepAttempt) store.CycleOutcome {
		return store.CycleOutcome{
			Rail: rail, Attempts: []store.RunAttempt{{Steps: steps, Active: active}},
			Timing: store.TaskTiming{Durations: store.Durations{QuotaWaitMS: quota, ReadyWaitMS: readyWait}},
		}
	}
	active := step("review", "reviewer", 0, 60000)
	archive := store.StageRail{Workflow: store.KindArchive, Stages: []store.RailStage{{Key: store.RailMerge, State: store.RailPending}}}
	lost := store.StageRail{Workflow: store.KindIssue, Stages: []store.RailStage{{Key: store.RailReady, State: store.RailUnknown}}}
	issueStages := func(code, review, merge store.RailState, active store.RailStageKey) store.StageRail {
		stages := []store.RailStage{{Key: store.RailCode, State: code}}
		if review != "" {
			stages = append(stages, store.RailStage{Key: store.RailReview, State: review})
		}
		stages = append(stages, store.RailStage{Key: store.RailReady, State: store.RailDone}, store.RailStage{Key: store.RailMerge, State: merge})
		return store.StageRail{Workflow: store.KindIssue, Active: active, Stages: stages}
	}
	recovered := issueStages(store.RailUnknown, "", store.RailDone, "")
	lostReview := issueStages(store.RailDone, store.RailUnknown, store.RailDone, "")
	beforeReview := issueStages(store.RailDone, store.RailPending, store.RailPending, "")
	enteringReview := issueStages(store.RailDone, store.RailActive, store.RailPending, store.RailReview)
	for name, c := range map[string]struct {
		in       store.CycleOutcome
		parts    string
		agents   string
		segments string
	}{
		"fixes and conflict repairs are code, a pause is counted once": {
			cycle(ready, 300000, 3600000, nil, step("implementation", "coder", 60000, 300000), step("fix", "coder", 30000, 0),
				step(store.StageIDConflictRepair, "coder", 10000, 0), step("review", "reviewer", 39000, 0), step(store.StageIDMergeWait, store.WorkerHost, 3600000, 0)),
			"Code 1m 40s/complete, Review 39s/complete, Ready wait 1h/complete, Quota pauses 5m/complete", "2m/complete", "code,review,ready,quota",
		},
		"an active step is pending and its pause has already ended": {
			cycle(ready, 0, 0, &active, step("implementation", "coder", 60000, 0)),
			"Code 1m/complete, Review /pending+, Ready wait 0s/complete, Quota pauses 1m/complete", "1m/complete+", "code,quota",
		},
		"archive": {
			cycle(archive, 0, 0, nil, step("archive", "coder", 60000, 0)),
			"Archive 1m/complete, Review 0s/complete, Ready wait 0s/complete, Quota pauses 0s/complete", "1m/complete", "code",
		},
		"untimed steps and lost Ready evidence stay unknown": {
			cycle(lost, 0, 0, nil, untimed),
			"Code unknown/unknown, Review 0s/complete, Ready wait unknown/unknown, Quota pauses 0s/complete", "unknown/unknown", "",
		},
		"a recovered task with only a merge wait": {
			cycle(recovered, 0, 3600000, nil, step(store.StageIDMergeWait, store.WorkerHost, 3600000, 0)),
			"Code unknown/unknown, Review unknown/unknown, Ready wait 1h/complete, Quota pauses unknown/unknown", "unknown/unknown", "ready",
		},
		"a recovered task repaired by an agent": {
			cycle(recovered, 0, 0, nil, step(store.StageIDConflictRepair, "coder", 10000, 60000)),
			"Code 10s/partial, Review unknown/unknown, Ready wait 0s/complete, Quota pauses unknown/unknown", "10s/partial", "code",
		},
		"a lost review leaves the known pause partial": {
			cycle(lostReview, 60000, 0, nil, step("implementation", "coder", 10000, 60000)),
			"Code 10s/complete, Review unknown/unknown, Ready wait 0s/complete, Quota pauses 1m/partial", "10s/partial", "code,quota",
		},
		"a review that has not started is a known zero": {
			cycle(beforeReview, 0, 0, nil, step("implementation", "coder", 10000, 0)),
			"Code 10s/complete, Review 0s/complete, Ready wait 0s/complete, Quota pauses 0s/complete", "10s/complete", "code",
		},
		"a review stage without an execution yet is pending": {
			cycle(enteringReview, 0, 0, nil, step("implementation", "coder", 10000, 0)),
			"Code 10s/complete, Review /pending+, Ready wait 0s/complete, Quota pauses 0s/complete", "10s/complete+", "code",
		},
		"some steps are untimed": {
			cycle(ready, 0, 0, nil, untimed, step("implementation", "coder", 60000, 0)),
			"Code 1m/partial, Review 0s/complete, Ready wait 0s/complete, Quota pauses 0s/complete", "1m/partial", "code",
		},
		"nothing recorded": {
			store.CycleOutcome{}, "Code unknown/unknown, Review unknown/unknown, Ready wait unknown/unknown, Quota pauses unknown/unknown", "unknown/unknown", "",
		},
		"a role names an old step and an unrecognised one stays separate": {
			cycle(ready, 0, 0, nil, store.StepAttempt{Role: string(store.StageCoding), DurationMS: 60000}, step("planning", "planner", 5000, 0)),
			"Code 1m/complete, Review 0s/complete, Other steps 5s/complete, Ready wait 0s/complete, Quota pauses 0s/complete", "1m/complete", "code,other",
		},
	} {
		v := newTimeSpent(c.in)
		agents := v.Agents.Text + "/" + v.Agents.State
		if v.Agents.Pending {
			agents += "+"
		}
		if got := partTexts(v); got != c.parts || agents != c.agents || segmentKeys(v) != c.segments {
			t.Errorf("%s:\n got %s | %s | %s\nwant %s | %s | %s", name, got, agents, segmentKeys(v), c.parts, c.agents, c.segments)
		}
	}
}

func TestTimeSpentMatchesTheReducedCycle(t *testing.T) {
	snap := groupedSnapshot(slotAt(400), mergedRuns())
	c, ok := snap.Tasks.Cycle("cycle-520")
	if !ok {
		t.Fatal("no merged cycle")
	}
	v := newTimeSpent(c)
	want := "Code 22m 20s/complete, Review 39s/complete, Ready wait 5h 11m/complete, Quota pauses 2m/complete"
	if got := partTexts(v); got != want || v.Agents.Text != briefDuration(c.Timing.WorkerMS) {
		t.Errorf("time spent = %s, agents %s, want %s", got, v.Agents.Text, want)
	}
	end := 0.0
	for _, s := range v.Segments {
		x, errX := strconv.ParseFloat(s.X, 64)
		width, errWidth := strconv.ParseFloat(s.Width, 64)
		if errX != nil || errWidth != nil || x < end-0.01 || x > end+0.01 || width < 1 {
			t.Errorf("segment %+v does not follow %f", s, end)
		}
		end = x + width
	}
	if end < 99.9 || end > 100.1 {
		t.Errorf("segments end at %f%%", end)
	}
}

func TestTaskDurations(t *testing.T) {
	for ms, want := range map[int64][2]string{
		-5: {"0s", "0s"}, 0: {"0s", "0s"}, 250: {"250ms", "250ms"}, 400: {"400ms", "400ms"}, 1499: {"1s", "1s"}, 39000: {"39s", "39s"}, 59600: {"1m", "1m"}, 61000: {"1m 1s", "1m"}, 1280000: {"21m 20s", "21m"},
		3605000: {"1h 5s", "1h"}, 18644000: {"5h 10m 44s", "5h 11m"}, 90000000: {"25h", "25h"},
	} {
		if got := [2]string{spacedDuration(ms), briefDuration(ms)}; got != want {
			t.Errorf("durations of %d = %v, want %v", ms, got, want)
		}
	}
}

func TestMergedTaskPage(t *testing.T) {
	for mode, page := range slotPages(t, 1, groupedSnapshot(slotAt(400), mergedRuns())) {
		article := taskPage(t, page, "cycle-520")
		requireAll(t, mode+" summary", taskBlock(t, article, "summary"),
			`<span class="chip is-succeeded">`, `</a> · <span data-reason="merged">merged</span> · issue workflow · started `, ` · 5h 46m</p>`,
			`<p class="cov rail-ci" data-ci="passed">CI passed on the current head</p>`)
		totals := taskBlock(t, article, "totals")
		requireAll(t, mode+" totals", totals,
			`title="$5.8812">$5.88</span><span class="stat-sub">3 of 3 steps measured</span>`,
			`title="11,600,000, 1 of 3 steps measured">11.6M</span><span class="stat-sub partial">in · <span class="partial" title="65,000, 1 of 3 steps measured">65K</span> out · partial, 1 of 3 steps measured</span>`,
			`<svg class="time-bar" aria-hidden="true"><rect class="time-code" x="0.000%"`, `<span data-time="ready"`)
		requireAll(t, mode+" review", taskBlock(t, article, "reviews"), `>2 suggestions in 2 files</span>`)
		timeline := taskBlock(t, article, "timeline")
		requireAll(t, mode+" timeline", timeline,
			`<p class="task-facts">host · <time datetime="2026-12-18T09:25:00Z" title="2026-12-18 09:25:00 UTC" data-clock="2026-12-18T08:45:00Z">09:25 UTC</time> · waited 5h 10m 44s for merge · no provider cost</p>`,
			`<span title="run-520-a">run 1</span>`, `<span title="run-520-b">run 2</span>`, ` · quota pause 2m</p>`, `<p class="retry">Retry cause: quota</p>`,
			`title="`+mergedLog+`" data-copy-source="`+mergedLog+`">`+mergedLog+`</code>`,
			`<dt>Run 1</dt><dd><code>run-520-a</code></dd><dt>Run 2</dt><dd><code>run-520-b</code></dd>`)
	}
}

func TestTaskPageKeepsEveryFactOfTheHistoryDetail(t *testing.T) {
	for mode, page := range slotPages(t, 1, groupedSnapshot(slotAt(400), mergedRuns())) {
		records := between(t, taskPage(t, page, "cycle-520"), `<details class="task-more" data-key="page-records:cycle-520">`, "\n</details>\n</div>")
		requireAll(t, mode+" records", records,
			"updated <time ", "1 succeeded", "0 failed", "0 escalated", "1 interrupted", "0 running", "4 executions", " logical step",
			"elapsed 5h 46m · ", `worker time <span class="complete">22m 59s</span></span> · host time 5h 10m 44s`,
			`<p class="retry">Retry causes: quota`,
			"<th>Cache read tokens</th><th>Cache write tokens</th><th>Reasoning tokens</th>",
			"<td>Task total</td>", "<td>Unattributed</td>", "<td>PR #42</td>",
			"<th>Merge state</th><th>Resolved</th><th>Executions</th><th>Worker time</th><th>Quota pauses</th><th>Elapsed Ready wait</th>", "confirmed merged",
			`data-key="page-run:cycle-520:run-520-a"`, `data-key="page-run:cycle-520:run-520-b"`,
			"<th>Retry cause</th><th>Started</th><th>Duration</th>", "<th>Log file</th>", "quota pause 2m", "<code>"+mergedLog+"</code>")
		var rows []string
		for _, m := range regexp.MustCompile(`(?:data-run|<tr class="step" data-execution)="([^"]+)"`).FindAllStringSubmatch(records, -1) {
			rows = append(rows, m[1])
		}
		want := []string{
			"run-520-a", "run-520-a/implementation/1",
			"run-520-b", "run-520-b/implementation/1", "run-520-b/review/1", "run-520-b/merge-wait/1",
		}
		if !slices.Equal(rows, want) {
			t.Errorf("%s: runs and steps = %q, want %q", mode, rows, want)
		}
	}
}

func TestDisclosureKeysAreUnique(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		seen := map[string]bool{}
		for _, m := range regexp.MustCompile(`<details [^>]*data-key="([^"]+)"([^>]*)>`).FindAllStringSubmatch(page, -1) {
			if seen[m[1]] {
				t.Errorf("%s: disclosure key %q repeats", mode, m[1])
			}
			if strings.Contains(m[2], " open") {
				t.Errorf("%s: %q starts open", mode, m[1])
			}
			seen[m[1]] = true
		}
	}
}

func TestReviewTileNamesFindingsAndEscalation(t *testing.T) {
	r := reviewedRun()
	r.ReviewRounds[0].Severities, r.ReviewRounds[0].Findings, r.ReviewRounds[0].Files = store.ReviewSeverities{Blocker: 1}, 1, 1
	r.ReviewRounds[0].Escalation = store.ReviewEscalationHandoff
	r.ReviewRounds[1].Outcome, r.ReviewRounds[1].Verdict = store.ReviewRoundApproved, store.ReviewVerdictApprove
	r.Steps = r.Steps[:3]
	for mode, page := range reviewedPages(t, r) {
		requireAll(t, mode+" reviews", taskBlock(t, taskPage(t, page, "cycle-7"), "reviews"),
			">1 blocker in 1 file</span>", `<p class="partial">Escalation: `+string(store.ReviewEscalationHandoff)+`</p>`, ">No findings</span>",
			` · 1 running · <span class="unknown" data-pending>duration and cost pending</span></p>`)
	}
}

func TestRecoveredMergeWaitKeepsAgentTimeUnknown(t *testing.T) {
	r := mergedRuns()[1]
	r.Steps, r.ReviewRounds = r.Steps[2:], nil
	r.StageTransitions = []store.StageTransition{slotMove(store.StageWaitingMerge, store.StageIDMergeWait, 25)}
	pages := slotPages(t, 1, groupedSnapshot(slotAt(400), []store.RunSummary{r}))
	if taskSection(t, pages["offline"]) != taskSection(t, pages["live"]) {
		t.Error("the recovered task differs between live and offline views")
	}
	for mode, page := range pages {
		article := taskPage(t, page, "cycle-520")
		requireAll(t, mode+" rail", article, `data-stage="code" data-state="unknown"`)
		requireAll(t, mode+" totals", taskBlock(t, article, "totals"),
			`agents <span class="unknown">unknown</span>`, `Code <span class="unknown">unknown</span>`, `Review <span class="unknown">unknown</span>`,
			`Quota pauses <span class="unknown">unknown</span>`, `Ready wait <span class="complete">5h 11m</span>`)
		requireAll(t, mode+" records", taskBlock(t, article, "timeline"), `worker time <span class="unknown">unknown</span></span> · host time 5h 10m 44s`)
	}
}

func TestPartialTimeNamesItsCause(t *testing.T) {
	r := mergedRuns()[1]
	r.Steps[0], r.ReviewRounds = slotStep(store.StageIDConflictRepair, 1, 0, 1, 22, "success"), nil
	r.Steps = r.Steps[:2]
	r.StageTransitions = nil
	totals := taskBlock(t, taskPage(t, slotPages(t, 1, groupedSnapshot(slotAt(400), []store.RunSummary{r}))["offline"], "cycle-520"), "totals")
	requireAll(t, "partial totals", totals,
		`Code <span class="partial">21m</span> <span class="cov">partial, other steps not recorded</span>`, `Review <span class="complete">39s</span>`)
}

func TestRoundCostCountsOnlyExecutionsWithACost(t *testing.T) {
	tokensOnly := func(s *store.Step) { s.CostUSD, s.InputTokens = nil, ptr(int64(1000)) }
	for name, c := range map[string]struct {
		change func(*store.RunSummary)
		review string
		fix    string
	}{
		"a token-only review is retried": {
			func(r *store.RunSummary) {
				r.Steps = append(r.Steps, slotStep("review", 4, 1, 14, 15, "approve"))
				tokensOnly(&r.Steps[1])
			},
			`cost <span class="partial" title="$0.5000">$0.50</span> <span class="cov">partial, 1/2 measured</span>`,
			`<span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span>`,
		},
		"a token-only review and fix": {
			func(r *store.RunSummary) { tokensOnly(&r.Steps[1]); tokensOnly(&r.Steps[2]) },
			`cost <span class="unknown">unknown</span> <span class="cov">0/1 measured</span>`,
			`cost <span class="unknown">unknown</span> <span class="cov">0/1 measured</span>`,
		},
		"a token-only fix is retried": {
			func(r *store.RunSummary) {
				r.Steps = append(r.Steps, slotStep("fix", 2, 1, 18, 20, "success"))
				tokensOnly(&r.Steps[2])
			},
			`<span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span>`,
			`cost <span class="partial" title="$0.5000">$0.50</span> <span class="cov">partial, 1/2 measured</span>`,
		},
		"the same round on a later head keeps its own cost": {
			func(r *store.RunSummary) {
				r.Steps[3].Round = 1
				tokensOnly(&r.Steps[3])
				r.ReviewRounds[1].Round = 1
			},
			`<span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span>`,
			`<span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span>`,
		},
	} {
		r := reviewedRun()
		c.change(&r)
		for mode, page := range reviewedPages(t, r) {
			tile := between(t, taskBlock(t, taskPage(t, page, "cycle-7"), "reviews"), `<li class="task-tile" data-review-round="1" data-outcome="changes_requested">`, "</li>")
			review, fix, _ := strings.Cut(tile, "data-fix>")
			requireAll(t, mode+" review: "+name, review, c.review)
			requireAll(t, mode+" fix: "+name, fix, c.fix)
		}
	}
}

func TestReviewRoundCountIsTheSameEverywhere(t *testing.T) {
	missing := reviewedRun()
	missing.ReviewRounds = missing.ReviewRounds[:1]
	waiting := reviewedRun()
	waiting.ReviewRounds = append(waiting.ReviewRounds, store.ReviewRound{PRURL: slotPR, Round: 3, HeadSHA: slotNext, StartedAt: slotAt(24), UpdatedAt: slotAt(24), Outcome: store.ReviewRoundPending})
	const note = `<p class="cov partial">Details recorded for 1 of 2 rounds.</p>`
	for _, c := range []struct {
		run    store.RunSummary
		rounds string
		noted  bool
	}{{missing, "2", true}, {reviewedRun(), "2", false}, {waiting, "3", false}} {
		for mode, page := range reviewedPages(t, c.run) {
			article := taskPage(t, page, "cycle-7")
			requireAll(t, mode, article, ` · `+c.rounds+` review rounds · `, `<h3>Review rounds · `+c.rounds+`</h3>`, `Review <span class="rail-count">×`+c.rounds+`</span>`)
			if strings.Contains(article, note) != c.noted || strings.Contains(article, "Details recorded for") != c.noted {
				t.Errorf("%s: %s rounds: the note about missing details is wrong", mode, c.rounds)
			}
		}
	}
}

func TestComponentLibraryCopiesPaths(t *testing.T) {
	library, err := os.ReadFile(filepath.Join("..", "..", "docs", "design", "components.html"))
	if err != nil {
		t.Fatal(err)
	}
	_, script, _ := strings.Cut(string(library), "<script>")
	if !strings.Contains(script, pageAsset(t, "copy.js")) {
		t.Error("components.html lacks the current copy.js, so Copy path does nothing in its task page example")
	}
}

func TestUnknownTaskFactsAreNotZero(t *testing.T) {
	c := store.CycleOutcome{CycleID: "c", Steps: store.StepCounts{ReviewRounds: 2}, Attempts: []store.RunAttempt{{RunID: "r", Steps: []store.StepAttempt{
		{ExecutionID: "a", StageID: "implementation"}, {ExecutionID: "b", StageID: store.StageIDMergeWait, WorkerID: store.WorkerHost},
	}}}}
	page := render(t, Input{Repository: "o/r", Snapshot: &store.Snapshot{GeneratedAt: t0, Tasks: store.TaskSummary{History: []store.CycleOutcome{c}}}})
	article := taskPage(t, page, "c")
	requireAll(t, "unknown task", article,
		`no PR · workflow <span class="unknown">unknown</span> · started <span class="unknown">unknown</span> · elapsed <span class="unknown">unknown</span></p>`,
		`<span class="label">Elapsed</span><span class="stat-value unknown">unknown</span>`,
		`worker <span class="unknown">unknown</span> · started <span class="unknown">unknown</span> · duration <span class="unknown">unknown</span> · cost <span class="unknown">unknown</span>`,
		`merge wait <span class="unknown">unknown</span> · no provider cost`, `<h3>Review rounds · 2</h3>`, "their round details were not recorded", `<p class="cov">No stage progress recorded.</p>`)
}

func TestCopyPathScript(t *testing.T) {
	script := pageAsset(t, "copy.js")
	requireAll(t, "copy.js", script,
		`text=copySource(button).title;`, `source.textContent=state==="manual"?source.title:source.getAttribute("data-copy-source");`, `if(!navigator.clipboard||!navigator.clipboard.writeText){`,
		`navigator.clipboard.writeText(text).then(function(){finishCopy(key,true);},fallback);`,
		`try{copied=document.execCommand("copy");}catch(refused){copied=false;}`,
		`copyStates[key]=copied?"copied":"manual";`, `if(!copied){selectPath(button);}`, `[data-copy-status]`,
		`document.addEventListener("animationend",endCopied);`, `document.addEventListener("animationcancel",endCopied);`)
	for _, bad := range []string{"fetch(", "XMLHttpRequest", "setTimeout", "setInterval", "alert("} {
		if strings.Contains(script, bad) {
			t.Errorf("copying uses %q", bad)
		}
	}
	live := pageAsset(t, "live.js")
	apply, replace, restore := strings.Index(live, "applyCopies(next);"), strings.Index(live, ".replaceWith(next);"), strings.Index(live, "keepSelectedPath(selected);")
	if apply < 0 || replace < apply || restore < replace {
		t.Error("live updates must keep the copy label and the selected path")
	}
	requireAll(t, "dashboard.css", pageAsset(t, "dashboard.css"), ".btn[data-copied]{animation:copied 2s}", "@keyframes copied{", ".copy-buffer{position:fixed;")
	for mode, page := range slotPages(t, 1, groupedSnapshot(slotAt(400), mergedRuns())) {
		if !strings.Contains(page, script) {
			t.Errorf("%s: the page lacks the copy script", mode)
		}
	}
}

func TestTaskPageStageStripKeepsArchiveStages(t *testing.T) {
	run := slotArchiveRun()
	for mode, page := range slotPages(t, 1, groupedSnapshot(slotAt(30), []store.RunSummary{run})) {
		article := taskPage(t, page, "cycle-archive")
		requireAll(t, mode+" archive", taskBlock(t, article, "totals"), `<span data-count="1">1 archive pass</span>`, `Archive <span class="complete">4m</span>`, `(still waiting)`)
		var stages []string
		for _, m := range railEntry.FindAllStringSubmatch(taskBlock(t, article, "summary"), -1) {
			stages = append(stages, m[2]+"="+m[3])
		}
		if got := strings.Join(stages, ","); got != "prepare=done,archive=done,pr=done,merge=active" {
			t.Errorf("%s: archive stages = %s", mode, got)
		}
	}
	if got := newTimeSpent(store.CycleOutcome{Kind: store.KindArchive}).Parts[0].Label; got != "Archive" {
		t.Errorf("archive label = %s", got)
	}
	if elapsed := taskElapsed(store.CycleOutcome{StartedAt: t0, Timing: store.TaskTiming{ElapsedMS: time.Hour.Milliseconds(), ElapsedOpen: true}}); elapsed != "1h" {
		t.Errorf("open elapsed = %q", elapsed)
	}
}
