package hub

import (
	"strconv"

	"dumb-factory/internal/stats"
)

const costNote = "Cost is the amount that the provider reported. It can differ from the bill of a subscription."

func (b statisticsBuilder) details(current, previous stats.Period) []foldView {
	changes, changeBar := b.changes(current.Changes, previous.Changes)
	return []foldView{
		{
			Key: "outcomes", Title: "Finished tasks", Table: b.outcomes(current, previous),
			Summary: strconv.Itoa(current.Delivered.Count) + " delivered · " + strconv.Itoa(current.Unmerged.Count) + " ended without a merge",
			Notes:   []string{"A task counts in the period in which it ended, with all its runs."},
		},
		{
			Key: "work", Title: "All agent work", Table: b.work(current.Work), Summary: workSummary(current.Work),
			Empty: "No agent step finished in this period.",
			Notes: []string{"Every agent step that finished in the period, also of release archives and of unfinished and failed tasks. It does not add up to the delivered tasks. " + costNote},
		},
		{
			Key: "limits", Title: "Use of weekly limits", Table: b.limits(current.Limits), Summary: limitsSummary(current.Limits),
			Empty: "No weekly limit was recorded in this period.",
			Notes: []string{"A lower bound in percentage points of the limit. It assumes one account per provider and includes use outside the factories."},
		},
		testsFold(b.tests(current, previous), current.TestTime),
		{
			Key: "changes", Title: "Changed lines", Table: changes, Bar: changeBar, Summary: changesSummary(current.Changes),
			Notes: []string{"Added and deleted lines of the delivered tasks. Lines measure neither effort nor time."},
		},
		b.tasksFold("expensive", "Most expensive delivered tasks", current.MostExpensive, func(t stats.Task) string { return valueFigure(costText, t.CostUSD).Value }),
		b.tasksFold("slowest", "Slowest delivered tasks", current.Slowest, func(t stats.Task) string { return valueFigure(secondsText, durationSeconds(t.Elapsed)).Value }),
	}
}

func workSummary(work []stats.AgentWork) string {
	var steps int
	var cost float64
	var known bool
	for _, a := range work {
		if a.Steps != nil {
			steps += *a.Steps
		}
		if a.CostUSD.Total != nil {
			known = true
			cost += *a.CostUSD.Total
		}
	}
	text := count(steps, "step", "steps")
	switch {
	case steps == 0:
		return text
	case known:
		return text + " · " + costText(cost) + " reported"
	default:
		return text + " · cost unknown"
	}
}

func limitsSummary(limits []stats.WeeklyLimit) string {
	switch sorted := byObservedUse(limits); {
	case len(sorted) == 0:
		return "no data"
	case sorted[0].Points == nil:
		return "unknown"
	default:
		return limitName(sorted[0]) + " " + observedPointsText(*sorted[0].Points) + " · lower bound"
	}
}

func testsFold(table tableView, tests stats.Figure) foldView {
	fold := foldView{Key: "tests", Title: "Test time", Table: table, Summary: figureText(shareText, tests)}
	if tests.Value != nil {
		fold.Summary += " of coding and fix time"
		if tests.Counted < tests.Total {
			fold.Summary, fold.Tone = fold.Summary+" · partial", "bad"
		}
	}
	return fold
}

func changesSummary(changes stats.ChangeMix) string {
	text := figureText(shareText, changes.Code)
	if changes.Code.Value != nil {
		text += " code"
	}
	return text + " · " + strconv.Itoa(changes.Code.Counted) + " of " + tasksSample.count(changes.Code.Total) + " measured"
}

func (b statisticsBuilder) tasksFold(key, title string, tasks []stats.Task, value func(stats.Task) string) foldView {
	fold := foldView{Key: key, Title: title, Table: b.tasks(key, "Task", tasks), Empty: "No delivered task with a known value in this period.", Summary: "no data"}
	if len(tasks) > 0 {
		fold.Summary = value(tasks[0])
		if number := tasks[0].IssueNumber; number > 0 {
			fold.Summary = "#" + strconv.Itoa(number) + " · " + fold.Summary
		}
	}
	return fold
}
