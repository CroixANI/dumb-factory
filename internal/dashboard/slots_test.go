package dashboard

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const (
	slotPR   = "https://github.com/o/r/pull/42"
	slotHead = "1111111111111111111111111111111111111111"
	slotNext = "2222222222222222222222222222222222222222"
)

var slotT0 = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func slotAt(minute int) time.Time { return slotT0.Add(time.Duration(minute) * time.Minute) }

func slotStep(stageID string, attempt, round, start, end int, status string) store.Step {
	s, f := slotAt(start), slotAt(end)
	worker := "coder"
	if stageID == "review" {
		worker = "reviewer"
	}
	if stageID == store.StageIDMergeWait {
		worker = store.WorkerHost
	}
	return store.Step{
		StageID: stageID, Attempt: attempt, Round: round, WorkerID: worker, Role: stageID, Provider: "claude", Model: "opus",
		StartedAt: &s, FinishedAt: &f, DurationMS: f.Sub(s).Milliseconds(), Status: status, CostUSD: ptr(0.5),
	}
}

func slotActiveStep(stageID string, attempt, round, start int) *store.Step {
	s := slotAt(start)
	worker := "coder"
	if stageID == "review" {
		worker = "reviewer"
	}
	return &store.Step{
		StageID: stageID, Attempt: attempt, Round: round, WorkerID: worker, Role: stageID, Provider: "codex", Model: "gpt-5",
		StartedAt: &s, Status: store.StepStatusRunning, LogFile: "/logs/" + stageID + ".log",
	}
}

func slotMove(stage store.Stage, stageID string, minute int) store.StageTransition {
	return store.StageTransition{Time: slotAt(minute), Stage: stage, StageID: stageID, Outcome: store.StatusRunning}
}

func slotMark(kind string, minute int, head string) store.DeliveryMilestone {
	return store.DeliveryMilestone{Kind: kind, Time: slotAt(minute), PRURL: slotPR, PR: 42, HeadSHA: head}
}

func slotCodingRun() store.RunSummary {
	return store.RunSummary{
		RunID: "run-7", CycleID: "cycle-7", RunSequence: 1, Repository: "o/r", Kind: store.KindIssue, IssueNumber: 7,
		IssueTitle: "Build projections", BlueprintID: store.BlueprintIssue, Slot: 1, Status: store.StatusRunning,
		Stage: store.StageCoding, StartedAt: slotAt(0), UpdatedAt: slotAt(1), ProgressNote: "editing files",
		StageTransitions: []store.StageTransition{
			slotMove(store.StagePreparingWorktree, "", 0),
			slotMove(store.StageCoding, "implementation", 1),
		},
		ActiveStep: slotActiveStep("implementation", 1, 0, 1),
	}
}

func slotFixRun() store.RunSummary {
	r := slotCodingRun()
	r.PRURL, r.Branch, r.Stage = slotPR, "work/issue-7", store.StageFixing
	r.Steps = []store.Step{
		slotStep("implementation", 1, 0, 1, 10, "success"),
		slotStep("review", 1, 1, 12, 15, store.StepStatusChangesRequested),
	}
	r.StageTransitions = append(r.StageTransitions,
		slotMove(store.StagePublishingPR, "", 10),
		slotMove(store.StageReviewing, "review", 12),
		slotMove(store.StageFixing, "fix", 16),
	)
	r.DeliveryMilestones = []store.DeliveryMilestone{slotMark(store.MilestonePublished, 11, slotHead)}
	r.ActiveStep = slotActiveStep("fix", 1, 1, 16)
	return r
}

func slotSecondReviewRun() store.RunSummary {
	r := slotFixRun()
	r.Stage = store.StageReviewing
	r.Steps = append(r.Steps,
		slotStep("fix", 1, 1, 16, 20, "success"),
		slotStep("review", 2, 2, 21, 22, store.StepStatusFailed),
	)
	r.StageTransitions = append(r.StageTransitions,
		slotMove(store.StageReviewing, "review", 21),
		store.StageTransition{Time: slotAt(23), Stage: store.StageReviewing, StageID: "review", Attempt: 3, Outcome: store.StatusRunning},
	)
	r.DeliveryMilestones = append(r.DeliveryMilestones, slotMark(store.MilestoneHeadChanged, 20, slotNext))
	r.ActiveStep = slotActiveStep("review", 3, 2, 23)
	return r
}

func slotReadyRun() store.RunSummary {
	r := slotSecondReviewRun()
	r.ActiveStep, r.Stage, r.UpdatedAt = nil, store.StageWaitingMerge, slotAt(26)
	r.Steps = append(r.Steps, slotStep("review", 3, 2, 23, 25, "approve"))
	r.DeliveryMilestones = append(r.DeliveryMilestones,
		slotMark(store.MilestoneApproved, 25, slotNext),
		slotMark(store.MilestoneReady, 26, slotNext),
	)
	r.StageTransitions = append(r.StageTransitions, store.StageTransition{
		Time: slotAt(26), Stage: store.StageWaitingMerge, StageID: store.StageIDMergeWait, Attempt: 1, Reason: store.ReasonReady, Outcome: store.StatusRunning,
	})
	r.SlotTransitions = []store.SlotTransition{{Time: slotAt(0), Slot: 1}, {Time: slotAt(26), Slot: 0}}
	return r
}

func slotIssueConflictRun() store.RunSummary {
	r := slotReadyRun()
	r.Stage, r.ProgressNote = store.StageFixing, "rebasing onto main"
	r.DeliveryMilestones = append(r.DeliveryMilestones, slotMark(store.MilestoneRepairStarted, 40, slotNext))
	r.StageTransitions = append(r.StageTransitions,
		store.StageTransition{Time: slotAt(40), Stage: store.StageFixing, Reason: store.RetryCauseConflict, Outcome: store.StatusRunning},
		slotMove(store.StageFixing, store.StageIDConflictRepair, 41),
	)
	r.SlotTransitions = append(r.SlotTransitions, store.SlotTransition{Time: slotAt(40), Slot: 1})
	r.Steps = append(r.Steps, slotStep(store.StageIDMergeWait, 1, 0, 26, 40, "repair"))
	r.ActiveStep = slotActiveStep(store.StageIDConflictRepair, 1, 0, 41)
	return r
}

func slotArchiveRun() store.RunSummary {
	return store.RunSummary{
		RunID: "archive-1", CycleID: "cycle-archive", RunSequence: 1, Repository: "o/r", Kind: store.KindArchive,
		ArchiveChange: "change-a", ArchiveChanges: []string{"change-a"}, Milestone: "release/0.0.10", MilestoneNumber: 3,
		BlueprintID: store.BlueprintArchive, Slot: 1, Status: store.StatusRunning, Stage: store.StageWaitingMerge,
		PRURL: slotPR, StartedAt: slotAt(0), UpdatedAt: slotAt(7),
		Steps: []store.Step{slotStep("archive", 1, 0, 1, 5, "success")},
		StageTransitions: []store.StageTransition{
			slotMove(store.StagePreparingWorktree, "", 0),
			slotMove(store.StageArchiving, "archive", 1),
			slotMove(store.StagePublishingPR, "", 5),
			{Time: slotAt(7), Stage: store.StageWaitingMerge, StageID: store.StageIDMergeWait, Attempt: 1, Outcome: store.StatusRunning},
		},
		DeliveryMilestones: []store.DeliveryMilestone{slotMark(store.MilestonePublished, 6, slotHead), slotMark(store.MilestoneReady, 6, slotHead)},
	}
}

func slotArchiveConflictRun() store.RunSummary {
	r := slotArchiveRun()
	r.Stage, r.UpdatedAt = store.StageArchiving, slotAt(23)
	r.DeliveryMilestones = append(r.DeliveryMilestones, slotMark(store.MilestoneRepairStarted, 20, slotHead))
	r.Steps = append(r.Steps,
		slotStep(store.StageIDMergeWait, 1, 0, 7, 20, "repair"),
		slotStep(store.StageIDConflictRepair, 1, 0, 21, 22, store.StepStatusFailed),
	)
	r.StageTransitions = append(r.StageTransitions,
		slotMove(store.StageArchiving, store.StageIDConflictRepair, 21),
		store.StageTransition{Time: slotAt(23), Stage: store.StageArchiving, StageID: store.StageIDConflictRepair, Attempt: 2, Outcome: store.StatusRunning},
	)
	r.ActiveStep = slotActiveStep(store.StageIDConflictRepair, 2, 0, 23)
	return r
}

func slotPages(t *testing.T, slots int, snap *store.Snapshot) map[string]string {
	t.Helper()
	server := NewServer(ServerOptions{Repository: "o/r", Slots: slots})
	server.Publish(snap)
	return map[string]string{
		"offline": render(t, Input{Repository: "o/r", Slots: slots, Snapshot: snap}),
		"live":    liveResponse(t, server, "/"),
	}
}

func slotSection(t *testing.T, slots int, snap *store.Snapshot, id string) string {
	t.Helper()
	pages := slotPages(t, slots, snap)
	offline, live := dashboardSection(t, pages["offline"], id), dashboardSection(t, pages["live"], id)
	if offline != live {
		t.Fatalf("section %s differs between live and offline views:\noffline %s\nlive %s", id, offline, live)
	}
	return offline
}

var (
	railList  = regexp.MustCompile(`(?s)<ol class="rail" aria-label="Workflow stages">(.*?)</ol>`)
	railEntry = regexp.MustCompile(`<li class="rail-stage stage-([a-z]+)" data-stage="([a-z]+)" data-state="([a-z]+)"( aria-current="step")?><span aria-hidden="true">([^<]+)</span>([A-Za-z]+)(?: <span class="rail-count">([^<]+)</span>)?<span class="sr-only"> ([a-z]+)</span></li>`)
)

func railLines(t *testing.T, html string) []string {
	t.Helper()
	var out []string
	for _, list := range railList.FindAllStringSubmatch(html, -1) {
		body := list[1]
		if strings.Contains(body, "\n") {
			t.Errorf("rail markup spans several lines: %q", body)
		}
		var parts []string
		for _, m := range railEntry.FindAllStringSubmatch(body, -1) {
			if m[1] != m[3] || m[3] != m[8] {
				t.Errorf("stage %s mixes states: class %s, data %s, label %s", m[2], m[1], m[3], m[8])
			}
			if want := railGlyphs[store.RailState(m[3])]; m[5] != want {
				t.Errorf("stage %s glyph %q, want %q", m[2], m[5], want)
			}
			part := m[6]
			if m[7] != "" {
				part += " " + m[7]
			}
			part += ":" + m[3]
			if m[4] != "" {
				part += "*"
			}
			parts = append(parts, part)
		}
		if len(parts) != strings.Count(body, "<li") {
			t.Fatalf("unparsed rail stages in %q", body)
		}
		out = append(out, strings.Join(parts, " "))
	}
	return out
}

func wantOneRail(t *testing.T, html, want string) {
	t.Helper()
	lines := railLines(t, html)
	if len(lines) != 1 || lines[0] != want {
		t.Errorf("rails = %q\nwant    %q", lines, want)
	}
}

const (
	noPRLine       = `<p class="slot-no-pr">No PR yet · opens after coding</p>`
	publishingLine = `<p class="slot-no-pr">No PR yet · checking and publishing</p>`
)

func TestSlotCardsShowFreeSlots(t *testing.T) {
	run := slotCodingRun()
	run.Slot = 2
	active := slotSection(t, 3, groupedSnapshot(slotAt(30), []store.RunSummary{run}), "active")
	if !strings.Contains(active, `<strong class="slots-busy">1 / 3</strong> <span class="cov">busy</span>`) || strings.Contains(active, "No active runs.") {
		t.Errorf("slot summary missing: %s", active)
	}
	for _, slot := range []int{1, 3} {
		card := slotArticle(t, active, slot)
		for _, want := range []string{
			`data-state="free">`, fmt.Sprintf(`<span class="label">Slot %d</span>`, slot),
			`<span class="chip is-free"><span aria-hidden="true">○</span>free</span>`, "Free. Picks up the next labeled issue.",
		} {
			if !strings.Contains(card, want) {
				t.Errorf("free slot %d missing %q: %s", slot, want, card)
			}
		}
		if strings.Contains(card, "data-rail") || strings.Contains(card, "data-cycle") {
			t.Errorf("free slot %d shows task details: %s", slot, card)
		}
	}
	if !strings.Contains(active, `<article class="slot is-free" data-slot="1"`) || !strings.Contains(active, `<article class="slot" data-slot="2" data-state="running" data-cycle="cycle-7">`) {
		t.Errorf("slot classes wrong: %s", active)
	}
	if strings.Count(active, "<article") != 3 {
		t.Errorf("slot cards = %d, want 3", strings.Count(active, "<article"))
	}

	empty := slotSection(t, 2, &store.Snapshot{GeneratedAt: slotAt(0)}, "active")
	if !strings.Contains(empty, `<strong class="slots-busy">0 / 2</strong> <span class="cov">busy</span></span><span class="cov">No active runs.</span>`) || strings.Count(empty, `class="slot is-free"`) != 2 {
		t.Errorf("idle slots = %s", empty)
	}
	none := slotSection(t, 0, &store.Snapshot{}, "active")
	if !strings.Contains(none, "No active runs.") || strings.Contains(none, "<article") {
		t.Errorf("no slots = %s", none)
	}
}

func TestSlotCardInitialCoding(t *testing.T) {
	active := slotSection(t, 1, groupedSnapshot(slotAt(30), []store.RunSummary{slotCodingRun()}), "active")
	card := slotArticle(t, active, 1)
	wantOneRail(t, card, "Prepare:done Code:active* PR:pending Review:pending Ready:pending Merge:pending")
	for _, want := range []string{
		`<span class="chip is-running"><span aria-hidden="true">●</span>running</span>`,
		`<a class="mono row-task" href="#task=cycle-7" data-task-link="row:slot:1:cycle-7">#7</a>`,
		`<span class="text-2">Build projections</span><span class="mono row-elapsed"><span class="sr-only">Elapsed </span><span data-since="2026-12-18T09:00:00Z">30m</span></span></div>`,
		noPRLine,
		`data-rail="slot:1:cycle-7" data-focus="code"`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("card missing %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, "rail-count") || strings.Contains(card, "data-repair") {
		t.Errorf("first pass shows counters or repairs: %s", card)
	}
	if strings.Index(card, noPRLine) > strings.Index(card, `class="rail-scroll"`) {
		t.Error("the rail must follow the pull request line")
	}
}

func TestSlotCardRequestedFixCountsCodeAndKeepsReviewActive(t *testing.T) {
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{slotFixRun()})
	card := slotArticle(t, slotSection(t, 1, snap, "active"), 1)
	wantOneRail(t, card, "Prepare:done Code (2):done PR:done Review:active* Ready:pending Merge:pending")
	for _, want := range []string{`<p class="slot-repair"><span class="label" data-repair>Review fix</span></p>`, `data-focus="review"`, `<a class="mono" href="` + slotPR + `" target="_blank" rel="noopener">PR #42 `} {
		if !strings.Contains(card, want) {
			t.Errorf("card missing %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, `data-stage="fix"`) || strings.Contains(card, ">Fix<") {
		t.Error("the rail adds a separate Fix stage")
	}
}

func TestSlotCardSecondReviewShowsRoundsNotRetries(t *testing.T) {
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{slotSecondReviewRun()})
	card := slotArticle(t, slotSection(t, 1, snap, "active"), 1)
	wantOneRail(t, card, "Prepare:done Code (2):done PR:done Review ×2:active* Ready:pending Merge:pending")
	if strings.Contains(card, "×3") || strings.Contains(card, "data-repair") {
		t.Errorf("review retry counted as a round or repair: %s", card)
	}
}

func TestWaitingPRShowsInlineMergeAndFreesTheSlot(t *testing.T) {
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{slotReadyRun()})
	pages := slotPages(t, 1, snap)
	active := dashboardSection(t, pages["offline"], "active")
	if strings.Contains(active, "cycle-7") || strings.Contains(active, "#7") || !strings.Contains(slotArticle(t, active, 1), `data-state="free"`) {
		t.Errorf("released slot still shows the old task: %s", active)
	}
	waiting := slotSection(t, 1, snap, "waiting")
	wantOneRail(t, waiting, "Prepare:done Code (2):done PR:done Review ×2:done Ready:done Merge:active*")
	for _, want := range []string{
		`<article class="slot is-waiting waiting-pr" data-cycle="cycle-7" data-run="run-7" data-key="waiting-card:cycle-7">`,
		`<span class="chip is-waiting"><span aria-hidden="true">‖</span>waiting for merge</span>`,
		`<a class="mono row-task" href="#task=cycle-7" data-task-link="row:waiting:cycle-7">#7</a>`, `<a class="mono" href="` + slotPR + `" target="_blank" rel="noopener">PR #42 `,
		`<span class="text-2">Build projections</span><span class="mono row-elapsed"><span class="sr-only">Elapsed </span><span data-since="2026-12-18T09:26:00Z">4m</span></span></div>`,
		`data-rail="waiting:cycle-7" data-focus="merge"`,
	} {
		if !strings.Contains(waiting, want) {
			t.Errorf("waiting PR missing %q:\n%s", want, waiting)
		}
	}
	for mode, page := range pages {
		requireAll(t, mode+" task page", taskPage(t, page, "cycle-7"), `<dt>Waiting since</dt><dd><time datetime="2026-12-18T09:26:00Z">`)
		if indexOrFail(t, page, `<section id="active"`) > indexOrFail(t, page, `<section id="waiting"`) {
			t.Errorf("%s: waiting PRs must follow the slots", mode)
		}
		if summary := dashboardSection(t, page, "waiting"); !strings.Contains(summary, `<p class="muted">1 PR waiting for merge. `) {
			t.Errorf("%s: a single waiting PR must read in the singular: %s", mode, summary)
		}
	}
}

func TestWaitingPRShowsSupplementalCI(t *testing.T) {
	run := slotReadyRun()
	run.CIObservations = []store.CIObservation{{Time: slotAt(27), PRURL: slotPR, PR: 42, HeadSHA: slotNext, Conclusion: store.CIPassed}}
	waiting := slotSection(t, 1, groupedSnapshot(slotAt(30), []store.RunSummary{run}), "waiting")
	if !strings.Contains(waiting, `<p class="cov rail-ci" data-ci="passed">CI passed on the current head</p>`) {
		t.Errorf("waiting PR lacks CI status: %s", waiting)
	}
	wantOneRail(t, waiting, "Prepare:done Code (2):done PR:done Review ×2:done Ready:done Merge:active*")
}

func TestSlotCardIssueConflictResetsReadyAndMerge(t *testing.T) {
	snap := groupedSnapshot(slotAt(45), []store.RunSummary{slotIssueConflictRun()})
	pages := slotPages(t, 1, snap)
	if strings.Contains(pages["offline"], `id="waiting"`) {
		t.Error("a repair in a slot must leave the waiting block")
	}
	card := slotArticle(t, slotSection(t, 1, snap, "active"), 1)
	wantOneRail(t, card, "Prepare:done Code (3):active* PR:done Review ×2:done Ready:pending Merge:pending")
	if !strings.Contains(card, `<p class="slot-repair"><span class="label" data-repair>Conflict repair</span></p>`) {
		t.Errorf("card does not identify the conflict repair: %s", card)
	}

	r := slotIssueConflictRun()
	r.Stage, r.ActiveStep = store.StageReviewing, nil
	r.Steps = append(r.Steps, slotStep(store.StageIDConflictRepair, 1, 0, 41, 45, "success"))
	r.DeliveryMilestones = append(r.DeliveryMilestones, slotMark(store.MilestoneHeadChanged, 45, slotHead))
	r.StageTransitions = append(r.StageTransitions, slotMove(store.StageReviewing, "review", 46))
	r.ActiveStep = slotActiveStep("review", 1, 1, 46)
	card = slotArticle(t, slotSection(t, 1, groupedSnapshot(slotAt(50), []store.RunSummary{r}), "active"), 1)
	wantOneRail(t, card, "Prepare:done Code (3):done PR:done Review ×3:active* Ready:pending Merge:pending")
	if strings.Contains(card, "data-repair") {
		t.Errorf("fresh review still reports the repair: %s", card)
	}
}

func TestSlotCardArchiveConflictCountsArchiveAndResetsMerge(t *testing.T) {
	first := slotArchiveRun()
	card := slotArticle(t, slotSection(t, 1, groupedSnapshot(slotAt(10), []store.RunSummary{first}), "active"), 1)
	wantOneRail(t, card, "Prepare:done Archive:done PR:done Merge:active*")
	if !strings.Contains(card, `>archive release/0.0.10</a>`) || !strings.Contains(card, `<span class="text-2">change-a</span>`) {
		t.Errorf("archive target missing: %s", card)
	}

	repair := slotArchiveConflictRun()
	card = slotArticle(t, slotSection(t, 1, groupedSnapshot(slotAt(24), []store.RunSummary{repair}), "active"), 1)
	wantOneRail(t, card, "Prepare:done Archive (2):active* PR:done Merge:pending")
	for _, unwanted := range []string{`data-stage="code"`, `data-stage="ready"`, `data-stage="review"`, "(3)"} {
		if strings.Contains(card, unwanted) {
			t.Errorf("archive repair card contains %q: %s", unwanted, card)
		}
	}
	if !strings.Contains(card, `<span class="label" data-repair>Conflict repair</span>`) {
		t.Errorf("archive repair card = %s", card)
	}

	resumed := slotArchiveConflictRun()
	resumed.ActiveStep, resumed.Stage = nil, store.StageWaitingMerge
	resumed.Steps = append(resumed.Steps, slotStep(store.StageIDConflictRepair, 2, 0, 23, 25, "success"))
	resumed.StageTransitions = append(resumed.StageTransitions, store.StageTransition{
		Time: slotAt(26), Stage: store.StageWaitingMerge, StageID: store.StageIDMergeWait, Attempt: 2, Outcome: store.StatusRunning,
	})
	resumed.SlotTransitions = []store.SlotTransition{{Time: slotAt(0), Slot: 1}, {Time: slotAt(26), Slot: 0}}
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{resumed})
	waiting := slotSection(t, 1, snap, "waiting")
	wantOneRail(t, waiting, "Prepare:done Archive (2):done PR:done Merge:active*")
	if !strings.Contains(waiting, `>archive release/0.0.10</a>`) || !strings.Contains(waiting, `<span class="text-2">change-a</span>`) {
		t.Errorf("waiting archive target missing: %s", waiting)
	}
}

func TestSlotCardPausedProvider(t *testing.T) {
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{slotCodingRun()})
	snap.Availability = []store.ProviderAvailability{{Provider: "codex", Status: store.ProviderPaused, Slots: []int{1}}}
	card := slotArticle(t, slotSection(t, 1, snap, "active"), 1)
	wantOneRail(t, card, "Prepare:done Code:waiting* PR:pending Review:pending Ready:pending Merge:pending")
	for _, want := range []string{
		`data-state="waiting" data-cycle="cycle-7">`, `<span class="chip is-waiting"><span aria-hidden="true">‖</span>waiting</span>`,
		noPRLine,
		`<p class="slot-wait">Waiting for codex · Cause unknown · next attempt <span class="unknown">unknown</span></p>`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("paused card missing %q:\n%s", want, card)
		}
	}
	if !strings.Contains(dashboardSection(t, render(t, Input{Slots: 1, Snapshot: snap}), "active"), `<article class="slot is-waiting" data-slot="1"`) {
		t.Error("paused card lacks the waiting border class")
	}
}

func TestSlotCardEscapesUntrustedText(t *testing.T) {
	evil := `<img onerror="x">`
	run := slotFixRun()
	run.IssueTitle, run.ProgressNote, run.Branch = evil, evil, evil
	run.ActiveStep.Provider, run.ActiveStep.Model = evil, evil
	for _, page := range slotPages(t, 1, groupedSnapshot(slotAt(30), []store.RunSummary{run})) {
		card := slotArticle(t, dashboardSection(t, page, "active"), 1)
		if strings.Contains(card, evil) || strings.Count(card, "&lt;img onerror=&#34;x&#34;&gt;") != 1 {
			t.Errorf("card does not escape untrusted text: %s", card)
		}
	}
}

func TestSlotCardWithoutWorkerOrStart(t *testing.T) {
	run := store.RunSummary{RunID: "legacy", Kind: store.KindIssue, IssueNumber: 3, Slot: 1, Status: store.StatusRunning, Stage: store.StageCoding}
	card := slotArticle(t, slotSection(t, 1, &store.Snapshot{GeneratedAt: slotAt(5), Active: []store.RunSummary{run}}, "active"), 1)
	for _, want := range []string{
		`data-task-link="row:slot:1:cycle-legacy">#3</a>`, `<span class="sr-only">Elapsed </span><span><span class="unknown">unknown</span></span>`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("legacy card missing %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, "data-since") || strings.Contains(card, `class="slot-msg"`) {
		t.Errorf("legacy card invents a start or message: %s", card)
	}
	if len(railLines(t, card)) != 1 {
		t.Errorf("legacy card lacks a rail: %s", card)
	}
}

func TestNewRailFormatsCountsAndUnknownStates(t *testing.T) {
	rail := newRail("k", store.StageRail{
		Workflow: store.KindIssue, LastStage: store.RailMerge,
		Stages: []store.RailStage{
			{Key: store.RailCode, State: store.RailDone, Count: 4},
			{Key: store.RailReview, State: store.RailStopped, Count: 1},
			{Key: store.RailMerge, State: "bogus"},
			{Key: "plan", State: store.RailSkipped},
		},
	})
	if rail.Focus != "merge" {
		t.Errorf("focus = %q, want the last stage without an active one", rail.Focus)
	}
	got := []railStageView{
		{Key: "code", Label: "Code", State: "done", Glyph: "✓", Count: "(4)"},
		{Key: "review", Label: "Review", State: "stopped", Glyph: "■"},
		{Key: "merge", Label: "Merge", State: "unknown", Glyph: "?"},
		{Key: "plan", Label: "plan", State: "skipped", Glyph: "–"},
	}
	if len(rail.Stages) != len(got) {
		t.Fatalf("stages = %+v", rail.Stages)
	}
	for i := range got {
		if rail.Stages[i] != got[i] {
			t.Errorf("stage %d = %+v, want %+v", i, rail.Stages[i], got[i])
		}
	}
	if newRail("k", store.StageRail{Stages: []store.RailStage{{Key: store.RailReview, State: store.RailActive, Count: 2}}, Active: store.RailReview}).Stages[0].Count != "×2" {
		t.Error("review rounds must read ×N")
	}
}

func TestRailStaysOnOneScrollableLine(t *testing.T) {
	css := pageAsset(t, "factory-panel.css")
	for _, rule := range []string{
		".rail-scroll{position:relative;overflow-x:auto;max-width:100%;min-width:0;",
		".rail{display:flex;flex-wrap:nowrap;", "white-space:nowrap;",
		".rail-stage{display:inline-flex;flex:none;",
		".slot{border:1px solid var(--line);background:var(--surface);padding:var(--s-4);display:flex;flex-direction:column;gap:var(--s-3);min-width:0}",
	} {
		if !strings.Contains(css, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
	for _, state := range []store.RailState{store.RailPending, store.RailActive, store.RailWaiting, store.RailDone, store.RailFailed, store.RailStopped, store.RailSkipped, store.RailUnknown} {
		if !strings.Contains(css, ".stage-"+string(state)) {
			t.Errorf("no style for rail state %s", state)
		}
	}
	if strings.Contains(css, "rail{display:flex;flex-wrap:wrap") || strings.Contains(css, ".rail-stage{display:block") {
		t.Error("the rail must never wrap")
	}
}

func TestRailScriptRevealsActiveStageAndKeepsManualScroll(t *testing.T) {
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{slotCodingRun()})
	pages := slotPages(t, 1, snap)
	reveal := []string{
		"function revealRail(rail){", `rail.getAttribute("data-focus")`, "stage.offsetLeft", "rail.scrollLeft=left;",
		"rail.scrollLeft=right-rail.clientWidth;", "revealRails(document);",
	}
	for mode, page := range pages {
		for _, hook := range reveal {
			if strings.Count(page, hook) != 1 {
				t.Errorf("%s: rail script hook %q appears %d times", mode, hook, strings.Count(page, hook))
			}
		}
	}
	live := pages["live"]
	for _, hook := range []string{
		`var rails=railStates(document.getElementById("view"));`,
		"keepRails(rails,next);",
		`if(before&&before.focus===rails[i].getAttribute("data-focus")){`,
		"rails[i].scrollLeft=before.left;",
		"revealRail(rails[i]);",
		`document.querySelectorAll("[data-since]")`,
	} {
		if !strings.Contains(live, hook) {
			t.Errorf("live script missing %q", hook)
		}
	}
	_, swap, _ := strings.Cut(live, "function swap(html){")
	if strings.Index(swap, "railStates(") > strings.Index(swap, `document.getElementById("view").replaceWith(next);`) ||
		strings.Index(swap, "keepRails(") < strings.Index(swap, `document.getElementById("view").replaceWith(next);`) {
		t.Error("rail scroll must be saved before the swap and restored after it")
	}
	offline := pages["offline"]
	for _, unwanted := range []string{"keepRails", "railStates", "data-since\")"} {
		if strings.Contains(offline, unwanted) {
			t.Errorf("offline page contains live hook %q", unwanted)
		}
	}
	for _, want := range []string{`data-rail="slot:1:cycle-7"`, `data-focus="code"`, `data-stage="code" data-state="active" aria-current="step"`} {
		if !strings.Contains(offline, want) {
			t.Errorf("offline rail lacks %q", want)
		}
	}
}

func TestRailKeyChangesWithTheSlotOccupant(t *testing.T) {
	first := slotCodingRun()
	next := slotCodingRun()
	next.RunID, next.CycleID, next.IssueNumber = "run-8", "cycle-8", 8
	a := slotArticle(t, slotSection(t, 1, groupedSnapshot(slotAt(30), []store.RunSummary{first}), "active"), 1)
	b := slotArticle(t, slotSection(t, 1, groupedSnapshot(slotAt(30), []store.RunSummary{next}), "active"), 1)
	if !strings.Contains(a, `data-rail="slot:1:cycle-7"`) || !strings.Contains(b, `data-rail="slot:1:cycle-8"`) {
		t.Errorf("rail keys do not follow the cycle: %s / %s", a, b)
	}
}
