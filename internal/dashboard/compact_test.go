package dashboard

import (
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

func TestCompactCost(t *testing.T) {
	for usd, want := range map[float64]string{0: "$0.00", 0.0004: "<$0.01", 0.01: "$0.01", 4.87: "$4.87", 999.994: "$999.99", 999.995: "$1000", 1234.567: "$1235", 9999.5: "$10K", 306171.5: "$306K", 2410000: "$2.41M"} {
		if got := compactCost(usd); got != want {
			t.Errorf("compactCost(%v) = %q, want %q", usd, got, want)
		}
	}
}

func TestCompactCountKeepsThreeSignificantDigits(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0", 950: "950", 999: "999", 1000: "1K", 1500: "1.5K", 9949: "9.95K", 9999: "10K", 99960: "100K", 186400: "186K",
		978984: "979K", 999499: "999K", 999500: "1M", 2054329: "2.05M", 26500000: "26.5M", 270768051: "271M", 481769294: "482M",
		999499999: "999M", 999500000: "1B", 3120000000: "3.12B", 4200000000000: "4200B",
	} {
		if got := compactCount(n); got != want {
			t.Errorf("compactCount(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestExactCountGroupsDigits(t *testing.T) {
	for n, want := range map[int64]string{0: "", 999: "", 1000: "1,000", 26500007: "26,500,007", 270768051: "270,768,051"} {
		if got := exactCount(n); got != want {
			t.Errorf("exactCount(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestTokenCountsAreShortWithTheExactValueInTheTooltip(t *testing.T) {
	run := cycleRun("r-1", "cycle-1", 1, slotAt(0), store.StatusSucceeded)
	input, output := int64(270768051), int64(2054329)
	run.Steps[0].InputTokens, run.Steps[0].OutputTokens = &input, &output
	snap := groupedSnapshot(slotAt(60), []store.RunSummary{run})
	const in, out = ` title="270,768,051">271M`, ` title="2,054,329">2.05M`
	for mode, page := range historyPages(t, snap) {
		for name, block := range map[string]string{
			"today":      dashboardSection(t, page, "today"),
			"breakdown":  dashboardSection(t, page, "usage"),
			"totals":     dashboardSection(t, page, "summary"),
			"task usage": dashboardSection(t, page, "task-usage"),
			"history":    dashboardSection(t, page, "history"),
			"task page":  taskPage(t, page, "cycle-1"),
		} {
			requireAll(t, mode+" "+name, block, in, out)
		}
		requireAll(t, mode+" trend", dashboardSection(t, page, "trend"), ` title="272,822,380">273M`)
		if strings.Contains(page, ">270768051<") || strings.Contains(page, ">2054329<") {
			t.Errorf("%s: a token count is still shown in full", mode)
		}
	}
}
