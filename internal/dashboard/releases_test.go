package dashboard

import (
	"context"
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

func TestReportsShowOneCardPerReleaseVersion(t *testing.T) {
	o := releaseObservation()
	o.Attempts[1].DisplayTitle = "Release | release/0.0.2 <script>alert(1)</script>"
	o.Attempts[1].Event = "milestone"
	o.Attempts[1].HeadBranch = "main"
	for mode, html := range liveAndOffline(t, releaseSnapshot(releaseOutcomes(o))) {
		rel := section(t, html, "releases")
		requireAll(t, mode, rel,
			`data-state="current"`,
			`<h3 class="sr-only">Release outcomes</h3>`,
			`<article class="release" data-key="release:release/0.0.2" data-tag="release/0.0.2" data-state="published">`,
			`<span class="release-name"><strong class="mono"><a id="release-page:release/0.0.2" href="https://github.com/o/r/releases/tag/release/0.0.2" target="_blank" rel="noopener">release/0.0.2</a></strong></span>`,
			`<span class="release-chips"><span class="chip is-succeeded"><span aria-hidden="true">✓</span>released</span> <span class="chip is-recovered"><span aria-hidden="true">↻</span>recovered</span></span>`,
			`<span class="chip is-failed"><span aria-hidden="true">✕</span>failed</span>`,
			`<span class="chip is-running"><span aria-hidden="true">●</span>in progress</span>`,
			`<span class="release-fact" data-fact="published"><time datetime="2026-12-18T10:50:00Z" title="2026-12-18 10:50:00 UTC" data-short>Dec 18, 2026, 10:50 UTC</time></span>`,
			`<span class="release-fact" data-fact="published">not published</span>`,
			`<span class="release-fact" data-fact="attempts"><a id="release-run:release/0.0.2" href="`+releaseRunURL+`11/attempts/2" target="_blank" rel="noopener">2 attempts · 1 failed</a></span>`,
			`<strong class="mono">release/0.0.3</strong>`,
			`<p class="cov release-unassigned" data-key="release-unassigned">1 attempt not assigned to a version · <a id="release-unassigned-run" href="`+releaseRunURL+`50/attempts/1" target="_blank" rel="noopener">latest run</a></p>`,
		)
		if n := strings.Count(rel, `<article class="release" `); n != 4 {
			t.Errorf("%s: cards = %d, want one per version", mode, n)
		}
		if card := versionRow(t, html, "release/0.0.4"); strings.Contains(card, `data-fact="attempts"`) {
			t.Errorf("%s: a version without failures must not count attempts: %s", mode, card)
		}
		for _, bad := range []string{
			"<details", "<summary", "<table", "▸", "release-tiles", "data-release-count", "release-head", "release-coverage",
			"Observed at", "counted separately from tasks", `</span>published</span>`, "release page", "release-limit", "<script>", "alert(1)",
		} {
			if strings.Contains(rel, bad) {
				t.Errorf("%s: release section keeps %q:\n%s", mode, bad, rel)
			}
		}
	}
}

func TestReleaseCardsListFivePullRequests(t *testing.T) {
	version := func(tag string, n int) store.ReleaseVersion {
		v := publishedVersion(tag, t0)
		v.PullRequests = []store.ReleasePullRequest{}
		for i := 0; i < n; i++ {
			v.PullRequests = append(v.PullRequests, store.ReleasePullRequest{Number: 90 - i, URL: "https://github.com/o/r/pull/1", MergedAt: t0})
		}
		return v
	}
	cases := map[string]struct {
		count int
		want  string
	}{
		"v0":  {0, `<p class="release-prs">0 PRs merged.</p>`},
		"v1":  {1, `<p class="release-prs">1 PR merged: #90.</p>`},
		"v5":  {5, `<p class="release-prs">5 PRs merged: #90, #89, #88, #87, #86.</p>`},
		"v6":  {6, `<p class="release-prs">6 PRs merged: #90, #89, #88, #87, #86 and 1 more.</p>`},
		"v36": {36, `<p class="release-prs">36 PRs merged: #90, #89, #88, #87, #86 and 31 more.</p>`},
	}
	var versions []store.ReleaseVersion
	for tag, tc := range cases {
		versions = append(versions, version(tag, tc.count))
	}
	versions = append(versions, publishedVersion("unread", t0))
	for mode, page := range liveAndOffline(t, versionsSnapshot(t0, store.ReleaseCounts{Versions: len(versions)}, versions...)) {
		for tag, tc := range cases {
			card := versionRow(t, page, tag)
			requireAll(t, mode+" "+tag, card, tc.want)
			if strings.Contains(card, "/pull/") {
				t.Errorf("%s %s: pull requests must be plain text: %s", mode, tag, card)
			}
		}
		requireAll(t, mode+" unread", versionRow(t, page, "unread"), `<p class="release-prs">PRs merged: `+uncollectedLabel+`</p>`)
	}
}

func TestReleaseCardsLinkTheLatestRun(t *testing.T) {
	early := publication(20, 1, 1, "v1", "failure")
	rerun := publication(20, 2, 1, "v1", "failure")
	rerun.StartedAt = minutes(30)
	newer := publication(21, 1, 10, "v1", "failure")
	unlinked := publication(22, 1, 5, "v2", "failure")
	unlinked.URL = ""
	foreign := publication(23, 1, 5, "v3", "failure")
	foreign.URL = "https://evil.example/run"
	versions := []store.ReleaseVersion{
		{Tag: "v1", State: store.ReleaseStateFailed, FailedAttempts: 3, Attempts: []store.PublicationAttempt{early, rerun, newer}},
		{Tag: "v2", State: store.ReleaseStateFailed, FailedAttempts: 1, Attempts: []store.PublicationAttempt{unlinked}},
		{Tag: "v3", State: store.ReleaseStateFailed, FailedAttempts: 1, Attempts: []store.PublicationAttempt{foreign}},
	}
	snap := versionsSnapshot(t0, store.ReleaseCounts{Versions: 5, Failed: 3}, versions...)
	snap.Releases.Unassigned = []store.PublicationAttempt{early, unlinked}
	for mode, page := range liveAndOffline(t, snap) {
		requireAll(t, mode+" rerun", versionRow(t, page, "v1"),
			`<a id="release-run:v1" href="`+releaseRunURL+`20/attempts/2" target="_blank" rel="noopener">3 attempts · 3 failed</a>`)
		for _, tag := range []string{"v2", "v3"} {
			card := versionRow(t, page, tag)
			requireAll(t, mode+" "+tag, card, `<span class="release-fact" data-fact="attempts">1 attempt · 1 failed</span>`)
			if strings.Contains(card, "href") || strings.Contains(card, "evil.example") {
				t.Errorf("%s: %s links an unusable run: %s", mode, tag, card)
			}
		}
		requireAll(t, mode+" page", section(t, page, "releases"),
			`<p class="cov" id="release-limit">Showing 3 of 5.</p>`,
			`<p class="cov release-unassigned" data-key="release-unassigned">2 attempts not assigned to a version</p>`)
	}
}

func TestReportsShowStaleAndUnavailableReleaseData(t *testing.T) {
	for mode, html := range liveAndOffline(t, releaseSnapshot(releaseOutcomes(staleObservation()))) {
		rel := section(t, html, "releases")
		requireAll(t, mode+" stale", rel,
			`data-state="stale"`,
			`<div class="banner release-notice" id="release-state"><strong>⚠ Stale release data</strong><span>The last GitHub check at <time datetime="2026-12-18T12:00:00Z">`,
			`showing data last read completely at <time datetime="2026-12-18T11:10:00Z">`,
			`data-key="release:release/0.0.2"`,
		)
		if strings.Contains(rel, "forbidden") || strings.Contains(rel, "release-recent") {
			t.Errorf("%s: stale section = %s", mode, rel)
		}
	}
	for mode, html := range liveAndOffline(t, releaseSnapshot(nil)) {
		rel := section(t, html, "releases")
		if !strings.Contains(rel, `<strong>⚠ Release data unavailable</strong>`) || !strings.Contains(rel, "counts stay unknown rather than zero") || !strings.Contains(rel, `<p class="empty">No release versions observed.</p>`) ||
			strings.Contains(rel, "data-count") || strings.Contains(rel, "release-list") || strings.Contains(rel, "release-unassigned") {
			t.Errorf("%s: unavailable section = %s", mode, rel)
		}
	}
}

func TestReleaseCardsSayWhenAttemptsArePartlyRead(t *testing.T) {
	const line = `<p class="cov" id="release-attempts-partial">Publication attempts are incomplete: earlier failures may be missing.</p>`
	partly := func(o store.ReleaseObservation, reason string) store.ReleaseObservation {
		o.Coverage.Attempts = store.SourceCoverage{State: store.CoveragePartial, Reason: reason, CheckedAt: minutes(40)}
		return o
	}
	unfailed := releaseObservation()
	unfailed.Attempts = []store.PublicationAttempt{publication(13, 1, 30, "release/0.0.4", "success")}
	staleReleases := partly(staleObservation(), store.CoverageReasonIncomplete)
	neverReleases := partly(releaseObservation(), store.CoverageReasonIncomplete)
	neverReleases.Releases = nil
	neverReleases.Coverage.Releases = store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonForbidden, CheckedAt: minutes(40)}
	failedRead := func(releases []store.ReleaseRecord) store.ReleaseObservation {
		return store.ReleaseObservation{
			Repository: "o/r",
			ObservedAt: *minutes(90),
			Releases:   releases,
			Coverage: store.ReleaseCoverage{Releases: completeCoverage(90),
				Attempts: store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonRateLimited, CheckedAt: minutes(90)}},
		}
	}
	unassigned := releaseObservation()
	unassigned.Attempts = unassigned.Attempts[:1]
	nothingRead := releaseObservation()
	nothingRead.Attempts = nil
	cases := map[string]struct {
		releases *store.ReleaseOutcomes
		state    string
		partial  bool
		failed   bool
	}{
		"partly read, then a failed read": {mergedOutcomes(t, partly(releaseObservation(), store.CoverageReasonIncomplete),
			failedRead(releaseObservation().Releases)), ReleaseDataCurrent, true, true},
		"unassigned only, then a failed read": {mergedOutcomes(t, partly(unassigned, store.CoverageReasonIncomplete),
			failedRead(unassigned.Releases)), ReleaseDataCurrent, true, false},
		"complete, then a failed read": {mergedOutcomes(t, releaseObservation(), failedRead(releaseObservation().Releases)), ReleaseDataStale, false, true},
		"attempts never read":          {mergedOutcomes(t, failedRead(nothingRead.Releases)), ReleaseDataCurrent, false, false},
		"incomplete with failures":     {releaseOutcomes(partly(releaseObservation(), store.CoverageReasonIncomplete)), ReleaseDataCurrent, true, true},
		"incomplete without failures":  {releaseOutcomes(partly(unfailed, store.CoverageReasonIncomplete)), ReleaseDataCurrent, true, false},
		"retention":                    {releaseOutcomes(partly(unfailed, store.CoverageReasonRetention)), ReleaseDataCurrent, true, false},
		"limit":                        {releaseOutcomes(partly(releaseObservation(), store.CoverageReasonLimit)), ReleaseDataCurrent, true, true},
		"failed read":                  {releaseOutcomes(partly(releaseObservation(), store.CoverageReasonError)), ReleaseDataCurrent, true, true},
		"complete":                     {releaseOutcomes(releaseObservation()), ReleaseDataCurrent, false, true},
		"complete without failures":    {releaseOutcomes(unfailed), ReleaseDataCurrent, false, false},
		"stale":                        {releaseOutcomes(staleObservation()), ReleaseDataStale, false, true},
		"stale releases, partly read":  {releaseOutcomes(staleReleases), ReleaseDataStale, true, true},
		"releases never read":          {releaseOutcomes(neverReleases), ReleaseDataUnavailable, true, true},
		"no observation":               {nil, ReleaseDataUnavailable, false, false},
	}
	for name, tc := range cases {
		for mode, html := range liveAndOffline(t, releaseSnapshot(tc.releases)) {
			rel := section(t, html, "releases")
			requireAll(t, mode+" "+name, rel, `data-state="`+tc.state+`"`)
			want := 0
			if tc.partial {
				want = 1
			}
			if n := strings.Count(rel, line); n != want || strings.Count(rel, "attempts are incomplete") != want {
				t.Errorf("%s %s: incomplete lines = %d, want %d:\n%s", mode, name, n, want, rel)
			}
			if tc.partial && strings.Index(rel, line) > strings.Index(rel, `id="release-list"`) {
				t.Errorf("%s %s: the line must stand above the cards:\n%s", mode, name, rel)
			}
			if got := strings.Contains(rel, " failed</"); got != tc.failed {
				t.Errorf("%s %s: cards count failures = %v, want %v:\n%s", mode, name, got, tc.failed, rel)
			}
		}
	}
}

func mergedOutcomes(t *testing.T, observations ...store.ReleaseObservation) *store.ReleaseOutcomes {
	t.Helper()
	st, err := store.Open(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Recover(*minutes(0))
	if err != nil {
		t.Fatal(err)
	}
	w, err := store.NewWriter(st, rec, store.WriterOptions{Repository: "o/r", Slots: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range observations {
		if !w.RecordReleases(o) {
			t.Fatal("release observation was not accepted")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	out, ok := w.ReleaseOutcomes()
	if !ok {
		t.Fatal("no release outcomes")
	}
	return &out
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

func TestReleaseCardsUseFactoryPanelRules(t *testing.T) {
	css := pageAsset(t, "factory-panel.css")
	requireAll(t, "factory-panel.css", css,
		".release-list{display:flex;flex-direction:column;gap:var(--s-3);",
		".release{display:flex;flex-direction:column;gap:var(--s-2);min-width:0;border:1px solid var(--line);padding:14px;overflow-wrap:anywhere}",
		".release-name{display:flex;flex:1 1 auto;",
		".release-facts{font:12px/1.5 var(--font-mono);color:var(--muted)}",
		`.release-fact+.release-fact::before{content:"\a0· "}`,
		"@media (max-width:700px){.release a,.release-unassigned>a{display:inline-block;min-width:var(--target);padding:15px 0;margin:-15px 0}}",
		".release-notice{margin:0 0 var(--s-3)}",
	)
	for _, gone := range []string{"release-head", "release-toggle", "release-stats", "details.release"} {
		if strings.Contains(css+pageAsset(t, "dashboard.css"), gone) {
			t.Errorf("styles keep %q", gone)
		}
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
		requireAll(t, mode, rel,
			`data-tag="v&lt;script&gt;x&lt;/script&gt;" data-state="unknown">`,
			`<strong class="mono">v&lt;script&gt;x&lt;/script&gt;</strong>`,
			`<span class="chip is-unknown"><span aria-hidden="true">?</span>unresolved</span>`,
			`<span class="release-fact" data-fact="published">not published</span>`,
		)
		if strings.Contains(rel, "recovered</span>") || strings.Contains(rel, "href") {
			t.Errorf("%s: unresolved version = %s", mode, rel)
		}
	}
}
