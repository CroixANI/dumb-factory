package dashboard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const releaseRunURL = "https://github.com/o/r/actions/runs/"

func minutes(n int) *time.Time {
	t := t0.Add(time.Duration(n) * time.Minute)
	return &t
}

func publication(run int64, attempt, created int, tag, conclusion string) store.PublicationAttempt {
	a := store.PublicationAttempt{
		RunID: run, Attempt: attempt, WorkflowID: 9, WorkflowPath: store.ReleaseWorkflowPath,
		DisplayTitle: "Release | " + tag, Event: "push", HeadBranch: tag,
		Status: "completed", Conclusion: conclusion, CreatedAt: *minutes(created), StartedAt: minutes(created),
		UpdatedAt: *minutes(created + 1), URL: fmt.Sprintf("%s%d/attempts/%d", releaseRunURL, run, attempt),
	}
	if conclusion == "" {
		a.Status = "in_progress"
	}
	return a
}

func publishedRelease(id int64, tag string, at int) store.ReleaseRecord {
	return store.ReleaseRecord{ID: id, Tag: tag, CreatedAt: *minutes(at - 1), PublishedAt: minutes(at),
		URL: "https://github.com/o/r/releases/tag/" + tag}
}

func completeCoverage(at int) store.SourceCoverage {
	return store.SourceCoverage{State: store.CoverageComplete, CheckedAt: minutes(at), CompleteAt: minutes(at)}
}

func releaseObservation() store.ReleaseObservation {
	legacy := publication(50, 1, 0, "release/0.0.1", "failure")
	legacy.Event, legacy.HeadBranch, legacy.DisplayTitle = "milestone", "main", "Release"
	return store.ReleaseObservation{
		Repository: "o/r",
		ObservedAt: *minutes(40),
		Releases:   []store.ReleaseRecord{publishedRelease(1, "release/0.0.2", 20), publishedRelease(2, "release/0.0.4", 35)},
		Attempts: []store.PublicationAttempt{
			legacy,
			publication(11, 1, 10, "release/0.0.2", "failure"),
			publication(11, 2, 15, "release/0.0.2", "success"),
			publication(12, 1, 22, "release/0.0.3", "failure"),
			publication(13, 1, 30, "release/0.0.4", "success"),
			publication(14, 1, 38, "release/0.0.5", ""),
		},
		Coverage: store.ReleaseCoverage{Releases: completeCoverage(40), Attempts: completeCoverage(40)},
	}
}

func releaseOutcomes(o store.ReleaseObservation) *store.ReleaseOutcomes {
	out := store.ReconcileReleases(o)
	return &out
}

func staleObservation() store.ReleaseObservation {
	o := releaseObservation()
	o.ObservedAt = *minutes(90)
	failed := store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonForbidden,
		CheckedAt: minutes(90), CompleteAt: minutes(40)}
	o.Coverage.Releases, o.Coverage.Attempts = failed, failed
	return o
}

func releaseSnapshot(releases *store.ReleaseOutcomes) *store.Snapshot {
	runs := []store.RunSummary{
		cycleRun("a1", "cycle-a", 1, t0, store.StatusFailed),
		cycleRun("a2", "cycle-a", 2, t0.Add(5*time.Minute), store.StatusSucceeded),
	}
	snap := groupedSnapshot(t0.Add(2*time.Hour), runs)
	snap.Releases = releases
	return snap
}

func statusOf(t *testing.T, snap *store.Snapshot, limit int) (Status, map[string]json.RawMessage) {
	t.Helper()
	s := NewServer(ServerOptions{Repository: "o/r", Slots: 1, HistoryLimit: limit})
	if snap != nil {
		s.Publish(snap)
	}
	return decodeStatus(t, s)
}

func liveAndOffline(t *testing.T, snap *store.Snapshot) map[string]string {
	t.Helper()
	s := NewServer(ServerOptions{Repository: "o/r", Slots: 1})
	s.Publish(snap)
	return map[string]string{
		"offline": render(t, Input{Repository: "o/r", Slots: 1, Snapshot: snap}),
		"live":    liveResponse(t, s, "/"),
	}
}

func section(t *testing.T, html, id string) string {
	t.Helper()
	start := strings.Index(html, `<section id="`+id+`"`)
	if start < 0 {
		t.Fatalf("no %s section in\n%s", id, html)
	}
	end := strings.Index(html[start:], "</section>")
	if end < 0 {
		t.Fatalf("unterminated %s section", id)
	}
	return html[start : start+end]
}

func element(t *testing.T, html, id string) string {
	t.Helper()
	start := strings.Index(html, `id="`+id+`"`)
	if start < 0 {
		t.Fatalf("no element %s in\n%s", id, html)
	}
	end := strings.Index(html[start:], "</div>\n")
	if end < 0 {
		t.Fatalf("unterminated element %s", id)
	}
	return html[start : start+end]
}

func TestStatusReleasesCountVersionsSeparatelyFromTasks(t *testing.T) {
	st, raw := statusOf(t, releaseSnapshot(releaseOutcomes(releaseObservation())), 0)
	r := st.Releases
	if r.State != ReleaseDataCurrent || r.Counts == nil || r.ObservedAt == nil || !r.ObservedAt.Equal(*minutes(40)) {
		t.Fatalf("releases = %+v", r)
	}
	want := store.ReleaseCounts{Versions: 4, Published: 2, Failed: 1, InProgress: 1, Recovered: 1, Attempts: 5, FailedAttempts: 2, Unassigned: 1}
	if *r.Counts != want {
		t.Errorf("counts = %+v, want %+v", *r.Counts, want)
	}
	byTag := map[string]store.ReleaseVersion{}
	for _, v := range r.Versions {
		byTag[v.Tag] = v
	}
	recovered := byTag["release/0.0.2"]
	if recovered.State != store.ReleaseStatePublished || !recovered.Recovered || len(recovered.Attempts) != 2 ||
		recovered.Attempts[0].URL != releaseRunURL+"11/attempts/1" || recovered.Release == nil || recovered.Release.PublishedAt == nil {
		t.Errorf("recovered version = %+v", recovered)
	}
	if byTag["release/0.0.3"].State != store.ReleaseStateFailed || byTag["release/0.0.5"].State != store.ReleaseStateInProgress {
		t.Errorf("failed and in-progress versions = %+v", r.Versions)
	}
	if len(r.Unassigned) != 1 || r.Unassigned[0].RunID != 50 || r.Assignment != store.CoveragePartial {
		t.Errorf("unassigned = %+v, assignment %q", r.Unassigned, r.Assignment)
	}
	if st.Tasks.Counts.Total != 1 {
		t.Errorf("task counts = %+v, want one task beside four versions", st.Tasks.Counts)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw["releases"], &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"state", "observed_at", "coverage", "counts", "versions", "unassigned"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("releases missing %q: %s", key, raw["releases"])
		}
	}
}

func TestStatusReleasesUnavailableNeverReportMeasuredZero(t *testing.T) {
	firstFailure := releaseObservation()
	firstFailure.Releases = nil
	firstFailure.Coverage.Releases = store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonForbidden, CheckedAt: minutes(40)}
	cases := map[string]*store.Snapshot{
		"no snapshot":          nil,
		"no observation":       releaseSnapshot(nil),
		"never read releases":  releaseSnapshot(releaseOutcomes(firstFailure)),
		"bare snapshot":        {GeneratedAt: t0},
		"only coverage failed": releaseSnapshot(releaseOutcomes(store.ReleaseObservation{ObservedAt: *minutes(5)})),
	}
	for name, snap := range cases {
		st, raw := statusOf(t, snap, 0)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw["releases"], &fields); err != nil {
			t.Fatalf("%s: releases = %s: %v", name, raw["releases"], err)
		}
		if st.Releases.State != ReleaseDataUnavailable || string(fields["counts"]) != "null" {
			t.Errorf("%s: releases = %s, want unavailable with unknown counts", name, raw["releases"])
		}
		if string(fields["versions"]) == "null" || string(fields["unassigned"]) == "null" {
			t.Errorf("%s: releases lists = %s", name, raw["releases"])
		}
	}
	st, _ := statusOf(t, cases["never read releases"], 0)
	if len(st.Releases.Versions) == 0 || st.Releases.Coverage == nil || st.Releases.Coverage.Releases.Reason != store.CoverageReasonForbidden {
		t.Errorf("observed attempts or the failure reason were dropped: %+v", st.Releases)
	}
}

func TestStatusReleasesKeepLastDataWhenStale(t *testing.T) {
	st, _ := statusOf(t, releaseSnapshot(releaseOutcomes(staleObservation())), 0)
	r := st.Releases
	if r.State != ReleaseDataStale || r.Counts == nil || r.Counts.Versions != 4 || r.Counts.Published != 2 {
		t.Fatalf("stale releases = %+v", r)
	}
	if r.Counts.Failed != 0 || r.Counts.Unknown != 1 {
		t.Errorf("stale counts = %+v, want the unconfirmed failure as unresolved", *r.Counts)
	}
	c := r.Coverage.Releases
	if c.State != store.CoverageUnavailable || c.Reason != store.CoverageReasonForbidden || !c.CompleteAt.Equal(*minutes(40)) || !c.CheckedAt.Equal(*minutes(90)) {
		t.Errorf("stale coverage = %+v", c)
	}
	attemptsOnly := releaseObservation()
	attemptsOnly.Coverage.Attempts = store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonRateLimited,
		CheckedAt: minutes(90), CompleteAt: minutes(40)}
	if got := releaseDataState(releaseOutcomes(attemptsOnly)); got != ReleaseDataStale {
		t.Errorf("failed attempt refresh = %q, want stale", got)
	}
	neverAttempts := releaseObservation()
	neverAttempts.Coverage.Attempts = store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonForbidden, CheckedAt: minutes(40)}
	if got := releaseDataState(releaseOutcomes(neverAttempts)); got != ReleaseDataCurrent {
		t.Errorf("attempts never readable = %q, want current releases with unavailable attempt coverage", got)
	}
}

func TestStatusReleasesBoundLists(t *testing.T) {
	o := releaseObservation()
	for i := 0; i < 5; i++ {
		legacy := publication(int64(100+i), 1, 1, "release/0.0.1", "failure")
		legacy.Event, legacy.HeadBranch, legacy.DisplayTitle = "milestone", "main", "Release"
		o.Attempts = append(o.Attempts, legacy)
	}
	snap := releaseSnapshot(releaseOutcomes(o))
	st, _ := statusOf(t, snap, 2)
	if len(st.Releases.Versions) != 2 || len(st.Releases.Unassigned) != 2 || st.Releases.Counts.Versions != 4 || st.Releases.Counts.Unassigned != 6 {
		t.Errorf("bounded releases = %d versions, %d unassigned, counts %+v", len(st.Releases.Versions), len(st.Releases.Unassigned), st.Releases.Counts)
	}
	if st.Releases.Versions[0].Tag != snap.Releases.Versions[0].Tag {
		t.Errorf("first version = %s, want the newest %s", st.Releases.Versions[0].Tag, snap.Releases.Versions[0].Tag)
	}
	if len(snap.Releases.Versions) != 4 || len(snap.Releases.Unassigned) != 6 {
		t.Errorf("status bounding changed the snapshot: %+v", snap.Releases.Counts)
	}
}

func TestReleaseDataLeavesTaskTotalsUnchanged(t *testing.T) {
	without, rawWithout := statusOf(t, releaseSnapshot(nil), 0)
	with, rawWith := statusOf(t, releaseSnapshot(releaseOutcomes(releaseObservation())), 0)
	if string(rawWith["tasks"]) != string(rawWithout["tasks"]) || string(rawWith["aggregates"]) != string(rawWithout["aggregates"]) {
		t.Errorf("tasks changed with release data:\n%s\n%s", rawWith["tasks"], rawWithout["tasks"])
	}
	if with.Tasks.Counts != without.Tasks.Counts {
		t.Errorf("task counts = %+v, want %+v", with.Tasks.Counts, without.Tasks.Counts)
	}
	plain := liveAndOffline(t, releaseSnapshot(nil))
	for mode, html := range liveAndOffline(t, releaseSnapshot(releaseOutcomes(releaseObservation()))) {
		for _, id := range []string{"task-counts", "run-counts"} {
			if got, want := element(t, html, id), element(t, plain[mode], id); got != want {
				t.Errorf("%s: %s = %s, want %s", mode, id, got, want)
			}
		}
		if section(t, html, "history") != section(t, plain[mode], "history") {
			t.Errorf("%s: task history changed with release data", mode)
		}
	}
}

func TestReportsShowReleaseOutcomesWithExpandableAttempts(t *testing.T) {
	o := releaseObservation()
	o.Attempts[1].DisplayTitle = "Release | release/0.0.2 <script>alert(1)</script>"
	o.Attempts[1].Event = "milestone"
	o.Attempts[1].HeadBranch = "main"
	for mode, html := range liveAndOffline(t, releaseSnapshot(releaseOutcomes(o))) {
		card := element(t, html, "release-counts")
		for _, want := range []string{"2 published", "1 failed", "1 in progress", "0 unresolved", "1 recovered"} {
			if !strings.Contains(card, want) {
				t.Errorf("%s: release card lacks %q: %s", mode, want, card)
			}
		}
		rel := section(t, html, "releases")
		for _, want := range []string{
			`data-state="current"`,
			`<details class="release" data-key="release:release/0.0.2" data-tag="release/0.0.2" data-state="published">`,
			`<span class="release-name"><span class="release-toggle" aria-hidden="true"></span><strong class="mono">release/0.0.2</strong></span>`,
			`<span class="release-status"><span class="chip is-succeeded"><span aria-hidden="true">✓</span>published</span> <span class="chip is-recovered"><span aria-hidden="true">↻</span>recovered</span></span>`,
			`<span class="release-attempts mono">2 attempts · <span class="is-failed">1 failed</span></span>`,
			`<span class="chip is-failed"><span aria-hidden="true">✕</span>failed</span>`,
			`<span class="chip is-running"><span aria-hidden="true">●</span>in progress</span>`,
			`<span class="release-link mono"><a href="https://github.com/o/r/releases/tag/release/0.0.2">release page</a></span>`,
			`<span class="release-published mono"><span class="cov">not published</span></span>`,
			`<span class="release-attempts mono">1 attempt</span>`,
			`<div class="release-head"><span class="label">Version</span><span class="label">Outcome</span><span class="label">Attempts</span><span class="label">Published</span><span class="label">Release</span></div>`,
			`<tr class="publication" data-run="11" data-attempt="1" data-outcome="failure"><td class="mono"><a href="` + releaseRunURL + `11/attempts/1">11</a></td>`,
			`<td><span class="chip is-failed"><span aria-hidden="true">✕</span>failure</span></td>`,
			`<td><span class="chip is-succeeded"><span aria-hidden="true">✓</span>success</span></td>`,
			`<time datetime="2026-12-18T10:40:00Z">2026-12-18 10:40:00 UTC</time>`,
			`data-key="release-unassigned"`,
			"Attempts not assigned to a version · 1 of 1",
			"Release versions are counted separately from tasks. Recovered versions are published versions with a confirmed earlier failure. Showing 4 of 4.",
			"&lt;script&gt;alert(1)&lt;/script&gt;",
		} {
			if !strings.Contains(rel, want) {
				t.Errorf("%s: release section lacks %q:\n%s", mode, want, rel)
			}
		}
		if strings.Contains(rel, "<script>") {
			t.Errorf("%s: release section is not escaped", mode)
		}
	}
}

func TestReportsShowStaleAndUnavailableReleaseData(t *testing.T) {
	for mode, html := range liveAndOffline(t, releaseSnapshot(releaseOutcomes(staleObservation()))) {
		rel := section(t, html, "releases")
		for _, want := range []string{
			`data-state="stale"`,
			`<div class="banner release-notice" id="release-state"><strong>⚠ Stale release data</strong><span>The last GitHub check at <time datetime="2026-12-18T12:00:00Z">`,
			`showing data last read completely at <time datetime="2026-12-18T11:10:00Z">`,
			`<span class="coverage-unavailable">unavailable</span> (forbidden)`,
			`data-key="release:release/0.0.2"`,
		} {
			if !strings.Contains(rel, want) {
				t.Errorf("%s: stale section lacks %q:\n%s", mode, want, rel)
			}
		}
		if card := element(t, html, "release-counts"); !strings.Contains(card, "2 published") || !strings.Contains(card, `<span class="partial">stale</span>`) {
			t.Errorf("%s: stale card = %s", mode, card)
		}
	}
	for mode, html := range liveAndOffline(t, releaseSnapshot(nil)) {
		card := element(t, html, "release-counts")
		if !strings.Contains(card, `<span class="stat-value unknown">unknown</span>`) || strings.Contains(card, "0 published") {
			t.Errorf("%s: unavailable card = %s", mode, card)
		}
		rel := section(t, html, "releases")
		if !strings.Contains(rel, `<strong>⚠ Release data unavailable</strong>`) || !strings.Contains(rel, `<p class="empty">No release versions observed.</p>`) ||
			strings.Contains(rel, "release-tiles") || strings.Contains(rel, "data-count") || strings.Contains(rel, "release-list") {
			t.Errorf("%s: unavailable section = %s", mode, rel)
		}
	}
}

func TestOfflineReleaseReportMakesNoRequests(t *testing.T) {
	html := render(t, Input{Repository: "o/r", Snapshot: releaseSnapshot(releaseOutcomes(staleObservation()))})
	for _, forbidden := range []string{"fetch(", "api/status", "XMLHttpRequest", "<img", "<link rel=\"stylesheet\"", "src=\"http"} {
		if strings.Contains(html, forbidden) {
			t.Errorf("offline report contains %q", forbidden)
		}
	}
	if !strings.Contains(html, `<time datetime="2026-12-18T12:00:00Z">2026-12-18 12:00:00 UTC</time>`) {
		t.Errorf("offline report lacks the frozen observation time")
	}
}

func TestReleaseOutcomesUseFactoryPanelTiles(t *testing.T) {
	outcomes := releaseOutcomes(releaseObservation())
	c := outcomes.Counts
	for mode, html := range liveAndOffline(t, releaseSnapshot(outcomes)) {
		tiles := element(t, section(t, html, "releases"), "release-tiles")
		for _, want := range []string{
			`<div class="stat" data-release-count="versions" data-count="4"><span class="label">Versions</span><span class="stat-value">4</span><span class="stat-sub">counted separately from tasks</span></div>`,
			`<div class="stat" data-release-count="published" data-count="2"><span class="label">Published</span><span class="stat-value">2</span><span class="stat-sub">1 recovered after a failed attempt</span></div>`,
			`<div class="stat" data-release-count="failed" data-count="1"><span class="label">Failed</span><span class="stat-value">1</span><span class="stat-sub">no release published</span></div>`,
			`<div class="stat" data-release-count="in_progress" data-count="1">`,
			`<div class="stat" data-release-count="unknown" data-count="0"><span class="label">Unresolved</span><span class="stat-value">0</span><span class="stat-sub">outcome not confirmed</span></div>`,
			fmt.Sprintf(`<div class="stat" data-release-count="attempts" data-count="%d"><span class="label">Attempts</span><span class="stat-value">%d</span><span class="stat-sub">%d failed</span></div>`, c.Attempts, c.Attempts, c.FailedAttempts),
		} {
			if !strings.Contains(tiles, want) {
				t.Errorf("%s: release tiles lack %q:\n%s", mode, want, tiles)
			}
		}
	}
	stale := releaseOutcomes(staleObservation())
	for mode, html := range liveAndOffline(t, releaseSnapshot(stale)) {
		tiles := element(t, section(t, html, "releases"), "release-tiles")
		if !strings.Contains(tiles, `data-release-count="unknown" data-count="1"`) || !strings.Contains(tiles, `data-release-count="failed" data-count="0"`) {
			t.Errorf("%s: stale tiles must keep the last counts: %s", mode, tiles)
		}
	}
	if stats := newReleases(nil, 0).Stats; stats != nil {
		t.Errorf("unavailable release data must not produce count tiles: %+v", stats)
	}
	css := pageAsset(t, "factory-panel.css")
	for _, rule := range []string{
		".release-head,.release-list>details.release>summary{display:grid;",
		`.release-list>details.release[open]>summary .release-toggle::before{content:"▾"}`,
		"@media (max-width:700px){.release-head{display:none}",
		".release-notice{margin:0 0 var(--s-3)}",
	} {
		if !strings.Contains(css, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
	if strings.Contains(pageAsset(t, "dashboard.css"), ".release-notice") {
		t.Error("restyled release notice must live in factory-panel.css")
	}
}

func TestReleaseChipsCoverUnknownValues(t *testing.T) {
	for state, want := range map[string]chipView{
		store.ReleaseStatePublished:  chipSucceeded,
		store.ReleaseStateFailed:     chipFailed,
		store.ReleaseStateInProgress: chipRunning,
		store.ReleaseStateUnknown:    chipUnknown,
		"":                           chipUnknown,
		"<b>":                        chipUnknown,
	} {
		if got := releaseChip(state); got != want {
			t.Errorf("releaseChip(%q) = %+v, want %+v", state, got, want)
		}
	}
	for outcome, want := range map[string]chipView{
		"success": chipSucceeded, "failure": chipFailed, "timed_out": chipFailed, "cancelled": chipInterrupted,
		"skipped": chipSkipped, "in_progress": chipRunning, "queued": chipRunning, "action_required": chipWaiting,
		"unknown": chipUnknown, "": chipUnknown, "<b>": chipUnknown,
	} {
		if got := outcomeChip(outcome); got != want {
			t.Errorf("outcomeChip(%q) = %+v, want %+v", outcome, got, want)
		}
	}
	evil := "v<script>x</script>"
	o := &store.ReleaseOutcomes{
		ObservedAt: *minutes(40),
		Coverage:   store.ReleaseCoverage{Releases: completeCoverage(40), Attempts: completeCoverage(40)},
		Counts:     store.ReleaseCounts{Versions: 1, Unknown: 1, Attempts: 1},
		Versions: []store.ReleaseVersion{{Tag: evil, LatestAt: *minutes(30), Attempts: []store.PublicationAttempt{
			{RunID: 7, Attempt: 1, Status: "completed", CreatedAt: *minutes(30), UpdatedAt: *minutes(31)},
		}}},
	}
	for mode, html := range liveAndOffline(t, releaseSnapshot(o)) {
		rel := section(t, html, "releases")
		if strings.Contains(rel, "<script>x") {
			t.Fatalf("%s: release tag rendered unescaped", mode)
		}
		for _, want := range []string{
			`data-tag="v&lt;script&gt;x&lt;/script&gt;" data-state="unknown">`,
			`<span class="chip is-unknown"><span aria-hidden="true">?</span>unresolved</span>`,
			`<tr class="publication" data-run="7" data-attempt="1" data-outcome="unknown"><td class="mono">7</td>`,
			`<td class="mono"><span class="unknown">unknown</span></td>`,
			`<td><span class="chip is-unknown"><span aria-hidden="true">?</span>unknown</span></td>`,
			`<span class="release-link mono"><span class="cov">no release page</span></span>`,
			`<span class="release-published mono"><span class="cov">not published</span></span>`,
		} {
			if !strings.Contains(rel, want) {
				t.Errorf("%s: release section lacks %q:\n%s", mode, want, rel)
			}
		}
		if strings.Contains(rel, "recovered</span>") {
			t.Errorf("%s: an unresolved version must not be marked recovered", mode)
		}
	}
}
