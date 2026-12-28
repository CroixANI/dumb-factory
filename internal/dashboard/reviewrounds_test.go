package dashboard

import (
	"fmt"
	"strings"
	"testing"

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
