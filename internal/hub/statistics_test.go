package hub

import (
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func statisticsPageOf(t *testing.T, s http.Handler, query string) string {
	t.Helper()
	rec := request(s, http.MethodGet, StatisticsPath+query)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d: %s", query, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func statisticsVersion(t *testing.T, s http.Handler, query string) statisticsStatus {
	t.Helper()
	var status statisticsStatus
	rec := request(s, http.MethodGet, statisticsStatusPath+query)
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status %s = %d, %v", query, rec.Code, err)
	}
	return status
}

func tile(t *testing.T, page, key string) string {
	t.Helper()
	markup, _, _ := strings.Cut(block(t, page, `data-tile="`+key+`">`, "</section>"), `<div class="tile"`)
	return plainText(markup)
}

func tableRow(t *testing.T, page, table, key string) string {
	t.Helper()
	markup := block(t, page, `data-table="`+table+`">`, "</table>")
	return plainText(block(t, markup, `data-row="`+key+`"`, "</tr>"))
}

func slotShareOf(t *testing.T, page, key string) string {
	t.Helper()
	return plainText(block(t, page, `<li data-slot-share="`+key+`">`, "</li>"))
}

func requireNone(t *testing.T, name, text string, unwanted ...string) {
	t.Helper()
	for _, part := range unwanted {
		if strings.Contains(text, part) {
			t.Errorf("%s contains %q:\n%s", name, part, text)
		}
	}
}

func TestStatisticsAnswerLikeTheOverview(t *testing.T) {
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	s.Publish(snapshot(activeRepository("o/r")))
	for path, like := range map[string]string{StatisticsPath: "/", statisticsStatusPath: OverviewPath} {
		get, head, overview := request(s, http.MethodGet, path), request(s, http.MethodHead, path), request(s, http.MethodGet, like)
		for name := range overview.Header() {
			want := overview.Header().Get(name)
			if name == "Content-Length" {
				want = strconv.Itoa(get.Body.Len())
			}
			if get.Header().Get(name) != want || head.Header().Get(name) != want {
				t.Errorf("%s %s = %q and %q for HEAD, want %q", path, name, get.Header().Get(name), head.Header().Get(name), want)
			}
		}
		if get.Code != http.StatusOK || head.Code != http.StatusOK || get.Body.Len() == 0 || head.Body.Len() != 0 || len(get.Header()) != len(overview.Header()) {
			t.Errorf("%s: GET %d, HEAD %d with %d bytes, headers %v", path, get.Code, head.Code, head.Body.Len(), get.Header())
		}
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
			if rec := request(s, method, path); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("%s %s = %d", method, path, rec.Code)
			}
		}
	}
	for _, path := range []string{StatisticsPath + "/", StatisticsPath + "/x", statisticsStatusPath + "/"} {
		if rec := request(s, http.MethodGet, path); rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", path, rec.Code)
		}
	}
}

func TestStatisticsAndOverviewStartIndependently(t *testing.T) {
	s := newStatisticsServer(t, Schedule{})
	s.Publish(snapshot(activeRepository("o/r")))
	for path, want := range map[string]int{"/": 200, OverviewPath: 200, StatisticsPath: 503, statisticsStatusPath: 503} {
		if rec := request(s, http.MethodGet, path); rec.Code != want {
			t.Errorf("before the first statistics %s = %d, want %d", path, rec.Code, want)
		}
	}
	s = newStatisticsServer(t, Schedule{}, recorded("o/r"))
	for path, want := range map[string]int{"/": 503, OverviewPath: 503, StatisticsPath: 200, statisticsStatusPath: 200} {
		if rec := request(s, http.MethodGet, path); rec.Code != want {
			t.Errorf("before the first overview %s = %d, want %d", path, rec.Code, want)
		}
	}
}

func chosenRepository(t *testing.T, page string) string {
	t.Helper()
	chosen := regexp.MustCompile(`<option value="[^"]*" selected(?: disabled)?>([^<]*)</option>`).FindAllStringSubmatch(page, -1)
	if len(chosen) != 1 {
		t.Fatalf("%d repositories are chosen, want 1", len(chosen))
	}
	return chosen[0][1]
}

func TestAddressKeepsPeriodAndRepository(t *testing.T) {
	a := recorded("o/a", delivered(1, now, time.Hour, 2), delivered(2, now.AddDate(0, 0, -20), time.Hour, 4))
	b := recorded("o/b", delivered(3, now, time.Hour, 10))
	s := newStatisticsServer(t, Schedule{}, a, b)
	for query, tc := range map[string]struct {
		days, repository, cost, counted string
	}{
		"":                               {"7", "all", "$6.00", "2 of 2 contribute"},
		"?days=7":                        {"7", "all", "$6.00", "2 of 2 contribute"},
		"?days=30":                       {"30", "all", "$4.00", "2 of 2 contribute"},
		"?repository=o/a":                {"7", "o/a", "$2.00", "1 of 1 contributes"},
		"?days=30&repository=o%2Fa":      {"30", "o/a", "$3.00", "1 of 1 contributes"},
		"?x=<b>&days=30&repository=O/A&": {"30", "o/a", "$3.00", "1 of 1 contributes"},
		"?days=30&days=7&repository=":    {"30", "all", "$4.00", "2 of 2 contribute"},
	} {
		page := statisticsPageOf(t, s, query)
		selected := block(t, page, `<section id="selection"`, "</section>")
		requireAll(t, query, selected, `id="period-`+tc.days+`"`)
		if got := plainText(block(t, selected, ` aria-current="true">`, "</a>")); got != tc.days+" days" {
			t.Errorf("%s selects %q", query, got)
		}
		requireAll(t, query, plainText(selected), "quiet hours off")
		if got := chosenRepository(t, page); got != strings.Replace(tc.repository, "all", "All (2)", 1) {
			t.Errorf("%s chooses %q", query, got)
		}
		requireAll(t, query, plainText(page), "Repositories · "+tc.counted)
		requireAll(t, query, tile(t, page, "cost"), "Cost per task "+tc.cost)
		requireNone(t, query, page, "data-notice", "<b>")
		if again := statisticsPageOf(t, s, query); again != page {
			t.Errorf("%s changes after a reload", query)
		}
	}
	selected := block(t, statisticsPageOf(t, s, "?days=30&repository=o/a"), `<section id="selection"`, "</section>")
	requireAll(t, "links", html.UnescapeString(selected), `href="statistics?days=7&repository=o%2Fa"`, `href="statistics?days=30&repository=o%2Fa" aria-current="true"`, `data-days="30"`, `<option value="">All (2)</option>`, `<option value="o/a" selected>o/a</option>`)
	requireAll(t, "7 days", plainText(statisticsPageOf(t, s, "")), "Dec 21 – Dec 27 · vs Dec 14 – Dec 20 · quiet hours off")
	requireAll(t, "row link", html.UnescapeString(statisticsPageOf(t, s, "?days=30")), `<a id="row-o/b" href="statistics?days=30&repository=o%2Fb">o/b</a>`)
}

func TestUnknownSelectionIsNamedWithoutItsInput(t *testing.T) {
	s := newStatisticsServer(t, Schedule{}, recorded("o/r", delivered(1, now, time.Hour, 2)))
	for _, days := range []string{"14", "0", "-7", "07", "7 ", "abc-evil", "99999999999999999999"} {
		page := statisticsPageOf(t, s, "?days="+url.QueryEscape(days))
		requireAll(t, days, page, `data-notice="period"`, `id="period-7" href="statistics?days=7" aria-current="true"`)
		requireAll(t, days, tile(t, page, "cost"), "$2.00")
		requireNone(t, days, page, "abc-evil", "99999999999999999999")
	}
	for _, name := range []string{"o/evil-name", `"><script>evil-name`, "o", "/", "%zz"} {
		page := statisticsPageOf(t, s, "?repository="+url.QueryEscape(name))
		requireAll(t, name, page, `data-notice="repository"`, `id="repository-all" href="statistics?days=7"`)
		requireNone(t, name, page, "evil-name", `data-tile=`, `data-table=`)
	}
}

func TestMalformedAddressShowsNoFigures(t *testing.T) {
	s := newStatisticsServer(t, Schedule{}, recorded("o/r", delivered(1, now, time.Hour, 2)), recorded("o/x", delivered(2, now, time.Hour, 4)))
	usable := statisticsVersion(t, s, "").Version
	for query, want := range map[string]struct{ days, repository string }{
		"?repository=o%zz":              {"7", "not readable"},
		"?days=30&repository=o%zz":      {"30", "not readable"},
		"?days=30%zz":                   {"7", "not readable"},
		"?repository=o/r&days=30%zz":    {"7", "not readable"},
		"?repository%zz=o/r":            {"7", "not readable"},
		"?days=30;repository=o/r":       {"7", "not readable"},
		"?repository=o/none&days=30%zz": {"7", "not listed"},
	} {
		page := statisticsPageOf(t, s, query)
		requireAll(t, query, page, `data-notice="address"`, `id="repository-all" href="statistics?days=`+want.days+`"`)
		if got := chosenRepository(t, page); got != want.repository {
			t.Errorf("%s chooses %q, want %q", query, got, want.repository)
		}
		if selected := plainText(block(t, page, ` aria-current="true">`, "</a>")); selected != want.days+" days" {
			t.Errorf("%s selects %q", query, selected)
		}
		requireNone(t, query, page, "zz", "data-tile=", "data-table=", "data-counted", "$2.00", "$4.00", "$6.00")
		status := statisticsVersion(t, s, query)
		requireAll(t, query, page, `data-version="`+status.Version+`"`)
		if status.Version == usable {
			t.Errorf("%s has the version of all repositories", query)
		}
	}
}

func TestStatisticsSectionsFollowTheDesign(t *testing.T) {
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, fullStatistics()...), "")
	last := -1
	for _, part := range []string{
		`<section id="signals"`, `data-table="checks"`, `data-tile="cost"`, `data-tile="delivery"`, `data-tile="approvals"`, `data-tile="rounds"`, `data-tile="working"`,
		`data-table="phases"`, `data-table="slots"`, `data-table="repositories"`, `data-table="outcomes"`, `data-table="work"`, `data-table="limits"`,
		`data-table="tests"`, `data-table="changes"`, `data-table="expensive"`, `data-table="slowest"`,
	} {
		at := strings.Index(page, part)
		if at <= last {
			t.Errorf("%s is missing or out of order", part)
		}
		last = at
	}
	for _, id := range regexp.MustCompile(`aria-labelledby="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		if strings.Count(page, ` id="`+id[1]+`"`) != 1 {
			t.Errorf("label %s does not name one element", id[1])
		}
	}
	seen := map[string]bool{}
	for _, id := range regexp.MustCompile(`\sid="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		if seen[id[1]] {
			t.Errorf("the ID %q repeats", id[1])
		}
		seen[id[1]] = true
	}
	text := plainText(block(t, page, `<main id="view"`, "</main>"))
	requireAll(t, "page", text, "Delivered tasks", "All agent work",
		"Cost is the amount that the provider reported. It can differ from the bill of a subscription.",
		"A lower bound in percentage points of the limit. It assumes one account per provider and includes use outside the factories.",
		"Lines measure neither effort nor time.", "Repositories · 2 of 4 contribute")
	requireAll(t, "page", text, "Signals")
	requireNone(t, "page", strings.ToLower(text), "statistics.md")
}

func TestFiguresShowCoverageAndChanges(t *testing.T) {
	current, previous := now.Add(-time.Hour), now.AddDate(0, 0, -8)
	reviewed := func(task store.TaskRecord, rounds int, verdict string) store.TaskRecord {
		task.ReviewRounds, task.FirstVerdict = rounds, verdict
		return task
	}
	unknownCost := delivered(3, current, 5*time.Hour, 0)
	unknownCost.Usage.CostUSD = store.Metric[float64]{Total: ptr(50.0), Measured: 1, Eligible: 3}
	closed := delivered(6, current, time.Hour, 3)
	closed.Reason, closed.Status = store.DeliveryClosed, store.TaskFailed
	r := recorded("o/r",
		reviewed(delivered(1, current, time.Hour, 8), 1, store.ReviewVerdictApprove),
		reviewed(delivered(2, current, 3*time.Hour, 8), 2, store.ReviewVerdictRequestChanges),
		unknownCost,
		reviewed(delivered(4, previous, 3*time.Hour, 5), 1, store.ReviewVerdictApprove),
		reviewed(delivered(5, previous, 3*time.Hour, 5), 1, store.ReviewVerdictApprove), closed)
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, r), "")
	for key, want := range map[string]string{
		"cost":      "Cost per task $8.00 p90 $8.00 ▲ +60% from $5.00 known for 2 of 3 tasks · 2 before",
		"delivery":  "Delivery time 3h 0m p90 5h 0m = no change from 3h 0m 3 tasks · 2 before",
		"approvals": "First-round approvals 50% ▼ −50 points from 100% · signal below 75% 2 reviewed tasks · 2 before",
		"rounds":    "Review rounds 1.5 per reviewed task ▲ +50% from 1.0 2 reviewed tasks · 2 before",
		"working":   "Working share unknown of slot time recorded in 0 of 155 repository hours",
	} {
		if got := tile(t, page, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	requireAll(t, "delivered", tableRow(t, page, "outcomes", "delivered"), "Tasks 3 ", "Reported cost $16.00 · 2/3 known for 2 of 3 tasks", "Tokens 3.78M ", "Tokens per task 1.26M")
	requireAll(t, "unmerged", tableRow(t, page, "outcomes", "unmerged"), "Tasks 1 ", "Reported cost $3.00 ", "Tokens 1.26M ", "not calculated")
	if row := tableRow(t, page, "outcomes", "unmerged"); strings.Contains(row, "from") || strings.Contains(row, "comparison") {
		t.Errorf("a sum is compared: %s", row)
	}
	requireAll(t, "phase", tableRow(t, page, "phases", "coding"), "Coding unknown · 0/3 known for 0 of 3 tasks")
}

func TestZeroUnknownAndMissingComparisonsReadDifferently(t *testing.T) {
	zero := func(issue int, end time.Time, cost float64) store.TaskRecord {
		return delivered(issue, end, time.Hour, cost)
	}
	for name, tc := range map[string]struct {
		repo fleet.RepositoryStatistics
		want string
	}{
		"measured zero":   {recorded("o/r", zero(1, now, 0)), "Cost per task $0.00 p90 $0.00 no comparison 1 task"},
		"zero before":     {recorded("o/r", zero(1, now, 9), zero(2, now.AddDate(0, 0, -8), 0)), "Cost per task $9.00 p90 $9.00 = was $0.00 1 task · 1 before"},
		"unchanged":       {recorded("o/r", zero(1, now, 9), zero(2, now.AddDate(0, 0, -8), 9)), "Cost per task $9.00 p90 $9.00 = no change from $9.00 1 task · 1 before"},
		"small change":    {recorded("o/r", zero(1, now, 1000.1), zero(2, now.AddDate(0, 0, -8), 1000)), "Cost per task $1000 p90 $1000 ▲ +<0.1% from $1000 1 task · 1 before"},
		"no delivery yet": {recorded("o/r"), "Cost per task no data 0 tasks"},
	} {
		if got := tile(t, statisticsPageOf(t, newStatisticsServer(t, Schedule{}, tc.repo), ""), "cost"); got != tc.want {
			t.Errorf("%s = %q, want %q", name, got, tc.want)
		}
	}
	unknown := zero(1, now, 0)
	unknown.Usage.CostUSD = store.Metric[float64]{Eligible: 3}
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, recorded("o/r", unknown)), "")
	if got := tile(t, page, "cost"); got != "Cost per task unknown known for 0 of 1 task" {
		t.Errorf("unknown cost = %q", got)
	}
	requireAll(t, "unknown cost", page, `<span class="stat-value unknown">unknown</span>`)
}

func partlyPriced(issue int, end time.Time, cost float64) store.TaskRecord {
	task := delivered(issue, end, time.Hour, cost)
	task.Usage.CostUSD = store.Metric[float64]{Total: &cost, Measured: 2, Eligible: 3}
	return task
}

func TestPartialCostReadsAsALowerBound(t *testing.T) {
	unpriced := delivered(4, now, time.Hour, 0)
	unpriced.Usage.CostUSD = store.Metric[float64]{Eligible: 3}
	closed := partlyPriced(5, now, 3)
	closed.Reason, closed.Status = store.DeliveryClosed, store.TaskFailed
	r := recorded("o/r", partlyPriced(1, now, 0), partlyPriced(2, now, 2.2875), partlyPriced(3, now, 31.7), unpriced, closed)
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, r), "")
	if got, want := tile(t, page, "cost"), "Cost per task ≥ $2.28 · partial partial cost for 3 of 4 tasks"; got != want {
		t.Errorf("tile = %q, want %q", got, want)
	}
	requireAll(t, "row", tableRow(t, page, "repositories", "o/r"), "Cost / task ≥ $2.28 · partial 3/4 partial cost for 3 of 4 tasks ")
	requireAll(t, "delivered", tableRow(t, page, "outcomes", "delivered"), "Reported cost ≥ $33.98 · partial 3/4 partial cost for 3 of 4 tasks ")
	requireAll(t, "unmerged", tableRow(t, page, "outcomes", "unmerged"), "Reported cost ≥ $3.00 · partial 1/1 partial cost for 1 of 1 task ")
	requireAll(t, "expensive", plainText(block(t, page, `data-fold="expensive">`, "</details>")), "No delivered task with a known value in this period.")
}

func TestPartialCostKeepsOutOfCompleteFiguresAndComparisons(t *testing.T) {
	before := now.AddDate(0, 0, -8)
	for name, tc := range map[string]struct {
		tasks           []store.TaskRecord
		tile, delivered string
	}{
		"complete beside partial": {
			[]store.TaskRecord{delivered(1, now, time.Hour, 8), partlyPriced(2, now, 100)},
			"Cost per task $8.00 p90 $8.00 no comparison known for 1 of 2 tasks",
			"Reported cost $8.00 · 1/2 known for 1 of 2 tasks ",
		},
		"partial after complete": {
			[]store.TaskRecord{partlyPriced(1, now, 8), delivered(2, before, time.Hour, 5)},
			"Cost per task ≥ $8.00 · partial partial cost for 1 of 1 task",
			"Reported cost ≥ $8.00 · partial 1/1 partial cost for 1 of 1 task ",
		},
		"complete after partial": {
			[]store.TaskRecord{delivered(1, now, time.Hour, 8), partlyPriced(2, before, 5)},
			"Cost per task $8.00 p90 $8.00 no comparison 1 task",
			"Reported cost $8.00 ",
		},
	} {
		page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, recorded("o/r", tc.tasks...)), "")
		if got := tile(t, page, "cost"); got != tc.tile {
			t.Errorf("%s tile = %q, want %q", name, got, tc.tile)
		}
		requireAll(t, name, tableRow(t, page, "outcomes", "delivered"), tc.delivered)
	}
}

func TestCostBoundRoundsDown(t *testing.T) {
	for value, want := range map[float64]string{
		0: "≥ $0.00", 0.004: "≥ $0.00", 0.29: "≥ $0.29", 2.29: "≥ $2.29", 2.2875: "≥ $2.28", 999.999: "≥ $999.99",
		1234.9: "≥ $1234", 9999.9: "≥ $9999", 12399: "≥ $12.3K", 999999: "≥ $999K",
	} {
		if got := costBoundText(value); got != want {
			t.Errorf("cost bound %v = %q, want %q", value, got, want)
		}
	}
}

func TestFigureTexts(t *testing.T) {
	for value, want := range map[float64]string{0: "0m", 0.2: "<1s", 45: "45s", 59.7: "1m", 90: "2m", 3600: "1h 0m", 3599: "1h 0m", 200_000: "2d 7h"} {
		if got := secondsText(value); got != want {
			t.Errorf("%v seconds = %q, want %q", value, got, want)
		}
	}
	for value, want := range map[float64]string{0: "0%", 0.001: "<1%", 0.3: "30%", 0.997: ">99%", 1: "100%"} {
		if got := shareText(value); got != want {
			t.Errorf("share %v = %q, want %q", value, got, want)
		}
	}
	for value, want := range map[float64]string{0.01: "<0.1", 0.25: "0.2", 5: "5", 5.55: "5.5", 9.96: "10", 60.4: "60", 1e300: ">9999"} {
		if got := deltaText(value); got != want {
			t.Errorf("change %v = %q, want %q", value, got, want)
		}
	}
	for value, want := range map[float64]string{
		0: "≥ 0 points", 1e-12: "more than 0 points", 0.03: "more than 0 points", 0.09: "more than 0 points", 0.1: "≥ 0.1 points",
		0.7999999999999999: "≥ 0.8 points", 9.96: "≥ 9.9 points", 57.5: "≥ 57.5 points", 57.59: "≥ 57.5 points", 60: "≥ 60 points",
		99.99: "≥ 99.9 points", 1e300: "≥ 9999 points",
	} {
		if got := observedPointsText(value); got != want {
			t.Errorf("observed use %v = %q, want %q", value, got, want)
		}
	}
	if got := tokensText(1 << 63); strings.Contains(got, "-") {
		t.Errorf("the largest token count = %q", got)
	}
}

func TestQuietHoursPairElapsedAndAdjustedTimes(t *testing.T) {
	var tasks []store.TaskRecord
	for i := 0; i < 10; i++ {
		end := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
		tasks = append(tasks, withWait(delivered(i+1, end, 12*time.Hour, 1), 2*time.Hour, 5*time.Hour))
	}
	r := recorded("o/r", tasks...)
	const minute = int64(time.Minute)
	r.Daily.Days = []store.DailyRecord{dayRecord(now, store.DailyHour{Hour: 5, RunningNS: 60 * minute, WaitingNS: 20 * minute, FreeByReason: map[string]int64{"blocked_by_merge": 10 * minute}})}

	off := statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "UTC", ""), r), "")
	offText := plainText(block(t, off, `<main id="view"`, "</main>"))
	requireAll(t, "off", offText, "quiet hours off", "Human wait (overlaps) 5h 0m p90 5h 0m")
	requireNone(t, "off", offText, "outside quiet hours", "estimated", "adjusted", "Adjusted")

	page := statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "UTC", "00:00-05:30"), r), "")
	requireAll(t, "schedule", plainText(page), "quiet hours 00:00–05:30 · UTC, UTC+00:00")
	if got, want := tile(t, page, "delivery"), "Delivery time 12h 0m p90 12h 0m no comparison 10 tasks 9h 30m adjusted p90 9h 30m no comparison 10 tasks"; got != want {
		t.Errorf("delivery = %q, want %q", got, want)
	}
	requireAll(t, "human wait", tableRow(t, page, "phases", "human_wait"), "(overlaps) 5h 0m", "adjusted 2h 30m")
	requireAll(t, "waiting", slotShareOf(t, page, "waiting"), "67%", "20m of slot time · 10m outside quiet hours, estimated")
	requireAll(t, "blocked", tableRow(t, page, "slots", "free-blocked_by_merge"), "33%", "10m of slot time · 5m outside quiet hours, estimated")
	requireAll(t, "task", tableRow(t, page, "slowest", "slowest-1"), "Delivery 12h 0m adjusted 9h 30m")

	zero := statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "UTC", "00:00-10:00"), r), "")
	requireAll(t, "zero wait", tableRow(t, zero, "phases", "human_wait"), "adjusted 0m · p90 0m")
	requireAll(t, "zero merge", tableRow(t, zero, "phases", "merge"), "last wait 5h 0m", "adjusted 0m")
	requireAll(t, "zero slots", slotShareOf(t, zero, "waiting"), "20m of slot time · 0m outside quiet hours")
	requireNone(t, "whole hour", plainText(zero), "estimated")
	requireNone(t, "phase without human wait", tableRow(t, zero, "phases", "coding"), "adjusted")
}

func TestAdjustedTimesKeepWorkDuringQuietHours(t *testing.T) {
	end := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	task := withWait(delivered(1, end, 80*time.Minute, 1), 0, 20*time.Minute)
	page := statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "UTC", "00:00-10:00"), recorded("o/r", task)), "")
	requireAll(t, "delivery", tile(t, page, "delivery"), "Delivery time 1h 20m", "20m adjusted")
	requireAll(t, "after ready", tableRow(t, page, "phases", "after_ready"), "After Ready 1h 20m", "adjusted 20m")
	requireAll(t, "human wait", tableRow(t, page, "phases", "human_wait"), "(overlaps) 1h 0m", "adjusted 0m")
	requireAll(t, "repository", tableRow(t, page, "repositories", "o/r"), "Delivery 1h 20m", "adjusted 20m")
	for _, list := range []string{"expensive", "slowest"} {
		requireAll(t, list, tableRow(t, page, list, list+"-1"), "Delivery 1h 20m adjusted 20m")
	}
	requireAll(t, "time", plainText(block(t, page, `<section id="time"`, "</section>")), "Adjusted time is elapsed time without human wait during quiet hours. CI and agent work during quiet hours still count.")
	requireNone(t, "shares", plainText(block(t, page, `<ul class="slot-shares"`, "</ul>")), "outside quiet hours")
}

func TestMissingAdjustmentsNameTheirPossibleReasons(t *testing.T) {
	var tasks []store.TaskRecord
	for i := 0; i < 10; i++ {
		task := withWait(delivered(i+1, now, 10*time.Hour, 1), time.Hour, time.Hour)
		task.Phases.HumanWaits, task.Phases.FinalWait = nil, nil
		task.Phases.UnknownWaits = []store.UnknownWait{{Reason: store.WaitMerge, Start: ptr(now.Add(-9 * time.Hour)), End: &now}}
		tasks = append(tasks, task)
	}
	page := statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "UTC", "00:00-10:00"), recorded("o/r", tasks...)), "")
	requireAll(t, "delivery", tile(t, page, "delivery"), "Delivery time 10h 0m")
	requireNone(t, "delivery", tile(t, page, "delivery"), "adjusted")
	requireAll(t, "human wait", tableRow(t, page, "phases", "human_wait"), "(overlaps) unknown · 0/10 known for 0 of 10 tasks", "adjusted unknown · 0/10 known for 0 of 10 tasks")
	reasons := plainText(block(t, page, `id="missing-reasons">`, "</ul>"))
	requireAll(t, "reasons", reasons, "no CI result recorded", "merge without a recorded pass", "restart before the first pass", "Draft outside repair", "escalation without a later run")
	requireAll(t, "section of the times", block(t, page, `<section id="time"`, "</section>"), `id="missing-reasons"`)
}

const adjustedNote = "Adjusted time is elapsed time without human wait during quiet hours."

func partlyAdjusted(name string, known, total int) fleet.RepositoryStatistics {
	var tasks []store.TaskRecord
	for i := 0; i < total; i++ {
		task := delivered(i+1, time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC), 12*time.Hour, 1)
		if i < known {
			task = withWait(task, 2*time.Hour, 5*time.Hour)
		}
		tasks = append(tasks, task)
	}
	return recorded(name, tasks...)
}

func TestAdjustedTimeNeedsHalfOfTheTasks(t *testing.T) {
	quiet := newSchedule(t, "UTC", "00:00-10:00")
	for name, tc := range map[string]struct {
		known, total int
		shown        bool
	}{
		"no task":         {0, 0, false},
		"none known":      {0, 4, false},
		"below half":      {2, 5, false},
		"just below half": {30, 61, false},
		"exactly half":    {2, 4, true},
		"above half":      {3, 5, true},
		"all known":       {4, 4, true},
	} {
		page := statisticsPageOf(t, newStatisticsServer(t, quiet, partlyAdjusted("o/r", tc.known, tc.total)), "")
		for section, figure := range map[string]string{"delivered": tile(t, page, "delivery"), "repositories": tableRow(t, page, "repositories", "o/r")} {
			text := plainText(block(t, page, `<section id="`+section+`"`, "</section>"))
			if strings.Contains(figure, "adjusted") != tc.shown {
				t.Errorf("%s: want adjusted time in %s = %t: %s", name, section, tc.shown, text)
			}
		}
	}
}

func TestAdjustedTimeIsDecidedForEachFigure(t *testing.T) {
	quiet := newSchedule(t, "UTC", "00:00-10:00")
	for name, tc := range map[string]struct {
		repositories []fleet.RepositoryStatistics
		tile         bool
	}{
		"tile and one row": {[]fleet.RepositoryStatistics{partlyAdjusted("o/few", 1, 4), partlyAdjusted("o/most", 4, 4)}, true},
		"one row only":     {[]fleet.RepositoryStatistics{partlyAdjusted("o/few", 1, 9), partlyAdjusted("o/most", 1, 1)}, false},
	} {
		page := statisticsPageOf(t, newStatisticsServer(t, quiet, tc.repositories...), "")
		if strings.Contains(tile(t, page, "delivery"), "adjusted") != tc.tile {
			t.Errorf("%s: tile = %s", name, tile(t, page, "delivery"))
		}
		requireNone(t, name, tableRow(t, page, "repositories", "o/few"), "adjusted")
		requireAll(t, name, tableRow(t, page, "repositories", "o/most"), "adjusted")
	}
	previous := partlyAdjusted("o/r", 1, 4)
	for i := 0; i < 8; i++ {
		previous.Tasks.Tasks = append(previous.Tasks.Tasks, withWait(delivered(i+10, now.AddDate(0, 0, -8), 12*time.Hour, 1), time.Hour, time.Hour))
	}
	page := statisticsPageOf(t, newStatisticsServer(t, quiet, previous), "")
	requireNone(t, "well known previous period", tile(t, page, "delivery"), "adjusted")
}

func TestPhasesKeepAdjustedTimeWithLowCoverage(t *testing.T) {
	r := partlyAdjusted("o/r", 1, 10)
	page := statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "UTC", "00:00-10:00"), r), "")
	requireAll(t, "human wait", tableRow(t, page, "phases", "human_wait"), "adjusted 0m · p90 0m · 1/10 known for 1 of 10 tasks")
	requireAll(t, "delivery", tableRow(t, page, "phases", "delivery"), "adjusted 7h 0m · p90 7h 0m · 1/10 known for 1 of 10 tasks")
	requireAll(t, "time", plainText(block(t, page, `<section id="time"`, "</section>")), adjustedNote)
	off := statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "UTC", ""), r), "")
	requireNone(t, "without quiet hours", strings.ToLower(plainText(block(t, off, `<main id="view"`, "</main>"))), "adjusted")
}

func TestDetailsFoldAndStayInThePage(t *testing.T) {
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, fullStatistics()...), "")
	for key, summary := range map[string]string{
		"outcomes": "Finished tasks 27 delivered · 1 ended without a merge", "work": "All agent work 60 steps · $31.25 reported",
		"limits": "Use of weekly limits claude ≥ 57.5 points · lower bound", "tests": "Test time 23% of coding and fix time · partial",
		"changes": "Changed lines 30% code · 7 of 27 tasks measured", "expensive": "Most expensive delivered tasks #9 · $99.50", "slowest": "Slowest delivered tasks #9 · 2d 10h",
	} {
		fold := block(t, page, ` data-fold="`+key+`">`, "</details>")
		if got := plainText(block(t, fold, `<summary id="fold-`+key+`">`, "</summary>")); got != summary {
			t.Errorf("%s: summary = %q, want %q", key, got, summary)
		}
		requireAll(t, key, fold, `id="`+key+`-title"`, `aria-labelledby="`+key+`-title" data-table="`+key+`"`)
	}
	requireAll(t, "checks", block(t, page, ` data-fold="checks">`, "</details>"), `data-table="checks"`)
	if got := strings.Count(page, "<details"); got != 9 || strings.Contains(page, " open>") {
		t.Errorf("the page has %d folds, want 9 that are closed", got)
	}
	rest := regexp.MustCompile(`(?s)<details.*?</details>`).ReplaceAllString(page, "")
	requireAll(t, "always open", rest, `id="selection"`, `data-tile="cost"`, `<section id="signals"`, `data-table="phases"`, `data-table="slots"`, `data-table="repositories"`)
	requireNone(t, "overview", request(newTestServer(t, snapshot(activeRepository("o/r"))), http.MethodGet, "/").Body.String(), "<details", "data-fold=")
}

func TestFoldsKeepTheirStateOverARefresh(t *testing.T) {
	css, err := pageFiles.ReadFile("statistics.css")
	if err != nil {
		t.Fatal(err)
	}
	summary := block(t, string(css), "\n.fold>summary{", "}")
	requireAll(t, "summary", summary, "display:flex;", "min-height:44px;")
	requireNone(t, "statistics.css", string(css), "display:contents", "visibility:hidden")
	script, err := pageFiles.ReadFile("hub.js")
	if err != nil {
		t.Fatal(err)
	}
	requireAll(t, "script", string(script), "\n  var opened={};\n", "\n  revealTarget();\n",
		`opened[folds[i].getAttribute("data-fold")]=folds[i].open;`, `folds[i].open=opened[folds[i].getAttribute("data-fold")]===true;`)
	last := -1
	swap := block(t, string(script), "function swap(html){", "\n  }\n")
	for _, step := range []string{"rememberFolds();", "applyFolds(view);", "current.replaceWith(view);", "target.focus({preventScroll:true});", "window.scrollTo(left,top);"} {
		at := strings.Index(swap, step)
		if at <= last {
			t.Errorf("swap step %q is missing or out of order", step)
		}
		last = at
	}
}

func TestRepositoryChoiceNavigates(t *testing.T) {
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, fullStatistics()...), "")
	requireAll(t, "page", page, `<select class="btn" id="repository" data-days="7"`)
	script, err := pageFiles.ReadFile("hub.js")
	if err != nil {
		t.Fatal(err)
	}
	requireAll(t, "script", block(t, string(script), `document.addEventListener("change",`, "\n  });\n"), `"?days="+encodeURIComponent(choice.getAttribute("data-days"))`, `"&repository="+encodeURIComponent(choice.value)`, `window.location.assign("statistics"+query)`)
}

func TestDefaultScheduleShowsServerTime(t *testing.T) {
	setServerZone(t, time.FixedZone("", -3*3600-1800))
	requireAll(t, "page", plainText(statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "", "00:00-10:00"), recorded("o/r")), "")), "quiet hours 00:00–10:00 · server time, UTC-03:30")
}

func TestSlotUseSplitsFreeTimeByReason(t *testing.T) {
	r := recorded("o/r")
	const hour = int64(time.Hour)
	day := dayRecord(now, store.DailyHour{Hour: 1, RunningNS: hour, WorkingNS: hour, FreeByReason: map[string]int64{"no_tasks": 2 * hour, "future_reason": hour}})
	r.Daily.Days = []store.DailyRecord{{Day: "2026-12-26", Incomplete: true}, day}
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, r), "")
	for key, want := range map[string]string{"working": "Working 25% 1h 0m of slot time", "waiting": "Waiting for merge 0%", "paused": "Paused 0% provider pauses", "free": "Free 75% see below"} {
		requireAll(t, key, slotShareOf(t, page, key), want)
	}
	for key, want := range map[string]string{
		"free-no_tasks": "No eligible tasks 50% signal at ≥30% · not enough data: needs 24h running, has 1h 0m", "free-pr_limit": "Open PR limit 0%", "free-future_reason": "future_reason 25%",
	} {
		requireAll(t, key, tableRow(t, page, "slots", key), want)
	}
	requireAll(t, "bar", page, `<rect class="part-working" x="0%" width="25%" height="12"/><rect class="part-free" x="25%" width="75%" height="12"/>`)
	requireAll(t, "notes", plainText(page), "recorded in 1 of 155 repository hours · factories ran 1h 0m", "Why slots were free · 75% of slot time", "Incomplete records on 2026-12-26.")
}

func TestLeftOutRepositoriesGiveTheirReason(t *testing.T) {
	excluded := func(name string, reason fleet.StatisticsExclusion, file string) fleet.RepositoryStatistics {
		return fleet.RepositoryStatistics{Name: name, Excluded: reason, File: file, RecordedUntil: now.Add(-48 * time.Hour)}
	}
	repositories := []fleet.RepositoryStatistics{recorded("o/a", delivered(1, now, time.Hour, 2)), recorded("o/b", delivered(2, now, time.Hour, 4))}
	wants := map[string]string{}
	for _, tc := range []struct {
		reason     fleet.StatisticsExclusion
		file, want string
	}{
		{fleet.StatisticsOutdated, "", "recorded until 2026-12-25 10:00 UTC"},
		{fleet.StatisticsNoData, "", "no data yet"},
		{fleet.StatisticsTasksFailed, "", "the last write of its task records failed"},
		{fleet.StatisticsTooLarge, store.TasksFileName, "tasks.json is too large"},
		{fleet.StatisticsDamaged, store.DailyFileName, "daily.json is damaged"},
		{fleet.StatisticsMissing, store.TasksFileName, "tasks.json is missing"},
		{fleet.StatisticsUnreadable, "", "its data cannot be read"},
		{fleet.StatisticsUnsupported, store.StateFileName, "state.json comes from a newer version"},
		{"future", "", "its data cannot be used"},
	} {
		name := "o/" + strings.ReplaceAll(string(tc.reason), "_", "-")
		repositories = append(repositories, excluded(name, tc.reason, tc.file))
		wants[name] = tc.want
	}
	s := newStatisticsServer(t, Schedule{}, repositories...)
	page := statisticsPageOf(t, s, "")
	for name, want := range wants {
		if got := tableRow(t, page, "repositories", name); got != "> "+name+" ⚠ "+want+" not counted" {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
		alone := statisticsPageOf(t, s, "?repository="+name)
		requireAll(t, name, plainText(alone), "Repositories · 0 of 1 contribute", want, "No selected repository has usable statistics")
		requireNone(t, name, alone, "data-tile=")
	}
	requireAll(t, "coverage", plainText(page), "Repositories · 2 of 11 contribute")
	requireAll(t, "counted", tableRow(t, page, "repositories", "o/a"), "Delivered 1 Cost / task $2.00", "Delivery 1h 0m", "Working unknown")
	requireAll(t, "all", tile(t, page, "cost"), "$3.00")
}

func TestAgentWorkAndLimits(t *testing.T) {
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, fullStatistics()...), "")
	for key, want := range map[string]string{
		"0": "> antigravity · gemini-pro · reviewing Steps 20 Input 8M Output 400K Cost unknown · 0/20 known for 0 of 20 steps",
		"1": "> claude · claude-opus · fixing Steps 10 Input 4M Output 200K Cost $6.25",
		"2": "> claude · claude-opus · coding Steps 30 Input 12M Output 600K Cost $25.00 · 20/30 known for 20 of 30 steps",
	} {
		if got := tableRow(t, page, "work", key); got != want {
			t.Errorf("work %s = %q, want %q", key, got, want)
		}
	}
	requireAll(t, "claude limit", tableRow(t, page, "limits", "0"), "claude Observed use ≥ 57.5 points Coverage known for 5 of 7 days")
	requireAll(t, "codex limit", tableRow(t, page, "limits", "1"), "codex Observed use unknown Coverage known for 0 of 7 days")
}

func TestTestTimeAndChangeMix(t *testing.T) {
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, fullStatistics()...), "")
	requireAll(t, "tests", tableRow(t, page, "tests", "tests"), "23% Coverage known for 5 of 26 coding and fix steps in 5 of 27 tasks")
	mix := block(t, page, `data-fold="changes"`, "</details>")
	requireAll(t, "bar", mix, `class="part-test-data" x="40%" width="20%"`, `class="part-test-data" width="12"`)
	if strings.Index(mix, `data-row="test-data"`) < strings.Index(mix, `data-row="tests"`) || strings.Index(mix, `data-row="test-data"`) > strings.Index(mix, `data-row="documentation"`) {
		t.Fatal("unexpected test data row order")
	}
	for key, want := range map[string]string{"code": "30%", "tests": "10%", "test-data": "20%", "documentation": "30%", "other": "10%"} {
		requireAll(t, key, tableRow(t, page, "changes", key), want+" Coverage known for 7 of 27 tasks")
	}
}

func taskRepositories(prURL string) fleet.RepositoryStatistics {
	listed, unlisted, odd := delivered(1, now, 3*time.Hour, 9), delivered(2, now, 2*time.Hour, 5), delivered(3, now, time.Hour, 1)
	unlisted.Listed = false
	odd.CycleID, odd.PRURL = `odd "cycle"/3`, prURL
	return recorded("o/r", listed, unlisted, odd)
}

func TestTasksLinkToPullRequestAndDashboard(t *testing.T) {
	for _, unsafe := range []string{"", "javascript:alert(1)", "http://github.com/o/r/pull/3", "https://github.com.evil.example/pull/3"} {
		page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, taskRepositories(unsafe)), "")
		requireAll(t, "links", page,
			`<a id="expensive-o/r/cycle-1-pr" href="https://github.com/o/r/pull/1" target="_blank" rel="noopener">PR #1<span class="sr-only"> for #1 of o/r</span>`,
			`<a id="expensive-o/r/cycle-1-page" href="r/o/r/#task=cycle-1">Task page<span class="sr-only"> for #1 of o/r</span></a>`,
			`id="expensive-o/r/cycle-2-pr"`, `id="expensive-o/r/odd%20%22cycle%22%2F3-page" href="r/o/r/#task=odd%20%22cycle%22%2F3"`)
		requireNone(t, "links", page, `id="expensive-o/r/cycle-2-page"`, `id="slowest-o/r/cycle-2-page"`, `id="expensive-o/r/odd%20%22cycle%22%2F3-pr"`, "javascript:", "evil.example", "http://")
	}
	requireAll(t, "title", tableRow(t, statisticsPageOf(t, newStatisticsServer(t, Schedule{}, taskRepositories("")), ""), "expensive", "expensive-1"), "#1 Deliver part 1 o/r Cost $9.00 Delivery 3h 0m PR PR #1")
}

func TestTaskPageLinkFollowsTheDashboardOfTheHub(t *testing.T) {
	report := filepath.Join(t.TempDir(), store.ReportFileName)
	repo := activeRepository("o/r")
	repo.State, repo.ReportPath = fleet.StateStopped, report
	s := newStatisticsServer(t, Schedule{}, taskRepositories(""))
	s.Publish(snapshot(repo))
	page := statisticsPageOf(t, s, "")
	target := "/" + strings.TrimSuffix(regexp.MustCompile(`id="slowest-o/r/cycle-1-page" href="([^"#]+)#`).FindStringSubmatch(page)[1], "#")
	if rec := request(s, http.MethodGet, target); rec.Code != http.StatusNotFound {
		t.Errorf("a missing saved dashboard = %d, want 404", rec.Code)
	}
	if err := os.WriteFile(report, []byte("an older dashboard"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := request(s, http.MethodGet, target); rec.Code != http.StatusOK || rec.Body.String() != "an older dashboard" {
		t.Errorf("the saved dashboard = %d, %s", rec.Code, rec.Body)
	}
	if statisticsPageOf(t, s, "") != page {
		t.Error("the state of the saved dashboard changes the statistics")
	}
}

func TestTaskPageLinkOpensATaskOfTheLiveDashboard(t *testing.T) {
	live, addr := startDashboard(t, "o/r")
	live.Publish(&store.Snapshot{GeneratedAt: now, Tasks: store.TaskSummary{History: []store.CycleOutcome{
		{CycleID: "cycle-1", Kind: store.KindIssue, IssueNumber: 1, Status: store.TaskSucceeded},
		{CycleID: `odd "cycle"/3`, Kind: store.KindIssue, IssueNumber: 3, Status: store.TaskSucceeded},
	}}})
	s := newStatisticsServer(t, Schedule{}, taskRepositories(""))
	s.Publish(snapshot(dashboardAt(t, addr)))
	page := statisticsPageOf(t, s, "")
	links := regexp.MustCompile(`<a id="(?:expensive|slowest)-[^"]*-page" href="([^"#]+)#task=([^"]+)"`).FindAllStringSubmatch(page, -1)
	if len(links) != 4 {
		t.Fatalf("links to task pages = %q, want both listed tasks in both lists", links)
	}
	for _, link := range links {
		cycle, err := url.PathUnescape(link[2])
		if err != nil {
			t.Fatal(err)
		}
		rec := request(s, http.MethodGet, "/"+link[1])
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-task-page="`+html.EscapeString(cycle)+`"`) {
			t.Errorf("%s#task=%s = %d without its task page", link[1], link[2], rec.Code)
		}
	}
	for _, list := range []string{"expensive", "slowest"} {
		unlisted := block(t, page, `data-row="`+list+`-2"`, "</tr>")
		if !strings.Contains(unlisted, `href="https://github.com/o/r/pull/2"`) || strings.Count(unlisted, "<a ") != 1 {
			t.Errorf("the unlisted task does not have only its PR link: %s", unlisted)
		}
	}
}

func TestStatisticsEscapeStoredText(t *testing.T) {
	evil := `"><script>alert(1)</script><img src=x onerror=alert(2)>`
	task := delivered(1, now, time.Hour, 2)
	task.Title, task.CycleID = evil, evil
	r := recorded(evil, task)
	day := dayRecord(now, store.DailyHour{Hour: 1, RunningNS: 1, FreeByReason: map[string]int64{evil: 1}})
	day.AgentUsage = []store.DailyAgentUsage{{Provider: evil, Model: evil, Role: evil, Usage: usage(1, 1)}}
	day.LimitUse = []store.DailyLimitUse{{LimitKey: store.LimitKey{Provider: evil, Group: evil, Window: store.LimitWindowWeekly}, Readings: 1}}
	r.Daily.Days = []store.DailyRecord{day}
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, r, fleet.RepositoryStatistics{Name: "o/x", Excluded: fleet.StatisticsDamaged, File: evil}), "")
	requireNone(t, "page", page, "<script>alert", "<img")
	if strings.Count(page, "<script") != 2 || strings.Count(page, "&lt;script&gt;") < 6 {
		t.Errorf("script elements = %d, escaped texts = %d", strings.Count(page, "<script"), strings.Count(page, "&lt;script&gt;"))
	}
	task.Title = strings.Repeat("é", 100_000)
	page = statisticsPageOf(t, newStatisticsServer(t, Schedule{}, recorded("o/r", task)), "")
	requireAll(t, "long title", page, strings.Repeat("é", maxTitleLength)+"…")
	requireNone(t, "long title", page, strings.Repeat("é", maxTitleLength+1))
}

func TestStatisticsPageIsSelfContained(t *testing.T) {
	page := html.UnescapeString(statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "Europe/Warsaw", "00:00-10:00"), fullStatistics()...), ""))
	page = regexp.MustCompile(`<link rel="icon" type="image/svg\+xml" href="data:image/svg\+xml;base64,[^"]+">`).ReplaceAllString(page, "")
	for _, external := range []string{`(?i)<script[^>]*\ssrc=`, `(?i)<link\b`, `(?i)<img\b`, `(?i)@import`, `(?i)url\(`, `\sstyle=`, `(?i)<form\b`, `(?i)<input\b`, `(?i)<use\b`} {
		if found := regexp.MustCompile(external).FindString(page); found != "" {
			t.Errorf("the page has an external reference or a control %q", found)
		}
	}
	for _, link := range regexp.MustCompile(`\shref="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		if !regexp.MustCompile(`^(?:\./|statistics|statistics\?days=(?:7|30)(?:&repository=[a-z0-9%F-]+)?|r/o/r/#task=cycle-\d+|r/owner-with-a-long-name/repository-with-a-very-long-name/#task=cycle-7|https://github\.com/o/r/pull/\d+)$`).MatchString(link[1]) {
			t.Errorf("unexpected link %q", link[1])
		}
	}
	page = regexp.MustCompile(`href="https://github\.com/[^"]*"`).ReplaceAllString(page, "")
	if found := regexp.MustCompile(`https?://`).FindString(page); found != "" {
		t.Error("the page names another address")
	}
	requireAll(t, "page", page, `id="theme-switch"`, `localStorage.getItem(key)`, `[data-theme="light"]{`, `@media (prefers-color-scheme:light){`, `<html lang="en">`,
		`data-status="api/statistics" data-page="statistics"`, `data-refresh="5000" data-assets="`+assetFingerprint+`"`)
	for _, class := range regexp.MustCompile(`class="part-([a-z]+)"`).FindAllStringSubmatch(page, -1) {
		requireAll(t, "statistics.css", page, ".part-"+class[1])
	}
}

func TestStatisticsVersionFollowsTheSelectedPage(t *testing.T) {
	repositories := fullStatistics()
	s := newStatisticsServer(t, Schedule{}, repositories...)
	const query = "?days=30&repository=o/r"
	first := statisticsVersion(t, s, query)
	requireAll(t, "page", statisticsPageOf(t, s, query), `data-instance-id="`+first.InstanceID+`" data-version="`+first.Version+`"`)
	if other := statisticsVersion(t, s, ""); other.Version == first.Version || other.InstanceID != first.InstanceID {
		t.Errorf("another selection has the version %+v", other)
	}
	s.PublishStatistics(append([]fleet.RepositoryStatistics{}, repositories...))
	s.statistics.now = func() time.Time { return now.Add(10 * time.Second) }
	if again := statisticsVersion(t, s, query); again != first {
		t.Errorf("the same data has the version %+v, want %+v", again, first)
	}
	repositories[0].Tasks.Tasks = append(repositories[0].Tasks.Tasks, delivered(100, now, time.Hour, 70))
	s.PublishStatistics(repositories)
	if later := statisticsVersion(t, s, query); later.Version == first.Version {
		t.Error("a new task keeps the version")
	}
}

func TestStatisticsRefreshKeepsFocusTargets(t *testing.T) {
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, fullStatistics()...), "")
	view := block(t, page, `<main id="view"`, "</main>")
	for _, link := range regexp.MustCompile(`<a [^>]*>`).FindAllString(view, -1) {
		if !strings.Contains(link, ` id="`) {
			t.Errorf("the refresh loses the focus of %s", link)
		}
	}
}

func TestTaskLinksKeepTheirIDsWhenTheOrderChanges(t *testing.T) {
	links := func(repositories ...fleet.RepositoryStatistics) map[string]string {
		targets := map[string]string{}
		page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, repositories...), "")
		for _, link := range regexp.MustCompile(`<a id="((?:expensive|slowest)-[^"]+)" href="([^"]+)"`).FindAllStringSubmatch(page, -1) {
			targets[link[1]] = link[2]
		}
		return targets
	}
	other := delivered(9, now, time.Hour, 3)
	other.PRURL = "https://github.com/o/x/pull/9"
	task := delivered(9, now, 2*time.Hour, 5)
	before := links(recorded("o/r", task), recorded("o/x", other))
	after := links(recorded("o/r", task, delivered(999, now, 9*time.Hour, 50)), recorded("o/x", other))
	if len(before) != 8 || len(after) != 12 {
		t.Fatalf("links = %d and %d after a new task, want 8 and 12", len(before), len(after))
	}
	for id, target := range before {
		if after[id] != target {
			t.Errorf("%s leads to %q after a new task, want %q", id, after[id], target)
		}
	}
}

func TestStatisticsFailuresLeaveTheOverviewAlone(t *testing.T) {
	var warnings []string
	s := NewServer(testHome, Schedule{}, func(err error) { warnings = append(warnings, err.Error()) })
	s.PublishStatistics(fullStatistics())
	s.Publish(snapshot(activeRepository("o/r")))
	s.statistics.render = func(*statisticsSnapshot, selection) ([]byte, string, error) {
		return nil, "", errors.New("broken figure")
	}
	for path, want := range map[string]int{StatisticsPath: 500, statisticsStatusPath: 500, "/": 200, OverviewPath: 200} {
		rec := request(s, http.MethodGet, path)
		if rec.Code != want || strings.Contains(rec.Body.String(), "broken figure") {
			t.Errorf("%s = %d, want %d", path, rec.Code, want)
		}
	}
	if len(warnings) != 2 || warnings[0] != "statistics: broken figure" {
		t.Errorf("warnings = %q", warnings)
	}
}

func TestSlowStatisticsDoNotDelayTheOverview(t *testing.T) {
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	started, release := make(chan struct{}), make(chan struct{})
	render := s.statistics.render
	s.statistics.render = func(snapshot *statisticsSnapshot, selected selection) ([]byte, string, error) {
		close(started)
		<-release
		return render(snapshot, selected)
	}
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- request(s, http.MethodGet, StatisticsPath) }()
	<-started
	s.Publish(snapshot(activeRepository("o/first")))
	s.Publish(snapshot(activeRepository("o/second")))
	s.PublishStatistics(nil)
	requireAll(t, "overview", request(s, http.MethodGet, "/").Body.String(), `data-repository="o/second"`)
	close(release)
	if rec := <-answer; rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Deliver part 1") {
		t.Errorf("the slow answer = %d", rec.Code)
	}
}

func TestStatisticsArePublishedWhileTheyAreRead(t *testing.T) {
	s := newStatisticsServer(t, newSchedule(t, "Europe/Warsaw", "00:00-10:00"), fullStatistics()...)
	s.Publish(snapshot(activeRepository("o/r")))
	var readers sync.WaitGroup
	for _, path := range []string{StatisticsPath, StatisticsPath + "?days=30&repository=o/r", statisticsStatusPath, "/", OverviewPath} {
		path := path
		readers.Add(1)
		go func() {
			defer readers.Done()
			for i := 0; i < 5; i++ {
				if rec := request(s, http.MethodGet, path); rec.Code != http.StatusOK {
					t.Errorf("%s = %d", path, rec.Code)
				}
			}
		}()
	}
	shared := fullStatistics()
	for i := 0; i < 20; i++ {
		s.PublishStatistics(append([]fleet.RepositoryStatistics{}, shared...))
		s.Publish(snapshot(activeRepository("o/r")))
	}
	readers.Wait()
}

func TestStatisticsWithoutRepositories(t *testing.T) {
	s := newStatisticsServer(t, Schedule{})
	s.PublishStatistics(nil)
	page := statisticsPageOf(t, s, "?days=30")
	requireAll(t, "page", plainText(page), "No factory of this user has stored its state on this machine yet.", "quiet hours off")
	requireNone(t, "page", page, "data-tile=", "data-table=", "choose one", "data-counted")
}

func TestStatisticsStayOutOfTheOverviewData(t *testing.T) {
	plain, full := newTestServer(t, nil), newStatisticsServer(t, Schedule{}, fullStatistics()...)
	full.instanceID = plain.instanceID
	for _, s := range []*Server{plain, full} {
		s.Publish(snapshot(activeRepository("o/r")))
	}
	if request(plain, http.MethodGet, OverviewPath).Body.String() != request(full, http.MethodGet, OverviewPath).Body.String() {
		t.Error("statistics change the overview data")
	}
	requireNone(t, "overview data", strings.ToLower(request(full, http.MethodGet, OverviewPath).Body.String()), "statistic", "signal")
	page := request(full, http.MethodGet, "/").Body.String()
	if page != request(plain, http.MethodGet, "/").Body.String() {
		t.Error("statistics change the overview page")
	}
}

func TestStatisticsLayoutRules(t *testing.T) {
	css, err := pageFiles.ReadFile("statistics.css")
	if err != nil {
		t.Fatal(err)
	}
	narrow := block(t, string(css), "@media (max-width:900px){", "\n}")
	requireAll(t, "narrow tables", narrow, ".facts>thead{display:none}", "grid-template-columns:repeat(2,minmax(0,1fr))", ".fact-name{display:block;")
	requireNone(t, "narrow tables", narrow, ".fact-name{display:none")
	requireAll(t, "statistics.css", string(css), "table-layout:fixed", "overflow-wrap:anywhere")
	page := statisticsPageOf(t, newStatisticsServer(t, newSchedule(t, "UTC", "00:00-10:00"), fullStatistics()...), "")
	cells := regexp.MustCompile(`<td role="cell"(?: class="is-absent")?>(<span class="fact-name">[^<]+</span>)?`).FindAllStringSubmatch(page, -1)
	if len(cells) == 0 {
		t.Fatal("the page has no table cells")
	}
	for _, cell := range cells {
		if cell[1] == "" {
			t.Errorf("a cell has no label that a screen reader can read: %s", cell[0])
		}
	}
	requireAll(t, "test time", tableRow(t, page, "tests", "tests"), "Share of coding and fix time")
}

func TestChangeMixWithoutMeasurements(t *testing.T) {
	legacy := delivered(1, now, time.Hour, 1)
	legacy.ChangeSize = &store.ChangeSize{Tests: store.LineCounts{Added: 10}}
	for want, r := range map[string]fleet.RepositoryStatistics{"no data Coverage 0 tasks": recorded("o/r"), "unknown Coverage known for 0 of 1 task": recorded("o/r", legacy)} {
		page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, r), "")
		requireAll(t, "test data", tableRow(t, page, "changes", "test-data"), "Test data", want)
		requireNone(t, "empty bar", block(t, page, `data-fold="changes"`, "</details>"), `class="share-bar"`)
	}
}
