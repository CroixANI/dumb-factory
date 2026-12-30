package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const (
	darkTokens  = `:root,[data-theme="dark"]{`
	lightTokens = `[data-theme="light"]{`
	systemLight = `@media (prefers-color-scheme:light){:root:not([data-theme="dark"]){`
)

func pageAsset(t *testing.T, name string) string {
	t.Helper()
	data, err := pageFiles.ReadFile(name)
	if err != nil {
		data, err = panel.Files.ReadFile(name)
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func tokenBlock(t *testing.T, css, opening string) (string, map[string]string) {
	t.Helper()
	_, after, ok := strings.Cut(css, opening)
	if !ok {
		t.Fatalf("missing token block %q", opening)
	}
	body, _, ok := strings.Cut(after, "}")
	if !ok {
		t.Fatalf("unterminated token block %q", opening)
	}
	tokens := map[string]string{}
	for _, decl := range strings.Split(body, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(decl), ":")
		if found && strings.HasPrefix(name, "--") {
			tokens[name] = value
		}
	}
	return opening + body + "}", tokens
}

func shellSnapshot() *store.Snapshot {
	active := store.RunSummary{
		RunID: "run-a", Kind: store.KindIssue, IssueNumber: 42, Slot: 1, Status: store.StatusRunning,
		Stage: store.StageCoding, StartedAt: t0, UpdatedAt: t0, Steps: []store.Step{{Role: "coder", Provider: "claude"}},
	}
	waiting := store.RunSummary{
		RunID: "run-w", Kind: store.KindIssue, IssueNumber: 41, Status: store.StatusRunning, Stage: store.StageWaitingMerge,
		PRURL: "https://github.com/o/r/pull/7", StartedAt: t0.Add(-time.Hour), UpdatedAt: t0, Slot: 2,
		SlotTransitions: []store.SlotTransition{{Slot: 0, Time: t0.Add(-time.Minute)}},
	}
	snap := groupedSnapshot(t0, []store.RunSummary{active, waiting, finishedRun(3)})
	snap.UpdatedAt = t0.Add(-time.Minute)
	return snap
}

func shellPages(t *testing.T, repository string, snap *store.Snapshot, pauses []ProviderPause) map[string]string {
	t.Helper()
	server := NewServer(ServerOptions{Repository: repository, Slots: 2})
	server.Publish(snap)
	server.SetProviders(pauses)
	return map[string]string{
		"offline": render(t, Input{Repository: repository, Slots: 2, Snapshot: snap, Providers: pauses}),
		"live":    liveResponse(t, server, "/"),
	}
}

func between(t *testing.T, page, start, end string) string {
	t.Helper()
	_, after, ok := strings.Cut(page, start)
	inner, _, closed := strings.Cut(after, end)
	if !ok || !closed {
		t.Fatalf("missing %s…%s", start, end)
	}
	return inner
}

func TestFactoryPanelTokensMatchDesignReference(t *testing.T) {
	design, err := os.ReadFile(filepath.Join("..", "..", "docs", "design", "factory-panel.css"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, line := range strings.Split(string(design), "\n") {
		if line != "" && !strings.HasPrefix(line, ".demo-bar") {
			want = append(want, line)
		}
	}
	got := strings.Split(strings.TrimSuffix(pageAsset(t, "factory-panel.css"), "\n"), "\n")
	if !slices.Equal(got, want) {
		t.Fatal("embedded factory-panel.css differs from docs/design/factory-panel.css")
	}
}

func TestFactoryPanelThemes(t *testing.T) {
	css := pageAsset(t, "factory-panel.css")
	dark, darkSet := tokenBlock(t, css, darkTokens)
	light, lightSet := tokenBlock(t, css, lightTokens)
	system, systemSet := tokenBlock(t, css, systemLight)
	if len(darkSet) < 20 {
		t.Fatalf("dark tokens = %v", darkSet)
	}
	if !strings.Contains(dark, "color-scheme:dark") || !strings.Contains(light, "color-scheme:light") || !strings.Contains(system, "color-scheme:light") {
		t.Error("theme blocks must declare their colour scheme")
	}
	for name := range darkSet {
		if lightSet[name] == "" {
			t.Errorf("light theme lacks %s", name)
		}
	}
	if len(lightSet) != len(darkSet) || !mapsEqual(lightSet, systemSet) {
		t.Errorf("forced and system light themes differ: %v vs %v", lightSet, systemSet)
	}
	for _, name := range []string{"--bg", "--surface", "--text", "--muted", "--ok", "--warn", "--bad", "--info"} {
		if darkSet[name] == lightSet[name] {
			t.Errorf("%s is the same in both themes", name)
		}
	}
	if strings.Index(css, darkTokens) > strings.Index(css, lightTokens) || strings.Index(css, lightTokens) > strings.Index(css, systemLight) {
		t.Error("a forced light theme must follow the default dark tokens and precede the system rule")
	}

	rest := strings.NewReplacer(dark, "", light, "", system, "").Replace(css)
	hex := regexp.MustCompile(`#[0-9A-Fa-f]{3,8}\b|rgba?\(|hsla?\(`)
	if hex.MatchString(rest) {
		t.Errorf("factory-panel.css uses a colour outside the theme tokens: %q", hex.FindString(rest))
	}
	blocks := pageAsset(t, "limits.css") + pageAsset(t, "dashboard.css")
	if hex.MatchString(blocks) {
		t.Errorf("dashboard.css uses a literal colour: %q", hex.FindString(blocks))
	}
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`(--[a-z0-9-]+):`).FindAllStringSubmatch(css, -1) {
		defined[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`var\((--[a-z0-9-]+)\)`).FindAllStringSubmatch(css+blocks, -1) {
		if !defined[m[1]] {
			t.Errorf("undefined token %s", m[1])
		}
	}

	for mode, page := range shellPages(t, "o/r", shellSnapshot(), nil) {
		if !strings.Contains(page, "<html lang=\"en\">\n") {
			t.Errorf("%s: the page must follow the system theme without forcing data-theme", mode)
		}
		style := between(t, page, "<style>\n", "</style>")
		if style != css+blocks {
			t.Errorf("%s: inline styles differ from the embedded assets", mode)
		}
		if !strings.Contains(page, `<body class="fp"`) {
			t.Errorf("%s: body lacks the Factory Panel root class", mode)
		}
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestShellUsesOneTemplatePerBlock(t *testing.T) {
	for _, name := range []string{
		"header", "mode", "connection", "blocks", "footer",
		"snapshot", "sections", "now-page", "history-page", "usage-page", "task-pages",
		"distribution", "history", "releases", "attention", "slots", "waiting", "limits", "today", "summary", "open-tasks", "task-usage", "usage",
	} {
		if pageTemplate().Lookup(name) == nil {
			t.Errorf("missing block template %q", name)
		}
	}
}

func TestShellBlockOrder(t *testing.T) {
	pauses := []ProviderPause{{Provider: "claude", Paused: true, Reason: "usage_limit", ObservedAt: t0, NextAttempt: t0.Add(time.Hour), Slots: []int{1}}}
	pages := shellPages(t, "o/r", shellSnapshot(), pauses)
	for mode, page := range pages {
		order := []string{
			`<header class="fp-header">`, `<nav class="seg sections" id="sections"`, "</header>", `<main id="view" class="blocks">`,
			`id="page-now"`, `<section id="attention"`, `<section id="active"`, `<section id="waiting"`, `<section id="limits"`, `<section id="today"`,
			`id="page-history"`, `id="task-counts"`, `aria-label="History view"`, `<section id="tasks">`, `<section id="history">`, `<section id="releases"`,
			`id="page-usage"`, `<section id="trend" aria-label="Daily trend">`, `<section id="usage">`, `<details class="usage-more" id="usage-details" data-key="usage-details">`, `<section id="usage-keys">`, `<section id="summary">`, `<section id="task-usage">`,
			`<section id="task-view"`, `<footer class="fp-footer" id="footer">`, `id="snapshot"`, "</main>",
		}
		if mode == "live" {
			order = slices.Insert(order, 3, `<div class="banner" id="connection"`)
		}
		last := -1
		for _, marker := range order {
			i := strings.Index(page, marker)
			if i < 0 || strings.Count(page, marker) != 1 {
				t.Fatalf("%s: marker %q missing or repeated", mode, marker)
			}
			if i < last {
				t.Errorf("%s: %q is out of order", mode, marker)
			}
			last = i
		}
		if n := pausedRows(dashboardSection(t, page, "limits")); n != 1 {
			t.Errorf("%s: paused rows = %d, want 1", mode, n)
		}
	}
	for _, id := range []string{"today", "trend", "summary", "tasks", "history", "task-usage", "usage", "usage-keys"} {
		if dashboardSection(t, pages["offline"], id) != dashboardSection(t, pages["live"], id) {
			t.Errorf("block %s differs between live and offline views", id)
		}
	}
	if sharedFooter(t, pages["offline"]) != sharedFooter(t, pages["live"]) {
		t.Error("footer differs between live and offline views")
	}
}

func TestShellHeaderModeBadgeAndConnectionBanner(t *testing.T) {
	pages := shellPages(t, "owner/repo", shellSnapshot(), nil)
	offline, live := pages["offline"], pages["live"]
	changed := `<div class="meta" id="data-change" data-updated="2026-12-18T10:29:00Z"><span class="label">Last data change</span><time datetime="2026-12-18T10:29:00Z">`
	for mode, page := range pages {
		header := between(t, page, `<header class="fp-header">`, "</header>")
		for _, want := range []string{`<span class="label">dumb-factory</span><h1>owner/repo</h1>`, `<div class="header-meta">`, changed} {
			if !strings.Contains(header, want) {
				t.Errorf("%s header missing %q", mode, want)
			}
		}
		if strings.Contains(between(t, page, "<main", "</main>"), "data-mode=") {
			t.Errorf("%s: mode badge must stay outside the swapped content", mode)
		}
	}

	offlineHeader := between(t, offline, `<header class="fp-header">`, "</header>")
	if !strings.Contains(offlineHeader, `<span class="badge is-offline" data-mode="offline"><span aria-hidden="true">◼</span>Offline snapshot</span>`) {
		t.Error("offline header lacks the Offline snapshot badge")
	}
	for _, unwanted := range []string{`data-mode="live"`, `data-mode="lost"`, `id="connection"`, "data-last-check", "Last check", "Connection lost"} {
		if strings.Contains(offline, unwanted) {
			t.Errorf("offline page contains live element %q", unwanted)
		}
	}

	liveHeader := between(t, live, `<header class="fp-header">`, "</header>")
	for _, want := range []string{
		`<span class="badge is-live" data-mode="live"><span aria-hidden="true">●</span>Live</span>`,
		`<span class="badge is-lost" data-mode="lost" hidden><span aria-hidden="true">⚠</span>Connection lost</span>`,
		`<span class="label">Last check</span><span data-last-check>at page load</span>`,
	} {
		if !strings.Contains(liveHeader, want) {
			t.Errorf("live header missing %q", want)
		}
	}
	if strings.Contains(live, `data-mode="offline"`) || strings.Contains(live, "Offline snapshot") {
		t.Error("live page shows the offline badge")
	}
	banner := `<div class="banner" id="connection" role="status" hidden><strong>⚠ Connection lost</strong><span>Showing the last snapshot. Last successful check <span data-last-check>at page load</span>.</span></div>`
	if !strings.Contains(live, banner) {
		t.Error("live page lacks the hidden connection banner")
	}
	if strings.Index(live, banner) > strings.Index(live, `<main id="view"`) || strings.Index(live, banner) < strings.Index(live, "</header>") {
		t.Error("connection banner must sit between the header and the swapped content")
	}
	for _, hook := range []string{
		`document.querySelectorAll("[data-mode]")`, `document.querySelectorAll("[data-last-check]")`,
		`badges[i].hidden=(badges[i].getAttribute("data-mode")==="lost")!==lost`,
		"checks[j].textContent=lastGood.toLocaleTimeString()", `document.getElementById("connection")`, "banner.hidden=!lost",
		"localize(changed);",
	} {
		if !strings.Contains(live, hook) {
			t.Errorf("live script missing %q", hook)
		}
	}
	_, init, _ := strings.Cut(live, "async function poll(){")
	if !strings.Contains(init, "connection(false);\n  tick();") {
		t.Error("live script must show the connected state on load")
	}
	css := pageAsset(t, "factory-panel.css")
	for _, rule := range []string{"[hidden]{display:none!important}", ".is-live,", ".is-lost{color:var(--warn)}", ".is-interrupted,.is-free,.is-offline{color:var(--muted)}", ".banner{", ".badge{"} {
		if !strings.Contains(css, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
}

func TestShellHeaderWithoutRepositoryOrSnapshot(t *testing.T) {
	page := render(t, Input{})
	header := between(t, page, `<header class="fp-header">`, "</header>")
	if !strings.Contains(header, "<h1>dashboard</h1>") || !strings.Contains(header, `<span class="label">Last data change</span><span class="unknown">unknown</span>`) {
		t.Errorf("empty header = %s", header)
	}
	if !strings.Contains(page, "<title>dumb-factory</title>") {
		t.Error("title without a repository changed")
	}
}

func TestShellEscapesUntrustedText(t *testing.T) {
	evil := `<script>alert("x")</script>`
	snap := shellSnapshot()
	snap.Health.LastError = evil
	pages := shellPages(t, "o/r"+evil, snap, []ProviderPause{{Provider: evil, Paused: true, Reason: evil, ObservedAt: t0, Slots: []int{1}}})
	for mode, page := range pages {
		if strings.Contains(page, evil) || strings.Contains(page, `alert("x")`) {
			t.Fatalf("%s: untrusted text rendered unescaped", mode)
		}
		for _, want := range []string{
			"<h1>o/r&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;</h1>",
			"<title>dumb-factory · o/r&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;</title>",
			"last error: &lt;script&gt;",
		} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: missing escaped %q", mode, want)
			}
		}
		if n := strings.Count(page, "<script"); n != 2 {
			t.Errorf("%s: script elements = %d, want 2", mode, n)
		}
	}
	if !strings.Contains(pages["live"], `data-repository="o/r&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;"`) {
		t.Error("live repository attribute is not escaped")
	}
}

func TestShellHasNoInlineStylesAndFitsNarrowScreens(t *testing.T) {
	inline := regexp.MustCompile(`(?i)\sstyle\s*=`)
	scrolled := regexp.MustCompile(`<div class="(?:scroll|table-wrap)(?: [^"]*)?"[^>]*><table`)
	pauses := []ProviderPause{{Provider: "claude", Paused: true, ObservedAt: t0, Slots: []int{1}}}
	for mode, page := range shellPages(t, "o/r", shellSnapshot(), pauses) {
		if inline.MatchString(page) {
			t.Errorf("%s: page uses inline styles", mode)
		}
		tables, wrapped := strings.Count(page, "<table"), len(scrolled.FindAllString(page, -1))
		if tables == 0 || tables != wrapped {
			t.Errorf("%s: %d tables, %d inside scroll containers", mode, tables, wrapped)
		}
	}
	if !strings.Contains(pageAsset(t, "factory-panel.css"), ".table-wrap{overflow-x:auto;") {
		t.Error("factory-panel.css lost the scrolling table wrapper")
	}
	blocks := pageAsset(t, "limits.css") + pageAsset(t, "dashboard.css")
	for _, rule := range []string{
		".scroll{overflow-x:auto;max-width:100%", ".container>*,.blocks>*{min-width:0}",
		"@media (max-width:700px){.container{", "overflow-wrap:anywhere",
	} {
		if !strings.Contains(blocks, rule) {
			t.Errorf("dashboard.css missing %q", rule)
		}
	}
	if !strings.Contains(pageAsset(t, "factory-panel.css"), "@media (max-width:700px){:root{--target:44px}}") {
		t.Error("factory-panel.css lost the narrow touch target rule")
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "template.HTML") || strings.Contains(string(src), "template.CSS") {
			t.Errorf("%s bypasses template escaping", name)
		}
	}
}

func TestShellOfflineIsSelfContained(t *testing.T) {
	page := render(t, Input{Repository: "o/r", Snapshot: shellSnapshot(), Providers: []ProviderPause{{
		Provider: "claude", Paused: true, ObservedAt: t0, NextAttempt: t0.Add(time.Hour), Slots: []int{1},
	}}})
	for _, bad := range []string{"fetch(", "XMLHttpRequest", "setInterval", "setTimeout", "data-deadline", "@import", "url(", "@font-face", "<link rel=\"stylesheet\"", " src="} {
		if strings.Contains(page, bad) {
			t.Errorf("offline page contains %q", bad)
		}
	}
	for _, m := range regexp.MustCompile(`https?://[^"<\s]+`).FindAllString(page, -1) {
		if !strings.HasPrefix(m, "https://github.com/o/r/pull/") && !strings.HasPrefix(m, "https://github.com/o/r/issues/") {
			t.Errorf("unexpected remote URL %q", m)
		}
	}
	if !strings.Contains(page, `Next attempt at <time datetime="2026-12-18T11:30:00Z">2026-12-18 11:30:00 UTC</time>`) {
		t.Error("offline retry time is not absolute")
	}
}
