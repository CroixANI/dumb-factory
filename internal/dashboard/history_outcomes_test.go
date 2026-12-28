package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const uncollectedLabel = `<span class="no-data-yet">no data yet</span>`

func releaseDistributionCard(t *testing.T, page string) string {
	t.Helper()
	return countCard(t, page, "release-distribution")
}

func versionSummary(t *testing.T, page, tag string) string {
	t.Helper()
	return between(t, section(t, page, "releases"), `data-tag="`+tag+`"`, "</summary>")
}

func versionsSnapshot(now time.Time, counts store.ReleaseCounts, versions ...store.ReleaseVersion) *store.Snapshot {
	return &store.Snapshot{GeneratedAt: now, Releases: &store.ReleaseOutcomes{
		ObservedAt: now,
		Coverage:   store.ReleaseCoverage{Releases: completeCoverage(40), Attempts: completeCoverage(40)},
		Counts:     counts,
		Versions:   versions,
	}}
}

func publishedVersion(tag string, at time.Time) store.ReleaseVersion {
	return store.ReleaseVersion{
		Tag: tag, State: store.ReleaseStatePublished, LatestAt: at,
		Release: &store.ReleaseRecord{ID: 1, Tag: tag, CreatedAt: at, PublishedAt: &at},
	}
}

func TestDistributionsStandAboveBothHistoryTabs(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		history := dashboardPage(t, page, "history")
		above := between(t, history, `<div class="distributions">`, `role="tablist"`)
		requireAll(t, mode+" distributions", above,
			`<div class="distribution" id="task-counts" data-total="5"><div class="distribution-head"><span class="label">Task outcomes</span><span class="stat-sub">One entry per task. Retries add physical runs, not tasks.</span></div>`,
			`<div class="distribution" id="release-distribution" data-total="4"><div class="distribution-head"><span class="label">Release outcomes</span><span class="stat-sub">One entry per version. Retries add attempts, not releases.</span></div><p class="distribution-total"><strong>4</strong> releases</p>`,
		)
		if n := strings.Count(above, `<div class="runbar" aria-hidden="true">`); n != 2 {
			t.Errorf("%s: distribution bars = %d, want 2", mode, n)
		}
	}
	requireAll(t, "dashboard.css", pageAsset(t, "dashboard.css"),
		".distributions{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(320px,100%),1fr))")
}

func TestReleaseDistributionCountsEachVersionOnce(t *testing.T) {
	for mode, page := range liveAndOffline(t, releaseSnapshot(releaseOutcomes(releaseObservation()))) {
		card := releaseDistributionCard(t, page)
		requireAll(t, mode+" release distribution", card,
			`data-total="4"`,
			`<span data-outcome="released" data-count="2"><span class="is-succeeded" aria-hidden="true">✓</span>2 released</span>`,
			`<span data-outcome="failed" data-count="1"><span class="is-failed" aria-hidden="true">✕</span>1 failed</span>`,
			`<span data-outcome="escalated"><span class="is-escalated" aria-hidden="true">↑</span>0 escalated `+uncollectedLabel+`</span>`,
			`<span data-outcome="in_progress" data-count="1"><span class="is-running" aria-hidden="true">●</span>1 in progress</span>`,
			`<div class="runbar" aria-hidden="true"><span class="is-succeeded share-10"></span><span class="is-failed share-5"></span><span class="is-running share-5"></span></div>`,
		)
		if strings.Contains(card, "unresolved") {
			t.Errorf("%s: unresolved must appear only when present: %s", mode, card)
		}
		if got := countCard(t, page, "task-counts"); !strings.Contains(got, ` data-total="1">`) {
			t.Errorf("%s: retries must not add tasks: %q", mode, got)
		}
	}
}

func TestReleaseDistributionMeasuredZeroAndUnresolved(t *testing.T) {
	counts := store.ReleaseCounts{Versions: 2, Published: 1, Unknown: 1, Escalated: ptr(0)}
	for mode, page := range liveAndOffline(t, versionsSnapshot(t0, counts)) {
		card := releaseDistributionCard(t, page)
		requireAll(t, mode+" release distribution", card,
			`<span data-outcome="failed" data-count="0"><span class="is-failed" aria-hidden="true">✕</span>0 failed</span>`,
			`<span data-outcome="escalated" data-count="0"><span class="is-escalated" aria-hidden="true">↑</span>0 escalated</span>`,
			`<span data-outcome="unresolved" data-count="1"><span class="is-unknown" aria-hidden="true">?</span>1 unresolved</span>`,
		)
		tile := between(t, section(t, page, "releases"), `data-release-count="escalated"`, "</div>")
		if strings.Contains(card, "no data yet") || tile != ` data-count="0"><span class="label">Escalated</span><span class="stat-value">0</span><span class="stat-sub">handed to a human</span>` {
			t.Errorf("%s: a measured zero must not be labelled: %s %s", mode, card, tile)
		}
		if strings.Contains(card, "is-failed share") || strings.Contains(card, "is-escalated share") {
			t.Errorf("%s: a zero count must not draw a segment: %s", mode, card)
		}
	}
	counts.Escalated = nil
	for mode, page := range liveAndOffline(t, versionsSnapshot(t0, counts)) {
		requireAll(t, mode+" escalated tile", section(t, page, "releases"),
			`<div class="stat" data-release-count="escalated"><span class="label">Escalated</span><span class="stat-value">0</span><span class="stat-sub">`+uncollectedLabel+`</span></div>`)
	}
}

func TestReleaseDistributionUnavailableStaleAndEmpty(t *testing.T) {
	for mode, page := range liveAndOffline(t, releaseSnapshot(nil)) {
		card := releaseDistributionCard(t, page)
		if !strings.Contains(card, `<p class="empty">Release data unavailable. Counts stay unknown rather than zero.</p>`) ||
			strings.Contains(card, "data-total") || strings.Contains(card, "data-count") || strings.Contains(card, "legend") || strings.Contains(card, "no data yet") {
			t.Errorf("%s: unavailable distribution = %s", mode, card)
		}
	}
	for mode, page := range liveAndOffline(t, releaseSnapshot(releaseOutcomes(staleObservation()))) {
		requireAll(t, mode+" stale distribution", releaseDistributionCard(t, page),
			`<p class="cov partial distribution-stale"><span aria-hidden="true">⚠</span> Stale data, last read completely at <time datetime="2026-12-18T11:10:00Z">`,
			`data-outcome="released" data-count="2"`)
	}
	for mode, page := range liveAndOffline(t, versionsSnapshot(t0, store.ReleaseCounts{})) {
		card := releaseDistributionCard(t, page)
		if !strings.Contains(card, `<strong>0</strong> releases</p>`) || !strings.Contains(card, `<p class="empty">No release versions yet.`) || strings.Contains(card, "runbar") {
			t.Errorf("%s: empty distribution = %s", mode, card)
		}
	}
}

func TestReleaseVersionFactsKeepCollectedAndUncollectedApart(t *testing.T) {
	at := t0.Add(2 * time.Hour)
	pr := func(n int, merged time.Time) store.ReleasePullRequest {
		return store.ReleasePullRequest{Number: n, URL: "https://github.com/o/r/pull/" + strings.Repeat("5", n), MergedAt: merged}
	}
	uncollected := publishedVersion("release/1.0.0", at)
	complete := publishedVersion("release/1.0.1", at)
	complete.Milestone = &store.ReleaseMilestone{Number: 6, Title: "release/1.0.1 polish", URL: "https://github.com/o/r/milestone/6"}
	complete.PullRequests = []store.ReleasePullRequest{pr(2, at.Add(-10*time.Minute)), pr(1, at.Add(-38*time.Minute))}
	none := publishedVersion("release/1.0.2", at)
	none.PullRequests = []store.ReleasePullRequest{}
	later := publishedVersion("release/1.0.3", at)
	later.PullRequests = []store.ReleasePullRequest{pr(1, at.Add(time.Minute))}
	later.Milestone = complete.Milestone
	undated := publishedVersion("release/1.0.4", at)
	undated.PullRequests = []store.ReleasePullRequest{pr(1, time.Time{})}
	snap := versionsSnapshot(at, store.ReleaseCounts{Versions: 5, Published: 5}, uncollected, complete, none, later, undated)
	for mode, page := range liveAndOffline(t, snap) {
		requireAll(t, mode+" uncollected", versionSummary(t, page, "release/1.0.0"),
			`<span class="release-facts"><span class="release-fact" data-fact="uncollected">0 PRs merged · milestone 0 · 0m from first merge `+uncollectedLabel+`</span></span>`)
		full := versionSummary(t, page, "release/1.0.1")
		requireAll(t, mode+" complete", full,
			`<span class="release-fact" data-fact="pull-requests">2 PRs merged: <a href="https://github.com/o/r/pull/55">#2</a>, <a href="https://github.com/o/r/pull/5">#1</a></span>`,
			`<span class="release-fact" data-fact="milestone"><a href="https://github.com/o/r/milestone/6" title="release/1.0.1 polish">milestone 6</a></span>`,
			`<span class="release-fact" data-fact="first-merge">38m from first merge</span>`)
		if strings.Contains(full, "no data yet") {
			t.Errorf("%s: collected facts must not be labelled: %s", mode, full)
		}
		empty := versionSummary(t, page, "release/1.0.2")
		requireAll(t, mode+" empty list", empty,
			`<span class="release-fact" data-fact="pull-requests">0 PRs merged</span>`,
			`<span class="release-fact" data-fact="first-merge">time from first merge <span class="unknown">unknown</span></span>`,
			`<span class="release-fact" data-fact="uncollected">milestone 0 `+uncollectedLabel+`</span>`)
		for _, tag := range []string{"release/1.0.3", "release/1.0.4"} {
			requireAll(t, mode+" "+tag, versionSummary(t, page, tag), `>1 PR merged: `, `time from first merge <span class="unknown">unknown</span>`)
		}
		if strings.Count(section(t, page, "releases"), "no data yet") != 4 {
			t.Errorf("%s: want one label per version with uncollected facts and one on the escalated tile", mode)
		}
	}
}

func TestTimeFromFirstMergeFormats(t *testing.T) {
	for span, want := range map[time.Duration]string{
		0: "0s", 42 * time.Second: "42s", 38*time.Minute + 20*time.Second: "38m",
		2*time.Hour + 5*time.Minute: "2h 5m", 76 * time.Hour: "3d 4h",
	} {
		if got := compactSpan(span); got != want {
			t.Errorf("compactSpan(%s) = %q, want %q", span, got, want)
		}
	}
	unpublished := store.ReleaseVersion{PullRequests: []store.ReleasePullRequest{{Number: 1, MergedAt: t0}}}
	if got := timeFromFirstMerge(unpublished); got != "" {
		t.Errorf("unpublished version = %q, want unknown", got)
	}
}

func TestEscalatedReleaseShowsReasonAndEscapesUntrustedText(t *testing.T) {
	evil := `<script>alert("r")</script>`
	handed := store.ReleaseVersion{
		Tag: "release/2.0.0", State: store.ReleaseStateEscalated, LatestAt: t0, EscalationReason: "needs a human " + evil,
		Milestone:    &store.ReleaseMilestone{Number: 5, Title: evil, URL: "javascript:alert(1)"},
		PullRequests: []store.ReleasePullRequest{{Number: 9, URL: "https://evil.example/pull/9", MergedAt: t0}},
	}
	silent := store.ReleaseVersion{Tag: "release/2.0.1", State: store.ReleaseStateEscalated, LatestAt: t0}
	snap := versionsSnapshot(t0, store.ReleaseCounts{Versions: 2, Escalated: ptr(2)}, handed, silent)
	for mode, page := range liveAndOffline(t, snap) {
		summary := versionSummary(t, page, "release/2.0.0")
		requireAll(t, mode+" escalated", summary,
			`<span class="chip is-escalated"><span aria-hidden="true">↑</span>escalated</span>`,
			`<span class="release-reason">Escalated: needs a human &lt;script&gt;`,
			`title="&lt;script&gt;`, `>milestone 5</span>`, `1 PR merged: #9</span>`)
		for _, bad := range []string{evil, "javascript:", "evil.example", `href=""`} {
			if strings.Contains(summary, bad) {
				t.Errorf("%s: escalated version leaks %q: %s", mode, bad, summary)
			}
		}
		requireAll(t, mode+" no reason", versionSummary(t, page, "release/2.0.1"),
			`0 PRs merged · milestone 0 · 0m from first merge · no escalation reason `+uncollectedLabel)
		requireAll(t, mode+" distribution", releaseDistributionCard(t, page),
			`<span data-outcome="escalated" data-count="2"><span class="is-escalated" aria-hidden="true">↑</span>2 escalated</span>`,
			`<span class="is-escalated share-20"></span>`)
	}
}

func TestRecentReleasesCaptionOnlyWhenExact(t *testing.T) {
	now := t0.Add(30 * 24 * time.Hour)
	draft := publishedVersion("release/3.0.3", now.Add(-time.Hour))
	draft.Release.Draft = true
	versions := []store.ReleaseVersion{
		publishedVersion("release/3.0.2", now),
		publishedVersion("release/3.0.1", now.Add(-6*24*time.Hour)),
		draft,
		publishedVersion("release/3.0.0", now.Add(-7*24*time.Hour)),
	}
	snap := versionsSnapshot(now, store.ReleaseCounts{Versions: 4, Published: 3}, versions...)
	want := `<p class="cov" id="release-recent">Release outcomes for merged work. 2 releases published in the last 7 days, up to <time datetime="2027-01-17T10:30:00Z">`
	for mode, page := range liveAndOffline(t, snap) {
		requireAll(t, mode+" caption", section(t, page, "releases"), want)
	}
	limited := render(t, Input{Snapshot: snap, HistoryLimit: 1})
	requireAll(t, "history limit", section(t, limited, "releases"), "2 releases published in the last 7 days")

	truncated := versionsSnapshot(now, store.ReleaseCounts{Versions: 9}, versions...)
	stale := releaseSnapshot(releaseOutcomes(staleObservation()))
	undated := versionsSnapshot(time.Time{}, store.ReleaseCounts{Versions: 4}, versions...)
	for name, inexact := range map[string]*store.Snapshot{"truncated": truncated, "stale": stale, "unavailable": releaseSnapshot(nil), "undated": undated} {
		if strings.Contains(render(t, Input{Snapshot: inexact}), "release-recent") {
			t.Errorf("%s: the count is not exact and must be left out", name)
		}
	}
}

func TestFilterOtherKeepsAddressPagingAndLiveUpdates(t *testing.T) {
	snap := longHistory(23)
	for i := range snap.Tasks.History {
		if i%2 == 0 {
			snap.Tasks.History[i].Status = store.TaskEscalated
		}
	}
	for mode, page := range historyPages(t, snap) {
		history := dashboardSection(t, page, "history")
		requireAll(t, mode+" history", history,
			`<button class="btn" type="button" id="history-filter-other" data-filter="other" aria-pressed="false">Other</button>`)
		if n := strings.Count(history, `data-group="other"`); n != 12 {
			t.Errorf("%s: other rows = %d, want 12", mode, n)
		}
	}
	requireAll(t, "history.js", pageAsset(t, "history.js"),
		`historyView.filter=params.get("status")||"all";`,
		`if(filters[i].getAttribute("data-filter")===historyView.filter){known=true;}`,
		`hash+="&status="+encodeURIComponent(historyView.filter);`,
		`return historyView.filter==="all"||entry.getAttribute("data-group")===historyView.filter;`)
}

func TestHistoryColumnsStageAndProviders(t *testing.T) {
	cycle := store.CycleOutcome{
		CycleID: "c-cols", IssueNumber: 3, Status: store.TaskEscalated, StartedAt: t0,
		Rail: store.StageRail{LastStage: store.RailReview},
		Attempts: []store.RunAttempt{{
			RunID: "r1",
			Steps: []store.StepAttempt{
				{StageID: "implementation", WorkerID: "coder", Provider: "codex"},
				{StageID: "tests", WorkerID: store.WorkerHost, Provider: "host"},
				{StageID: "review", WorkerID: "reviewer", Provider: "claude"},
				{StageID: "fix", WorkerID: "coder", Provider: "codex"},
			},
			Active: &store.StepAttempt{WorkerID: "coder", Provider: `<b>new</b>`, StageID: "fix"},
		}},
	}
	if got := taskProviders(cycle); !slices.Equal(got, []string{"codex", "claude", "<b>new</b>"}) {
		t.Errorf("providers = %q", got)
	}
	page := render(t, Input{Snapshot: historySnapshot(cycle)})
	row := taskRow(t, taskBlocks(t, dashboardSection(t, page, "history"))["c-cols"])
	requireAll(t, "row", row,
		`<span class="history-stage">Review</span>`,
		`<span class="history-provider mono">codex, claude, &lt;b&gt;new&lt;/b&gt;</span>`)

	for name, tc := range map[string]struct {
		cycle store.CycleOutcome
		want  string
	}{
		"last step":      {store.CycleOutcome{Attempts: []store.RunAttempt{{Stage: store.StageFailed, Steps: []store.StepAttempt{{StageID: "review"}}}}}, "Review"},
		"run stage":      {store.CycleOutcome{Attempts: []store.RunAttempt{{Stage: store.StagePreparingWorktree}, {Stage: store.StageFailed}}}, "Prepare"},
		"active step":    {store.CycleOutcome{Attempts: []store.RunAttempt{{Active: &store.StepAttempt{StageID: "fix"}}}}, "Fix"},
		"only terminal":  {store.CycleOutcome{Attempts: []store.RunAttempt{{Stage: store.StageCompleted}}}, ""},
		"no record":      {store.CycleOutcome{}, ""},
		"unlabelled key": {store.CycleOutcome{Rail: store.StageRail{LastStage: "custom"}}, "custom"},
	} {
		if got := taskStage(tc.cycle); got != tc.want {
			t.Errorf("%s: stage = %q, want %q", name, got, tc.want)
		}
	}
	bare := render(t, Input{Snapshot: historySnapshot(store.CycleOutcome{CycleID: "c-bare", Status: store.TaskUnknown})})
	requireAll(t, "bare row", taskRow(t, taskBlocks(t, dashboardSection(t, bare, "history"))["c-bare"]),
		`<span class="history-stage"><span class="fact-label">stage </span><span class="unknown">unknown</span></span>`,
		`<span class="history-provider mono"><span class="fact-label">provider </span><span class="unknown">unknown</span></span>`,
		`<span class="history-cost mono num"><span class="unknown">unknown</span>`,
		`<span class="history-pr mono history-absent">`)
}

func TestHistoryRowsBecomeListRowsOnPhones(t *testing.T) {
	_, narrow, ok := strings.Cut(pageAsset(t, "factory-panel.css"), "@media (max-width:700px){.history-head{display:flex}")
	narrow, _, closed := strings.Cut(narrow, "\n")
	if !ok || !closed {
		t.Fatal("factory-panel.css lacks the narrow history rules")
	}
	requireAll(t, "narrow history", narrow,
		".history-head-open{display:none}", ".history-cell{grid-area:1/1/2/-1}", ".history-status{grid-area:1/2;justify-self:end",
		".history-number{min-width:var(--target);min-height:24px;", ".history-facts{display:block;grid-area:2/1/3/-1;font:12px/1.5 var(--font-mono);color:var(--muted)}", `.history-facts>*+*::before{content:"\a0· "}`,
		".history-facts>.history-absent{display:none}", ".fact-label{display:inline}", ".history>.task{grid-template-columns:minmax(0,1fr) auto;", "padding:var(--s-3) 0}")
}
