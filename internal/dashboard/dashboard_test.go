package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

var t0 = time.Date(2026, 12, 18, 10, 30, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func render(t *testing.T, in Input) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Render(&buf, in); err != nil {
		t.Fatalf("Render: %v", err)
	}
	return buf.String()
}

func finishedRun(i int) store.RunSummary {
	at := t0.Add(-time.Duration(i) * time.Minute)
	return store.RunSummary{
		RunID:       fmt.Sprintf("run-%03d", i),
		Kind:        store.KindIssue,
		IssueNumber: 1000 + i,
		Status:      store.StatusSucceeded,
		Stage:       store.StageCompleted,
		StartedAt:   at.Add(-time.Minute),
		UpdatedAt:   at,
		FinishedAt:  &at,
	}
}

func TestRenderEscapesUntrustedText(t *testing.T) {
	evil := `<script>alert("x")</script>`
	snap := &store.Snapshot{
		GeneratedAt: t0,
		Active: []store.RunSummary{{
			RunID: "run-1", Kind: store.KindIssue, IssueNumber: 7, Slot: 1,
			Status: store.StatusRunning, Stage: store.StageCoding,
			Branch:       "feat/" + evil,
			ProgressNote: "tool " + evil,
			Steps:        []store.Step{{Provider: "claude" + evil, Model: evil, Role: evil, LogFile: "/logs/" + evil + ".log"}},
		}},
		Waiting: []store.RunSummary{{RunID: evil, PRURL: "javascript:alert(2)"}},
		Recent: []store.RunSummary{{
			RunID: "run-2", ArchiveChange: evil, Status: store.StatusFailed,
			Summary: "summary " + evil, PRURL: `javascript:alert(1)`,
		}},
		Health: store.TelemetryHealth{LastError: evil},
	}
	snap.Aggregates = store.Aggregate(append(append([]store.RunSummary{}, snap.Active...), snap.Recent...), snap.GeneratedAt)
	snap.Tasks = store.SummarizeTasks(store.ReduceCycles(append(append([]store.RunSummary{}, snap.Active...), snap.Recent...), nil, t0), 0)
	out := render(t, Input{
		Repository: "o/r" + evil,
		Snapshot:   snap,
		Providers:  []ProviderPause{{Provider: evil, Paused: true, Reason: evil, Slots: []int{1}}},
	})
	if strings.Contains(out, evil) || strings.Contains(out, `alert("x")`) {
		t.Fatalf("untrusted text rendered unescaped:\n%s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Fatalf("expected escaped text in output")
	}
	if strings.Contains(out, `href="javascript:`) {
		t.Fatalf("unsafe PR URL rendered as a link")
	}
	if n := strings.Count(out, "<script"); n != 2 {
		t.Fatalf("script elements = %d, want 2", n)
	}
}

func TestWaitingPRAfterSlotReuse(t *testing.T) {
	current := activeSnap(12, t0).Active[0]
	run := store.RunSummary{
		RunID: "original-run", CycleID: "cycle-10", Kind: store.KindIssue, IssueNumber: 10, Slot: 1, Stage: store.StageWaitingMerge,
		Status: store.StatusRunning, PRURL: "https://github.com/o/r/pull/42", StartedAt: t0.Add(-time.Hour),
		SlotTransitions: []store.SlotTransition{{Slot: 0, Time: t0.Add(-time.Minute)}},
	}
	snap := groupedSnapshot(t0, []store.RunSummary{current, run})
	server := NewServer(ServerOptions{Slots: 2})
	server.Publish(snap)
	offline := render(t, Input{Slots: 2, Snapshot: snap})
	live := liveResponse(t, server, "/")
	active := dashboardSection(t, offline, "active")
	waiting := dashboardSection(t, offline, "waiting")
	if active != dashboardSection(t, live, "active") || waiting != dashboardSection(t, live, "waiting") {
		t.Fatal("live and offline sections differ after slot reuse")
	}
	if !strings.Contains(active, "#12") || strings.Contains(active, "#10") || strings.Contains(waiting, "#12") {
		t.Fatalf("unexpected assignments: active %s, waiting %s", active, waiting)
	}
	for _, want := range []string{
		run.RunID, "#10", `href="` + run.PRURL + `"`, `data-cycle="cycle-10"`, "waiting for merge",
		`data-stage="merge" data-state="active" aria-current="step"`, "2026-12-18T10:29:00Z",
	} {
		if !strings.Contains(waiting, want) {
			t.Errorf("waiting section missing %q", want)
		}
	}
	var status Status
	if err := json.Unmarshal([]byte(liveResponse(t, server, StatusPath)), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Active) != 1 || status.Active[0].IssueNumber != 12 || len(status.Waiting) != 1 ||
		status.Waiting[0].PRURL != run.PRURL || status.Waiting[0].Stage != run.Stage || status.Aggregates.Runs.Running != 2 {
		t.Fatalf("status after slot reuse: %+v", status)
	}
	run.SlotTransitions = append(run.SlotTransitions, store.SlotTransition{Slot: 2, Time: t0})
	run.Stage = store.StageFixing
	repair := groupedSnapshot(t0, []store.RunSummary{run, current})
	server.Publish(repair)
	for _, page := range []string{render(t, Input{Slots: 2, Snapshot: repair}), liveResponse(t, server, "/")} {
		active := dashboardSection(t, page, "active")
		if strings.Contains(page, `id="waiting"`) || !strings.Contains(slotArticle(t, active, 2), "#10") || strings.Contains(slotArticle(t, active, 1), "#10") {
			t.Error("reassigned repair should appear only in slot 2")
		}
	}
}

func slotArticle(t *testing.T, section string, slot int) string {
	t.Helper()
	_, after, ok := strings.Cut(section, fmt.Sprintf(`data-slot="%d"`, slot))
	card, _, closed := strings.Cut(after, "</article>")
	if !ok || !closed {
		t.Fatalf("missing slot %d in %s", slot, section)
	}
	return card
}

func dashboardPage(t *testing.T, page, name string) string {
	t.Helper()
	start := indexOrFail(t, page, `<section class="page blocks" id="page-`+name+`" data-page="`+name+`"`)
	depth := 0
	for _, tag := range sectionTag.FindAllStringIndex(page[start:], -1) {
		if page[start+tag[0]+1] != '/' {
			depth++
			continue
		}
		depth--
		if depth == 0 {
			return page[start : start+tag[1]]
		}
	}
	t.Fatalf("unterminated page %s", name)
	return ""
}

var sectionTag = regexp.MustCompile(`</?section\b[^>]*>`)

func dashboardSection(t *testing.T, page, id string) string {
	t.Helper()
	_, after, ok := strings.Cut(page, `<section id="`+id+`"`)
	_, body, opened := strings.Cut(after, ">")
	section, _, closed := strings.Cut(body, "</section>")
	if !ok || !opened || !closed {
		t.Fatalf("missing section %s", id)
	}
	return section
}

func TestRenderIsOfflineAndSelfContained(t *testing.T) {
	snap := groupedSnapshot(t0, []store.RunSummary{{
		RunID: "run-1", IssueNumber: 5, Status: store.StatusSucceeded,
		PRURL: "https://github.com/o/r/pull/9",
	}})
	out := render(t, Input{Repository: "o/r", Snapshot: snap})
	out = html.UnescapeString(out)
	icon := regexp.MustCompile(`<link rel="icon" type="image/svg\+xml" href="data:image/svg\+xml;base64,([^"]+)">`).FindStringSubmatch(out)
	if icon == nil {
		t.Fatal("missing embedded SVG favicon")
	}
	if want := string(panel.FaviconURL); !strings.HasSuffix(want, ","+icon[1]) {
		t.Fatalf("embedded favicon = %s, want %s", icon[1], want)
	}
	out = strings.Replace(out, icon[0], "", 1)
	for _, bad := range []*regexp.Regexp{
		regexp.MustCompile(`(?i)<script[^>]*\ssrc=`),
		regexp.MustCompile(`(?i)<link\b`),
		regexp.MustCompile(`(?i)@import`),
		regexp.MustCompile(`(?i)<img\b`),
		regexp.MustCompile(`(?i)url\(`),
	} {
		if bad.MatchString(out) {
			t.Fatalf("page references external assets (%s)", bad)
		}
	}
	for _, m := range regexp.MustCompile(`https?://[^"<\s]+`).FindAllString(out, -1) {
		if m != "https://github.com/o/r/pull/9" && m != "https://github.com/o/r/issues/5" {
			t.Fatalf("unexpected remote URL %q", m)
		}
	}
	if !strings.Contains(out, `<a href="https://github.com/o/r/pull/9" target="_blank" rel="noopener">`) {
		t.Fatalf("PR link missing")
	}
	if !strings.Contains(out, "<style>") || !strings.Contains(out, "<script>") {
		t.Fatalf("inline CSS or JavaScript missing")
	}
}

func TestRenderShowsTimesAsObserved(t *testing.T) {
	observed := t0.Add(-2 * time.Minute)
	next := time.Date(2026, 12, 18, 11, 0, 0, 0, time.FixedZone("X", 3*3600))
	snap := &store.Snapshot{GeneratedAt: t0.In(time.FixedZone("Y", -5*3600))}
	out := render(t, Input{Snapshot: snap, Providers: []ProviderPause{{
		Provider: "claude", Paused: true, Reason: "usage_limit",
		ObservedAt: observed, NextAttempt: next, Slots: []int{2, 1, 2},
	}}})
	for _, want := range []string{
		`Static snapshot observed at <time datetime="2026-12-18T10:30:00Z">2026-12-18 10:30:00 UTC</time>`,
		`Next attempt at <time datetime="2026-12-18T08:00:00Z">`,
		`observed at <time datetime="2026-12-18T10:28:00Z">`,
		`Provider reset <span class="unknown">unknown</span>`,
		"Recovery is pending until reported",
		"affected slots: 1, 2",
	} {
		if !strings.Contains(limitRow(t, out, "claude", "")+between(t, out, `<footer`, "</footer>"), want) {
			t.Errorf("missing %q", want)
		}
	}
	if n := pausedRows(out); n != 1 {
		t.Errorf("paused rows = %d, want 1", n)
	}
	if strings.Contains(strings.ToLower(out), "countdown") || strings.Contains(out, "setInterval") || strings.Contains(out, "Date.now") {
		t.Errorf("offline page must not count down or imply live recovery")
	}
}

func TestRenderRecoveredProviderIsNotPaused(t *testing.T) {
	out := render(t, Input{Snapshot: &store.Snapshot{GeneratedAt: t0}, Providers: []ProviderPause{{Provider: "codex", ObservedAt: t0}}})
	if pausedRows(out) != 0 || !strings.Contains(limitRow(t, out, "codex", ""), recoveredStatus) {
		t.Fatalf("recovered provider rendered wrongly")
	}
}

func TestRenderBoundsHistory(t *testing.T) {
	var recent []store.RunSummary
	for i := 0; i < 10; i++ {
		recent = append(recent, finishedRun(i))
	}
	out := render(t, Input{Snapshot: groupedSnapshot(t0, recent), HistoryLimit: 3})
	history := dashboardSection(t, out, "history")
	for i := 0; i < 10; i++ {
		has := strings.Contains(history, fmt.Sprintf(`data-cycle="cycle-run-%03d"`, i))
		if has != (i < 3) {
			t.Errorf("cycle-run-%03d shown = %v", i, has)
		}
	}
	if !strings.Contains(history, "Latest 3 of 10 finished tasks") {
		t.Errorf("history count missing")
	}

	var many []store.RunSummary
	for i := 0; i < DefaultHistoryLimit+5; i++ {
		many = append(many, finishedRun(i))
	}
	p := buildPage(Input{Snapshot: groupedSnapshot(t0, many)})
	if len(p.Tasks.History) != DefaultHistoryLimit || p.Tasks.Finished != DefaultHistoryLimit+5 {
		t.Errorf("default history = %d of %d, want %d of %d", len(p.Tasks.History), p.Tasks.Finished, DefaultHistoryLimit, DefaultHistoryLimit+5)
	}
}

func TestRenderExcludesTranscripts(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "issue-7-coder.log")
	const secret = "TRANSCRIPT-CONTENT-7f3a"
	if err := os.WriteFile(logPath, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := store.RunSummary{
		RunID: "run-1", CycleID: "cycle-7", IssueNumber: 7, Slot: 1, Status: store.StatusRunning, Stage: store.StageReviewing,
		Steps: []store.Step{
			{Role: "coder", Provider: "claude", LogFile: logPath},
			{Role: "reviewer", Provider: "codex", LogFile: logPath},
		},
	}
	out := render(t, Input{Snapshot: groupedSnapshot(t0, []store.RunSummary{run})})
	if strings.Contains(out, secret) {
		t.Fatalf("transcript content leaked into the page")
	}
	if n := strings.Count(taskPage(t, out, "cycle-7"), "\" data-copy-source=\""+logPath+"\">"+logPath+"</code>"); n != 2 {
		t.Fatalf("log path should be listed once per execution on the task page, got %d", n)
	}
	if strings.Contains(dashboardPage(t, out, "now"), logPath) {
		t.Fatal("Now lists a log path")
	}
}

func TestRenderMetricCoverage(t *testing.T) {
	run := store.RunSummary{
		RunID: "run-1", IssueNumber: 1, Status: store.StatusSucceeded, StartedAt: t0,
		Steps: []store.Step{
			{Provider: "claude", Role: "coder", CostUSD: ptr(0.0), InputTokens: ptr[int64](10), OutputTokens: ptr[int64](4)},
			{Provider: "codex", Role: "reviewer", InputTokens: ptr[int64](5), OutputTokens: ptr[int64](1)},
		},
	}
	snap := &store.Snapshot{GeneratedAt: t0, Recent: []store.RunSummary{run}, Aggregates: store.Aggregate([]store.RunSummary{run}, t0)}
	p := buildPage(Input{Snapshot: snap})
	if c := p.Total.Cost; c.Text != "$0.0000" || c.State != "partial" || c.Coverage != "1/2 measured" {
		t.Errorf("total cost = %+v", c)
	}
	if c := p.Total.Input; c.Text != "15" || c.State != "complete" {
		t.Errorf("input tokens = %+v", c)
	}
	var codex breakdownRow
	for _, r := range p.Usage[0].Rows {
		if r.Key == "codex" {
			codex = r
		}
	}
	if codex.Cost.Text != "unknown" || codex.Cost.State != "unknown" || codex.Cost.Coverage != "0/1 measured" {
		t.Errorf("codex cost = %+v", codex.Cost)
	}
	out := render(t, Input{Snapshot: snap})
	if !strings.Contains(out, `<span class="stat-sub partial">partial, measured on 1 of 2 steps</span>`) {
		t.Errorf("partial coverage not shown")
	}

	empty := buildPage(Input{})
	if empty.Total.Cost.State != "unknown" || empty.Total.Cost.Text != "unknown" {
		t.Errorf("empty cost = %+v", empty.Total.Cost)
	}
}

func TestRenderShowsActiveSlotsHistoryAndPRs(t *testing.T) {
	active := store.RunSummary{
		RunID: "run-a", IssueNumber: 42, Slot: 2, Status: store.StatusRunning, Stage: store.StageFixing,
		Branch: "feat/issue-42", PRURL: "https://github.com/o/r/pull/43", ProgressNote: "editing files", CurrentTurn: 3,
		Steps: []store.Step{{Provider: "agy", LogFile: "/logs/a.log"}},
	}
	done := finishedRun(1)
	done.PRURL = "https://github.com/o/r/pull/50"
	done.DurationMS = 90_500
	out := render(t, Input{Repository: "o/r", Slots: 3, Snapshot: groupedSnapshot(t0, []store.RunSummary{active, done})})
	for _, want := range []string{
		"o/r", `<strong class="slots-busy">1 / 3</strong> <span class="cov">busy</span>`, "#42", "feat/issue-42", "agy", "turn 3", "/logs/a.log",
		"https://github.com/o/r/pull/43", "https://github.com/o/r/pull/50", "#1001", "1m 31s",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestWriteFileReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := Path(dir)
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(path, Input{Repository: "o/r", Snapshot: &store.Snapshot{GeneratedAt: t0}}); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("<!DOCTYPE html>")) || !bytes.HasSuffix(bytes.TrimSpace(data), []byte("</html>")) {
		t.Fatalf("incomplete page written")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("leftover temporary files: %v", entries)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		if fi.Mode().Perm() != store.FilePerm {
			t.Fatalf("mode = %v, want %v", fi.Mode().Perm(), store.FilePerm)
		}
	}
}

func TestWriteFileReplacesWhileReaderIsOpen(t *testing.T) {
	path := Path(t.TempDir())
	page := func(repository string) Input {
		return Input{Repository: repository, Snapshot: &store.Snapshot{GeneratedAt: t0}}
	}
	if err := WriteFile(path, page("o/first-page")); err != nil {
		t.Fatal(err)
	}
	reader, err := openSharedReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()

	if err := WriteFile(path, page("o/second-page")); err != nil {
		t.Fatalf("replace while a reader is open: %v", err)
	}
	current, err := store.ReadSharedFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(current, []byte("o/second-page")) || bytes.Contains(current, []byte("o/first-page")) {
		t.Fatal("a new reader does not see the second page")
	}
	old, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(old, []byte("o/first-page")) || bytes.Contains(old, []byte("o/second-page")) ||
		!bytes.HasSuffix(bytes.TrimSpace(old), []byte("</html>")) {
		t.Fatal("the open reader does not see the whole first page")
	}
}

func TestStaticWarnsOnceAndRecovers(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	var mu sync.Mutex
	var warns []error
	s := NewStatic(Path(missing), StaticOptions{Repository: "o/r", Warn: func(err error) {
		mu.Lock()
		warns = append(warns, err)
		mu.Unlock()
	}})
	snap := &store.Snapshot{GeneratedAt: t0}
	s.Publish(snap)
	if err := s.Write(snap); err == nil {
		t.Fatal("expected write error")
	}
	if len(warns) != 1 {
		t.Fatalf("warnings = %d, want 1", len(warns))
	}
	if err := os.Mkdir(missing, 0o700); err != nil {
		t.Fatal(err)
	}
	s.Publish(snap)
	if len(warns) != 2 || !strings.Contains(warns[1].Error(), "recovered after 2") {
		t.Fatalf("recovery warning missing: %v", warns)
	}
}

func TestStaticRendersProvidersAndCopiesInput(t *testing.T) {
	path := Path(t.TempDir())
	s := NewStatic(path, StaticOptions{Repository: "o/r", Slots: 2})
	slots := []int{1, 2}
	s.SetProviders([]ProviderPause{{Provider: "claude", Paused: true, Slots: slots, ObservedAt: t0}})
	slots[0] = 9
	if err := s.Write(&store.Snapshot{GeneratedAt: t0}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "affected slots: 1, 2") {
		t.Fatalf("provider notice missing or aliased:\n%s", data)
	}
}

func TestStaticWithWriter(t *testing.T) {
	st, err := store.Open(t.TempDir(), "owner", "repo")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Recover(t0)
	if err != nil {
		t.Fatal(err)
	}
	path := Path(st.Dir())
	pub := NewStatic(path, StaticOptions{Repository: "owner/repo", Slots: 1, Warn: func(err error) { t.Errorf("warn: %v", err) }})
	w, err := store.NewWriter(st, rec, store.WriterOptions{Repository: "owner/repo", Slots: 1, OnSnapshot: pub.Publish})
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.Begin(store.RunSummary{Kind: store.KindIssue, IssueNumber: 77, Slot: 1, Stage: store.StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	r.Status, r.Stage, r.FinishedAt = store.StatusSucceeded, store.StageCompleted, &now
	r.PRURL = "https://github.com/owner/repo/pull/78"
	w.Update(r, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	if !strings.Contains(out, "#77") || !strings.Contains(out, "https://github.com/owner/repo/pull/78") || !strings.Contains(out, "No active runs.") {
		t.Fatalf("final dashboard does not show the finished run:\n%s", out)
	}
}

func TestRenderWriterError(t *testing.T) {
	if err := Render(failWriter{}, Input{}); err == nil {
		t.Fatal("expected error")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("boom") }

func TestDashboardInlineAssets(t *testing.T) {
	for name, body := range map[string]string{
		"offline": render(t, Input{}),
		"live":    liveResponse(t, NewServer(ServerOptions{}), "/"),
	} {
		for _, part := range []string{"<style>\n:root", "function localize(root)", "localize(document);"} {
			if strings.Count(body, part) != 1 {
				t.Errorf("%s: expected one copy of %q", name, part)
			}
		}
		if name == "live" {
			_, after, found := strings.Cut(body, "localize(document);")
			if !found || strings.Count(after, "localize(next);") != 1 {
				t.Error("expected live refresh to reuse timestamp localization after initial render")
			}
		}
	}
}
