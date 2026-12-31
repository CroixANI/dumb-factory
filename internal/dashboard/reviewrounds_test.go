package dashboard

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const (
	otherPR   = "https://github.com/o/r/pull/43"
	slotThird = "3333333333333333333333333333333333333333"
)

func roundRecord(pr string, round int, head string, minute int, verdict string) store.ReviewRound {
	r := store.ReviewRound{PRURL: pr, Round: round, HeadSHA: head, StartedAt: slotAt(minute), UpdatedAt: slotAt(minute), Outcome: store.ReviewRoundPending, Verdict: verdict}
	switch verdict {
	case store.ReviewVerdictApprove:
		r.Outcome = store.ReviewRoundApproved
	case store.ReviewVerdictRequestChanges:
		r.Outcome = store.ReviewRoundChangesRequested
	}
	return r
}

func roundsRun(records []store.ReviewRound, steps ...store.Step) store.RunSummary {
	r := slotCodingRun()
	r.PRURL, r.Branch, r.Stage, r.ActiveStep, r.ReviewRounds = slotPR, "work/issue-7", store.StageReviewing, nil, records
	r.Steps = append([]store.Step{slotStep("implementation", 1, 0, 1, 10, "success")}, steps...)
	return r
}

func reducedCycle(t *testing.T, runs ...store.RunSummary) store.CycleOutcome {
	t.Helper()
	c, ok := groupedSnapshot(slotAt(60), runs).Tasks.Cycle(runs[0].CycleID)
	if !ok {
		t.Fatal("no reduced cycle")
	}
	return c
}

func TestRoundHistoryMatchesRecordsWithExecutions(t *testing.T) {
	const approve, changes = store.ReviewVerdictApprove, store.ReviewVerdictRequestChanges
	review := func(attempt, round, start int) store.Step {
		return slotStep("review", attempt, round, start, start+2, "success")
	}
	fix := func(round, start int) store.Step { return slotStep("fix", round, round, start, start+2, "success") }
	repair := slotStep(store.StageIDConflictRepair, 1, 0, 16, 18, "success")
	record := func(round int, head string, minute int, verdict string) store.ReviewRound {
		return roundRecord(slotPR, round, head, minute, verdict)
	}
	resumed := func(steps ...store.Step) store.RunSummary {
		r := roundsRun(nil, steps...)
		r.RunID, r.RunSequence, r.Kind, r.StartedAt, r.Steps, r.StageTransitions = "run-8", 2, store.KindResume, slotAt(30), steps, nil
		return r
	}
	interrupted := func(r store.RunSummary) store.RunSummary {
		at := slotAt(29)
		r.Status, r.FinishedAt, r.UpdatedAt = store.StatusInterrupted, &at, at
		return r
	}
	type rounds []store.ReviewRound
	for name, c := range map[string]struct {
		runs    []store.RunSummary
		total   int
		details int
		stored  int
	}{
		"nothing": {[]store.RunSummary{roundsRun(nil)}, 0, 0, 0},
		"an execution with its record": {
			[]store.RunSummary{roundsRun(rounds{record(1, slotHead, 12, approve)}, review(1, 1, 12))}, 1, 1, 1},
		"only an execution": {[]store.RunSummary{roundsRun(nil, review(1, 1, 12))}, 1, 0, 1},
		"only a record":     {[]store.RunSummary{roundsRun(rounds{record(1, slotHead, 12, "")})}, 1, 1, 0},
		"a retry stays in its round": {
			[]store.RunSummary{roundsRun(rounds{record(1, slotHead, 12, approve)}, review(1, 1, 12), review(2, 1, 15))}, 1, 1, 1},
		"a retry without a record stays in its round": {
			[]store.RunSummary{roundsRun(nil, review(1, 1, 12), review(2, 1, 15))}, 1, 0, 1},
		"an execution without a record, then a record without an execution": {
			[]store.RunSummary{roundsRun(rounds{record(2, slotNext, 20, "")}, review(1, 1, 12), fix(1, 16))}, 2, 1, 1},
		"an unnumbered execution, then a record without an execution": {
			[]store.RunSummary{roundsRun(rounds{record(1, slotHead, 20, "")}, review(1, 0, 12))}, 2, 1, 1},
		"an unrecorded round is repeated after a repair": {
			[]store.RunSummary{roundsRun(rounds{record(1, slotNext, 20, "")}, review(1, 1, 12), repair)}, 2, 1, 1},
		"an execution with its record, then a record without an execution": {
			[]store.RunSummary{roundsRun(rounds{record(1, slotHead, 12, changes), record(2, slotNext, 20, "")}, review(1, 1, 12), fix(1, 16))}, 2, 2, 1},
		"all three kinds": {
			[]store.RunSummary{roundsRun(rounds{record(2, slotNext, 20, changes), record(3, slotThird, 26, "")}, review(1, 1, 12), fix(1, 16), review(2, 2, 20), fix(2, 23))}, 3, 2, 2},
		"the same round on two heads": {
			[]store.RunSummary{roundsRun(rounds{record(1, slotHead, 12, approve), record(1, slotNext, 20, approve)}, review(1, 1, 12), repair, review(2, 1, 20))}, 2, 2, 2},
		"the same round on two heads without a code pass": {
			[]store.RunSummary{roundsRun(rounds{record(1, slotHead, 12, ""), record(1, slotNext, 20, "")}, review(1, 1, 12), review(2, 1, 20))}, 2, 2, 1},
		"the same round in two pull requests": {
			[]store.RunSummary{roundsRun(rounds{roundRecord(otherPR, 1, slotHead, 11, changes), record(1, slotNext, 20, approve)}, review(1, 1, 20))}, 2, 2, 1},
		"a verdict recorded after its unrecorded execution": {
			[]store.RunSummary{roundsRun(rounds{record(1, slotHead, 20, changes)}, review(1, 1, 12), fix(1, 16))}, 1, 1, 1},
		"a resumed run executes the recorded round": {
			[]store.RunSummary{interrupted(roundsRun(rounds{record(1, slotHead, 12, "")})), resumed(review(1, 1, 32))}, 1, 1, 1},
		"a resumed run adds a round without a record": {
			[]store.RunSummary{interrupted(roundsRun(rounds{record(1, slotHead, 12, changes)}, review(1, 1, 12))), resumed(fix(1, 31), review(2, 2, 34))}, 2, 1, 2},
	} {
		cycle := reducedCycle(t, c.runs...)
		h := newRoundHistory(cycle)
		if h.total != c.total || h.details != c.details || cycle.Steps.ReviewRounds != c.stored {
			t.Errorf("%s: rounds = %d with %d details from %d stored, want %d, %d and %d", name, h.total, h.details, cycle.Steps.ReviewRounds, c.total, c.details, c.stored)
		}
	}
}

func TestEvictedRoundRecordsCountWithoutDetails(t *testing.T) {
	run := roundsRun(nil)
	total := store.MaxReviewRoundSummaries + 3
	for i := 0; i < total; i++ {
		at := 12 + i*4
		if i > 0 {
			run.Steps = append(run.Steps, slotStep(store.StageIDConflictRepair, i, 0, at-2, at-1, "success"))
		}
		run.Steps = append(run.Steps, slotStep("review", i+1, 1, at, at+1, "approve"))
		round := roundRecord(slotPR, 1, fmt.Sprintf("%040x", i+1), at, store.ReviewVerdictApprove)
		if _, ok := run.RecordReviewRound(round); !ok {
			t.Fatal("the round was not recorded")
		}
	}
	c := reducedCycle(t, run)
	if h := newRoundHistory(c); h.total != total || h.details != store.MaxReviewRoundSummaries || c.Steps.ReviewRounds != total {
		t.Errorf("rounds = %d with %d details, stored %d", h.total, h.details, c.Steps.ReviewRounds)
	}
}

func TestTaskPageCountsUnmatchedRounds(t *testing.T) {
	r := roundsRun([]store.ReviewRound{roundRecord(slotPR, 2, slotNext, 20, "")},
		slotStep("review", 1, 1, 12, 14, "changes_requested"), slotStep("fix", 1, 1, 16, 18, "success"))
	for mode, page := range reviewedPages(t, r) {
		requireAll(t, mode, taskPage(t, page, "cycle-7"), ` · 2 review rounds · `, `<h3>Review rounds · 2</h3>`,
			`Review <span class="rail-count">×2</span>`, `<p class="cov partial">Details recorded for 1 of 2 rounds.</p>`)
	}
}

func TestOpenWorkWithoutAnExecution(t *testing.T) {
	record := func(round int, minute int, verdict string) store.ReviewRound {
		return roundRecord(slotPR, round, []string{slotHead, slotNext}[round-1], minute, verdict)
	}
	const changes = store.ReviewVerdictRequestChanges
	reviewed := func() store.RunSummary {
		return roundsRun([]store.ReviewRound{record(1, 12, changes), record(2, 20, "")},
			slotStep("review", 1, 1, 12, 15, "changes_requested"), slotStep("fix", 1, 1, 16, 18, "success"))
	}
	firstRound := func() store.RunSummary { return roundsRun([]store.ReviewRound{record(1, 12, "")}) }
	entered := func(move store.StageTransition) store.RunSummary {
		r := roundsRun([]store.ReviewRound{record(1, 12, changes)}, slotStep("review", 1, 1, 12, 15, "changes_requested"))
		r.StageTransitions = append(r.StageTransitions, slotMove(store.StageReviewing, "review", 12), move)
		return r
	}
	finish := func(r store.RunSummary, status store.Status) store.RunSummary {
		at := slotAt(22)
		r.Status, r.FinishedAt, r.UpdatedAt = status, &at, at
		return r
	}
	released := func(r store.RunSummary) store.RunSummary {
		r.SlotTransitions = []store.SlotTransition{{Time: slotAt(22)}}
		return r
	}
	retry := func() store.RunSummary {
		return roundsRun([]store.ReviewRound{record(1, 12, "")}, slotStep("review", 1, 1, 12, 15, store.StepStatusQuota))
	}
	superseded := func() store.RunSummary {
		r := retry()
		r.Steps = append(r.Steps, slotStep("fix", 1, 1, 16, 18, "success"))
		return r
	}
	repaired := entered(slotMove(store.StageFixing, "", 16))
	repaired.Steps = append(repaired.Steps, slotStep(store.StageIDConflictRepair, 1, 0, 16, 19, "success"))
	activeFix := entered(slotMove(store.StageFixing, "fix", 16))
	activeFix.ActiveStep = slotActiveStep("fix", 1, 1, 16)
	const (
		noVerdict = "no verdict/unknown"
		requested = "changes requested/changes_requested"
		inReview  = "in review/pending"
	)
	for name, c := range map[string]struct {
		run    store.RunSummary
		code   string
		review string
		agents string
		chip   string
	}{
		"the next round is open":                  {reviewed(), "11m/complete", "3m/complete+", "14m/complete+", inReview},
		"the first round is open":                 {firstRound(), "9m/complete", "/pending+", "9m/complete+", inReview},
		"an open round waits for a retry":         {retry(), "9m/complete", "3m/complete+", "12m/complete+", inReview},
		"an open round was left for a fix":        {superseded(), "11m/complete", "3m/complete", "14m/complete", noVerdict},
		"an interrupted task":                     {finish(reviewed(), store.StatusInterrupted), "11m/complete", "3m/partial", "14m/partial", noVerdict},
		"an escalated task":                       {finish(reviewed(), store.StatusEscalated), "11m/complete", "3m/partial", "14m/partial", noVerdict},
		"a failed task":                           {finish(reviewed(), store.StatusFailed), "11m/complete", "3m/partial", "14m/partial", noVerdict},
		"a task without a slot":                   {released(reviewed()), "11m/complete", "3m/partial", "14m/partial", noVerdict},
		"an interrupted task with one round":      {finish(firstRound(), store.StatusInterrupted), "9m/complete", "unknown/unknown", "9m/partial", noVerdict},
		"an interrupted retry":                    {finish(retry(), store.StatusInterrupted), "9m/complete", "3m/complete", "12m/complete", noVerdict},
		"a fix was entered":                       {entered(slotMove(store.StageFixing, "fix", 16)), "9m/complete+", "3m/complete", "12m/complete+", requested},
		"a conflict repair was entered":           {entered(slotMove(store.StageFixing, "", 16)), "9m/complete+", "3m/complete", "12m/complete+", requested},
		"a review was entered without a record":   {entered(slotMove(store.StageReviewing, "", 16)), "9m/complete", "3m/complete+", "12m/complete+", requested},
		"the pull request stage was entered":      {entered(slotMove(store.StagePublishingPR, "", 16)), "9m/complete", "3m/complete", "12m/complete", requested},
		"the entered repair has run":              {repaired, "12m/complete", "3m/complete", "15m/complete", requested},
		"the entered fix is active":               {activeFix, "9m/complete+", "3m/complete", "12m/complete+", requested},
		"a fix was entered before the task ended": {finish(entered(slotMove(store.StageFixing, "fix", 16)), store.StatusInterrupted), "9m/complete", "3m/complete", "12m/complete", requested},
	} {
		v := newTaskPage(reducedCycle(t, c.run))
		text := func(p timePartView) string {
			out := p.Text + "/" + p.State
			if p.Pending {
				out += "+"
			}
			return out
		}
		last := v.Reviews[len(v.Reviews)-1]
		got := []string{text(v.Time.Parts[0]), text(v.Time.Parts[1]), text(v.Time.Agents), text(v.Time.Worker), last.Label + "/" + last.Outcome}
		if want := []string{c.code, c.review, c.agents, c.agents, c.chip}; strings.Join(got, " | ") != strings.Join(want, " | ") {
			t.Errorf("%s:\n got %v\nwant %v", name, got, want)
		}
	}
	const pending, lost = ` · <span class="unknown" data-pending>duration and cost pending</span></p>`, ` · <span class="unknown">run not recorded</span></p>`
	for _, c := range []struct {
		run  store.RunSummary
		tile []string
		time string
	}{
		{reviewed(), []string{"in review</span>", pending, ">No verdict yet</span>"}, `Review <span class="complete">3m</span> <span class="unknown" data-pending>+ active pending</span>`},
		{finish(reviewed(), store.StatusInterrupted), []string{"no verdict</span>", lost, ">No verdict</span>"}, `Review <span class="partial">3m</span> <span class="cov">partial, other steps not recorded</span>`},
	} {
		pages := reviewedPages(t, c.run)
		if taskSection(t, pages["offline"]) != taskSection(t, pages["live"]) {
			t.Error("an open round differs between live and offline views")
		}
		for mode, page := range pages {
			article := taskPage(t, page, "cycle-7")
			requireAll(t, mode+" totals", taskBlock(t, article, "totals"), c.time)
			requireAll(t, mode+" tile", between(t, taskBlock(t, article, "reviews"), `<li class="task-tile" data-review-round="2"`, "</li>"), c.tile...)
		}
	}
}

func TestRoundTileCoversResumedRuns(t *testing.T) {
	const (
		changes = store.ReviewVerdictRequestChanges
		pending = ` · <span class="unknown" data-pending>duration and cost pending</span></p>`
	)
	record := roundRecord(slotPR, 1, slotHead, 12, "")
	interrupted := slotStep("review", 1, 1, 12, 15, store.StepStatusInterrupted)
	end := func(r store.RunSummary, status store.Status, stage store.Stage, minute int) store.RunSummary {
		at := slotAt(minute)
		r.Status, r.Stage, r.FinishedAt, r.UpdatedAt = status, stage, &at, at
		r.StageTransitions = append(r.StageTransitions, store.StageTransition{Time: at, Stage: stage, Outcome: status})
		return r
	}
	first := func(rounds []store.ReviewRound, steps ...store.Step) store.RunSummary {
		return end(roundsRun(rounds, steps...), store.StatusInterrupted, store.StageReviewing, 29)
	}
	resume := func(sequence, start int, active *store.Step, steps ...store.Step) store.RunSummary {
		r := roundsRun(nil)
		r.RunID, r.RunSequence, r.Kind, r.StartedAt = fmt.Sprintf("run-%d", 6+sequence), sequence, store.KindResume, slotAt(start)
		r.Steps, r.ActiveStep = steps, active
		r.StageTransitions = []store.StageTransition{slotMove(store.StagePreparingWorktree, "", start), slotMove(store.StageReviewing, "", start)}
		stages := map[string]store.Stage{"review": store.StageReviewing, "fix": store.StageFixing, store.StageIDConflictRepair: store.StageFixing}
		if active != nil {
			steps = append(steps[:len(steps):len(steps)], *active)
		}
		for _, s := range steps {
			r.StageTransitions = append(r.StageTransitions, store.StageTransition{Time: *s.StartedAt, Stage: stages[s.StageID], StageID: s.StageID, Attempt: s.Attempt, Outcome: store.StatusRunning})
		}
		return r
	}
	escalated := func() store.RunSummary {
		failed := record
		failed.Outcome, failed.Escalation = store.ReviewRoundFailed, store.ReviewEscalationTechnical
		return end(roundsRun([]store.ReviewRound{failed}, slotStep("review", 1, 1, 12, 15, store.StepStatusFailed)), store.StatusEscalated, store.StageEscalated, 29)
	}
	ready := func(r store.RunSummary) store.RunSummary {
		r.Stage = store.StageWaitingMerge
		r.StageTransitions = append(r.StageTransitions, slotMove(store.StagePublishingPR, "", 36),
			store.StageTransition{Time: slotAt(37), Stage: store.StageWaitingMerge, Reason: store.ReasonReady, Outcome: store.StatusRunning})
		return r
	}
	codex := func(s store.Step) store.Step {
		s.Provider, s.Model = "codex", "gpt-5"
		return s
	}
	approve := codex(slotStep("review", 1, 1, 32, 36, store.ReviewVerdictApprove))
	unmeasured := approve
	unmeasured.CostUSD = nil
	one := []store.ReviewRound{record}
	reached := func(head string, start, verdict int, result string) store.ReviewRound {
		at := slotAt(verdict)
		r := roundRecord(slotPR, 1, head, start, result)
		r.VerdictAt, r.UpdatedAt, r.Provider, r.Model = &at, at, "codex", "gpt-5"
		r.Findings, r.Files, r.Severities, r.ReviewURL = 2, 1, store.ReviewSeverities{Minor: 2}, slotPR+"#issuecomment-7"
		return r
	}
	recorded := func(r store.RunSummary, rounds ...store.ReviewRound) store.RunSummary {
		r.ReviewRounds = rounds
		return r
	}
	const unconfirmed = `<p><span class="unknown">Verdict not confirmed</span></p>`
	verdictTime := func(minute int) string {
		at := slotAt(minute).Format(time.RFC3339)
		return `data-verdict-at>verdict <time datetime="` + at + `">`
	}
	verdict := []string{"codex / gpt-5 · head ", "2 minor findings in 1 file", `href="` + slotPR + `#issuecomment-7"`}
	untimed := reached(slotHead, 31, 36, store.ReviewVerdictApprove)
	untimed.VerdictAt, untimed.ReviewURL = nil, ""
	const approved, requested, inReview, noVerdict = "approved/approved", "changes requested/changes_requested", "in review/pending", "no verdict/unknown"
	for name, c := range map[string]struct {
		runs   []store.RunSummary
		chip   string
		review string
		rounds string
		tile   []string
	}{
		"the resumed review is entered": {
			[]store.RunSummary{first(one, interrupted), resume(2, 30, nil)}, inReview, "3m/complete+", "1 of 1",
			[]string{` · 3m · <span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span> <span class="unknown" data-pending>+ active pending</span></p>`, ">No verdict yet</span>"}},
		"the resumed review runs": {
			[]store.RunSummary{first(one, interrupted), resume(2, 30, slotActiveStep("review", 1, 1, 32))}, inReview, "3m/complete+", "1 of 1",
			[]string{` · 2 executions · 1 running · 3m · cost <span class="partial" title="$0.5000">$0.50</span> <span class="cov">partial, 1/2 measured</span></p>`, ">No verdict yet</span>"}},
		"the first review of the round runs after the resume": {
			[]store.RunSummary{first(one), resume(2, 30, slotActiveStep("review", 1, 1, 32))}, inReview, "/pending+", "1 of 1", []string{` · 1 running` + pending}},
		"the resumed review waits for a retry": {
			[]store.RunSummary{first(one, interrupted), resume(2, 30, nil, slotStep("review", 1, 1, 32, 33, store.StepStatusQuota))}, inReview, "4m/complete+", "1 of 1",
			[]string{` · 2 executions · 4m · `}},
		"an older resume approved": {
			[]store.RunSummary{first(one, interrupted), ready(resume(2, 30, nil, approve))}, noVerdict, "7m/complete", "1 of 1",
			[]string{`reviewer <span class="unknown">unknown</span> · head `, ` · 2 executions · 7m · <span class="complete" title="$1.0000, 2 of 2 steps measured">$1.00</span></p>`, unconfirmed}},
		"an older resume approved without a cost": {
			[]store.RunSummary{first(one, interrupted), ready(resume(2, 30, nil, unmeasured))}, noVerdict, "7m/complete", "1 of 1",
			[]string{` · 2 executions · 7m · cost <span class="partial" title="$0.5000">$0.50</span> <span class="cov">partial, 1/2 measured</span></p>`}},
		"an older resume requested changes and the fix runs": {
			[]store.RunSummary{first(one, interrupted), resume(2, 30, slotActiveStep("fix", 1, 1, 37), codex(slotStep("review", 1, 1, 32, 36, store.StepStatusChangesRequested)))}, noVerdict, "7m/complete", "1 of 1",
			[]string{`reviewer <span class="unknown">unknown</span> · head `, "2 executions", unconfirmed, `<p class="task-facts" data-fix>fix · 1 running` + pending}},
		"the resumed review was interrupted again": {
			[]store.RunSummary{first(one, interrupted), end(resume(2, 30, nil, slotStep("review", 1, 1, 32, 34, store.StepStatusInterrupted)), store.StatusInterrupted, store.StageReviewing, 35)}, noVerdict, "5m/complete", "1 of 1",
			[]string{`reviewer <span class="unknown">unknown</span>`, ` · 2 executions · 5m · `, ">No verdict</span>"}},
		"the resumed review failed": {
			[]store.RunSummary{first(one, interrupted), end(resume(2, 30, nil, slotStep("review", 1, 1, 32, 34, store.StepStatusFailed)), store.StatusFailed, store.StageFailed, 35)}, noVerdict, "5m/complete", "1 of 1",
			[]string{` · 2 executions · <span class="is-failed">1 failed</span> · 5m · `, ">No verdict</span>"}},
		"the second resume runs after a failed one": {
			[]store.RunSummary{first(one, interrupted), end(resume(2, 30, nil, slotStep("review", 1, 1, 32, 34, store.StepStatusFailed)), store.StatusFailed, store.StageFailed, 35), resume(3, 40, slotActiveStep("review", 1, 1, 41))}, inReview, "5m/complete+", "1 of 1",
			[]string{` · 3 executions · <span class="is-failed">1 failed</span> · 1 running · 5m · cost <span class="partial" title="$1.0000">$1.00</span> <span class="cov">partial, 2/3 measured</span></p>`}},
		"an older second resume approved": {
			[]store.RunSummary{first(one, interrupted), end(resume(2, 30, nil, slotStep("review", 1, 1, 32, 34, store.StepStatusInterrupted)), store.StatusInterrupted, store.StageReviewing, 35), ready(resume(3, 40, nil, codex(slotStep("review", 1, 1, 41, 45, store.ReviewVerdictApprove))))}, noVerdict, "9m/complete", "1 of 1",
			[]string{`reviewer <span class="unknown">unknown</span> · head `, unconfirmed, ` · 3 executions · 9m · <span class="complete" title="$1.5000, 3 of 3 steps measured">$1.50</span></p>`}},
		"an escalated review runs again": {
			[]store.RunSummary{escalated(), resume(2, 30, slotActiveStep("review", 1, 1, 32))}, inReview, "3m/complete+", "1 of 1",
			[]string{` · 2 executions · <span class="is-failed">1 failed</span> · 1 running · 3m · `, "Escalation: technical"}},
		"an escalated review approved by an older resume": {
			[]store.RunSummary{escalated(), ready(resume(2, 30, nil, approve))}, "review failed/failed", "7m/complete", "1 of 1", []string{unconfirmed}},
		"the resumed review approved": {
			[]store.RunSummary{first(one, interrupted), ready(recorded(resume(2, 30, nil, approve), reached(slotHead, 31, 36, store.ReviewVerdictApprove)))}, approved, "7m/complete", "1 of 1", append([]string{verdictTime(36)}, verdict...)},
		"the escalated review approved after the resume": {
			[]store.RunSummary{escalated(), ready(recorded(resume(2, 30, nil, approve), reached(slotHead, 31, 36, store.ReviewVerdictApprove)))}, approved, "7m/complete", "1 of 1", append([]string{verdictTime(36)}, verdict...)},
		"the second resume approved": {
			[]store.RunSummary{first(one, interrupted), end(recorded(resume(2, 30, nil, slotStep("review", 1, 1, 32, 34, store.StepStatusInterrupted)), roundRecord(slotPR, 1, slotHead, 31, "")), store.StatusInterrupted, store.StageReviewing, 35),
				ready(recorded(resume(3, 40, nil, codex(slotStep("review", 1, 1, 41, 45, store.ReviewVerdictApprove))), reached(slotHead, 40, 45, store.ReviewVerdictApprove)))}, approved, "9m/complete", "1 of 1", append([]string{" · 3 executions · ", verdictTime(45)}, verdict...)},
		"the resumed review requested changes and the fix runs": {
			[]store.RunSummary{first(one, interrupted), recorded(resume(2, 30, slotActiveStep("fix", 1, 1, 37), codex(slotStep("review", 1, 1, 32, 36, store.StepStatusChangesRequested))), reached(slotHead, 31, 36, changes))}, requested, "7m/complete", "1 of 1",
			append([]string{"2 executions", verdictTime(36), `<p class="task-facts" data-fix>fix · 1 running` + pending}, verdict...)},
		"a recorded verdict without a time": {
			[]store.RunSummary{first(one, interrupted), ready(recorded(resume(2, 30, nil, approve), untimed))}, approved, "7m/complete", "1 of 1",
			append([]string{`data-verdict-at>verdict <span class="unknown">unknown</span></p>`}, verdict[:2]...)},
		"the checkout verification discarded the approval": {
			[]store.RunSummary{first(one, interrupted), end(recorded(resume(2, 30, nil, approve), roundRecord(slotPR, 1, slotHead, 31, "")), store.StatusFailed, store.StageFailed, 37)}, noVerdict, "7m/complete", "1 of 1",
			[]string{" · 2 executions · ", unconfirmed}},
		"the resumed review ran on a repaired head": {
			[]store.RunSummary{first(one, interrupted, slotStep(store.StageIDConflictRepair, 1, 0, 16, 18, "success")), ready(recorded(resume(2, 30, nil, approve), reached(slotNext, 31, 36, store.ReviewVerdictApprove)))}, noVerdict, "7m/complete", "2 of 2",
			[]string{">No verdict</span>"}},
		"an interrupted fix runs again and the next round has no record": {
			[]store.RunSummary{first([]store.ReviewRound{roundRecord(slotPR, 1, slotHead, 12, changes)}, slotStep("review", 1, 1, 12, 15, changes), slotStep("fix", 1, 1, 16, 18, store.StepStatusInterrupted)),
				resume(2, 30, slotActiveStep("review", 1, 2, 36), slotStep("fix", 1, 1, 31, 35, "success"))}, requested, "3m/complete+", "1 of 2",
			[]string{` · 3m · <span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span></p>`, ">No findings</span>", `data-fix>fix · 2 executions · 6m · <span class="complete" title="$1.0000, 2 of 2 steps measured">$1.00</span></p>`}},
		"a repair moved the resumed round to a new head": {
			[]store.RunSummary{first(one, interrupted), ready(resume(2, 30, nil, slotStep(store.StageIDConflictRepair, 1, 0, 30, 31, "success"), approve))}, noVerdict, "7m/complete", "1 of 2",
			[]string{` · 3m · <span class="complete" title="$0.5000, 1 of 1 step measured">$0.50</span></p>`, ">No verdict</span>"}},
	} {
		snap := groupedSnapshot(slotAt(60), c.runs)
		cycle, _ := snap.Tasks.Cycle("cycle-7")
		v := newTaskPage(cycle)
		review := v.Time.Parts[1]
		got := []string{v.Reviews[0].Label + "/" + v.Reviews[0].Outcome, review.Text + "/" + review.State, fmt.Sprintf("%d of %d", v.RoundDetails, v.Rounds)}
		if review.Pending {
			got[1] += "+"
		}
		if want := []string{c.chip, c.review, c.rounds}; strings.Join(got, " | ") != strings.Join(want, " | ") {
			t.Errorf("%s:\n got %v\nwant %v", name, got, want)
		}
		pages := slotPages(t, 1, snap)
		if taskSection(t, pages["offline"]) != taskSection(t, pages["live"]) {
			t.Errorf("%s: live and offline views differ", name)
		}
		article := taskPage(t, pages["offline"], "cycle-7")
		tile := between(t, taskBlock(t, article, "reviews"), `<li class="task-tile" data-review-round="1"`, "</li>")
		requireAll(t, name, tile, c.tile...)
		times := between(t, article, `<tr data-round-times="1">`, "</tr>")
		if v.Reviews[0].Verdict == "" && strings.Contains(tile, "data-verdict-at") {
			t.Errorf("%s: the tile shows a verdict time without a verdict: %s", name, tile)
		}
		if v.Reviews[0].Unaccepted {
			for _, outcome := range []string{"approved", "changes requested", "No findings", "codex"} {
				if strings.Contains(tile, outcome) {
					t.Errorf("%s: the tile shows %q for a verdict no record confirms: %s", name, outcome, tile)
				}
			}
			requireAll(t, name+" times", times, `<span class="cov">no verdict</span>`)
		}
		if v.Reviews[0].ReviewURL != "" && (!strings.Contains(times, v.Reviews[0].VerdictAt.ISO) || v.Reviews[0].VerdictAt.ISO == "") {
			t.Errorf("%s: the verdict time is missing: %s", name, times)
		}
	}
}

func TestResumeOfAnEvictedRoundKeepsOtherTiles(t *testing.T) {
	run := roundsRun(nil)
	total := store.MaxReviewRoundSummaries + 1
	for i := 0; i < total; i++ {
		at := 12 + i*4
		run.Steps = append(run.Steps, slotStep(store.StageIDConflictRepair, i+1, 0, at-2, at-1, "success"), slotStep("review", i+1, 1, at, at+1, store.StepStatusInterrupted))
		if _, ok := run.RecordReviewRound(roundRecord(slotPR, 1, fmt.Sprintf("%040x", i+1), at, "")); !ok {
			t.Fatal("the round was not recorded")
		}
	}
	end := 12 + total*4
	at := slotAt(end)
	run.Status, run.FinishedAt, run.UpdatedAt = store.StatusInterrupted, &at, at
	resumed := run
	resumed.RunID, resumed.RunSequence, resumed.Kind, resumed.StartedAt, resumed.UpdatedAt = "run-8", 2, store.KindResume, at, slotAt(end+5)
	resumed.ReviewRounds, resumed.StageTransitions = nil, nil
	resumed.Steps = []store.Step{slotStep("review", 1, 1, end+1, end+3, store.ReviewVerdictApprove)}
	v := newTaskPage(reducedCycle(t, run, resumed))
	if v.Rounds != total || v.RoundDetails != total-1 || len(v.Reviews) != total-1 {
		t.Fatalf("rounds = %d with %d details and %d tiles", v.Rounds, v.RoundDetails, len(v.Reviews))
	}
	for i, r := range v.Reviews {
		want, last := 1, i == len(v.Reviews)-1
		if last {
			want = 2
		}
		if r.Review.Executions != want || r.Label != "no verdict" || r.Unaccepted != last {
			t.Errorf("tile %d = %d executions, %s", i, r.Review.Executions, r.Label)
		}
	}
	run.ReviewRounds = []store.ReviewRound{roundRecord(slotPR, 2, slotNext, 11, store.ReviewVerdictApprove)}
	for _, r := range newTaskPage(reducedCycle(t, run, resumed)).Reviews {
		if r.Review.Executions != 0 || r.Label != "approved" || r.Unaccepted {
			t.Errorf("a tile took the executions of a round whose record is gone: %+v", r)
		}
	}
}

func TestTaskRecordsMatchTaskPage(t *testing.T) {
	for _, verdict := range []string{"", store.ReviewVerdictRequestChanges} {
		t.Run("first_verdict="+verdict, func(t *testing.T) {
			s, err := store.Open(t.TempDir(), "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			first := roundsRun([]store.ReviewRound{roundRecord(slotPR, 1, slotHead, 12, verdict)},
				slotStep("review", 1, 1, 12, 14, "error"), slotStep("review", 2, 1, 15, 17, "error"))
			first.Status, first.FinishedAt = store.StatusInterrupted, ptr(slotAt(18))
			first.Steps[0].InputTokens = ptr(int64(45))
			second := roundsRun([]store.ReviewRound{roundRecord(slotPR, 2, slotNext, 30, "")})
			second.Kind, second.RunID, second.RunSequence, second.StartedAt = store.KindResume, "run-8", 2, slotAt(20)
			second.Status, second.FinishedAt = store.StatusFailed, ptr(slotAt(31))
			second.Steps = []store.Step{slotStep("review", 1, 1, 20, 23, "approve"), slotStep("fix", 1, 1, 24, 29, "success")}
			second.Steps[1].OutputTokens = ptr(int64(7))
			for _, run := range []store.RunSummary{first, second} {
				if _, err := s.StartRun(run, run.StartedAt); err != nil {
					t.Fatal(err)
				}
			}
			recovered, err := s.Recover(slotAt(60))
			if err != nil {
				t.Fatal(err)
			}
			w, err := store.NewWriter(s, recovered, store.WriterOptions{Now: func() time.Time { return slotAt(60) }})
			if err != nil {
				t.Fatal(err)
			}
			accepted := w.SettleCycle(first.CycleID, store.DeliveryEvidence{Kind: store.DeliveryMerged, At: slotAt(40), PRURL: slotPR, HeadSHA: slotNext})
			if err := w.Close(context.Background()); err != nil || !accepted {
				t.Fatalf("settlement accepted = %v, close = %v", accepted, err)
			}
			file, err := store.ReadTasks(s.TasksPath())
			if err != nil || len(file.Tasks) != 1 {
				t.Fatalf("tasks = %+v, %v", file, err)
			}
			cycle, ok := w.Snapshot().Tasks.Cycle(first.CycleID)
			if !ok {
				t.Fatal("task missing from dashboard")
			}
			page, got := newTaskPage(cycle), file.Tasks[0]
			if got.CycleID != page.CycleID || got.Reason != store.DeliveryMerged || !got.EndedAt.Equal(slotAt(40)) || got.ReviewRounds != 2 || got.ReviewRounds != page.Rounds ||
				got.FirstVerdict != verdict || !reflect.DeepEqual(got.Usage, cycle.Usage) || !reflect.DeepEqual(newTaskTokens(got.Usage), page.Tokens) ||
				!reflect.DeepEqual(compactCost(costMetric(got.Usage.CostUSD), got.Usage.CostUSD.Total), page.Cost) {
				t.Fatalf("record = %+v, page rounds = %d, usage = %+v", got, page.Rounds, cycle.Usage)
			}
		})
	}
}
