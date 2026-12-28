package dashboard

import (
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

func TestExactCountGroupsDigits(t *testing.T) {
	for n, want := range map[int64]string{0: "", 999: "", 1000: "1,000", 26500007: "26,500,007", 270768051: "270,768,051"} {
		if got := exactCount(n); got != want {
			t.Errorf("exactCount(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestTrendTooltipsStartWithATokenCountBelowOneThousand(t *testing.T) {
	run := cycleRun("r-1", "cycle-1", 1, slotAt(0), store.StatusSucceeded)
	input, output := int64(150), int64(15)
	run.Steps[0].InputTokens, run.Steps[0].OutputTokens = &input, &output
	snap := groupedSnapshot(slotAt(60), []store.RunSummary{run})
	const title = ` title="165, input and output each measured on 1 of 1 step"`
	for mode, page := range historyPages(t, snap) {
		trend := dashboardSection(t, page, "trend")
		requireAll(t, mode+" trend", trend, `class="trend-value mono complete"`+title, `data-state="complete"`+title)
		if strings.Contains(trend, `title=", `) {
			t.Errorf("%s: a trend tooltip starts without a value", mode)
		}
	}
}

func TestTokenCountsAreShortWithTheExactValueInTheTooltip(t *testing.T) {
	run := cycleRun("r-1", "cycle-1", 1, slotAt(0), store.StatusSucceeded)
	input, output := int64(270768051), int64(2054329)
	run.Steps[0].InputTokens, run.Steps[0].OutputTokens = &input, &output
	snap := groupedSnapshot(slotAt(60), []store.RunSummary{run})
	const breakdown = ` title="Cost $0.1000, measured on 1 of 1 step; input tokens 270,768,051, measured on 1 of 1 step; output tokens 2,054,329, measured on 1 of 1 step">1 step · `
	const in, out = ` title="270,768,051">271M`, ` title="2,054,329">2.05M`
	for mode, page := range historyPages(t, snap) {
		for name, block := range map[string]string{
			"today":      dashboardSection(t, page, "today"),
			"usage keys": dashboardSection(t, page, "usage-keys"),
			"totals":     dashboardSection(t, page, "summary"),
			"task usage": dashboardSection(t, page, "task-usage"),
			"task page":  taskPage(t, page, "cycle-1"),
		} {
			requireAll(t, mode+" "+name, block, in, out)
		}
		requireAll(t, mode+" trend", dashboardSection(t, page, "trend"), ` title="272,822,380, input and output each measured on 1 of 1 step"`, "273M</span>")
		requireAll(t, mode+" breakdown", dashboardSection(t, page, "usage"), breakdown, "271M in · 2.05M out")
		if strings.Contains(page, ">270768051<") || strings.Contains(page, ">2054329<") {
			t.Errorf("%s: a token count is still shown in full", mode)
		}
	}
}
