package dashboard

import (
	"regexp"
	"strings"
	"testing"
)

func TestThemeSwitchSitsInHeaderOfEveryView(t *testing.T) {
	_, pages := fullPages(t)
	button := `<button class="btn theme-switch" id="theme-switch" type="button" aria-label="Switch theme" title="Switch theme">`
	for mode, page := range pages {
		if strings.Count(page, button) != 1 || strings.Count(page, `id="theme-switch"`) != 1 {
			t.Fatalf("%s: the page must have exactly one theme switch", mode)
		}
		header := between(t, page, `<header class="fp-header">`, "</header>")
		requireAll(t, mode+" header", header, button, `<svg viewBox="0 0 24 24" aria-hidden="true"`, `<g class="icon-moon">`, `<g class="icon-sun">`)
		if strings.Index(page, button) > strings.Index(page, `<main id="view"`) {
			t.Errorf("%s: the theme switch must stay outside the swapped content", mode)
		}
	}
}

func TestThemeScriptRunsBeforeTheBodyRenders(t *testing.T) {
	_, pages := fullPages(t)
	script := "<script>\n(function(){\n" + pageAsset(t, "theme.js") + "})();\n</script>\n</head>"
	for mode, page := range pages {
		if strings.Count(page, script) != 1 {
			t.Errorf("%s: the theme script must be inline at the end of the head", mode)
		}
		if strings.Contains(between(t, page, "</head>", "</html>"), "localStorage") {
			t.Errorf("%s: only the theme script may use browser storage", mode)
		}
	}
	early, _, ok := strings.Cut(pageAsset(t, "theme.js"), `document.addEventListener("DOMContentLoaded"`)
	if !ok || !strings.Contains(early, `if(stored==="light"||stored==="dark"){root.setAttribute("data-theme",stored);}`) {
		t.Error("a valid stored theme must apply before the document finishes loading")
	}
}

func TestThemeScriptFollowsSystemUntilTheSwitchIsUsed(t *testing.T) {
	script := pageAsset(t, "theme.js")
	requireAll(t, "theme script", script,
		`window.matchMedia("(prefers-color-scheme: light)")`,
		`root.getAttribute("data-theme")||(system.matches?"light":"dark")`,
		`return theme==="light"?"dark":"light";`,
		`action="Switch to "+otherTheme()+" theme"`,
		"button.title=action;", `button.setAttribute("aria-label",action);`,
		`system.addEventListener("change",labelThemeSwitch);`,
	)
	if n := strings.Count(script, `setAttribute("data-theme"`); n != 2 {
		t.Errorf("data-theme is set in %d places, want the stored choice and the click", n)
	}
	last := -1
	for _, step := range []string{`addEventListener("click"`, "var theme=otherTheme();", `root.setAttribute("data-theme",theme);`, "labelThemeSwitch();\n      storeTheme(theme);"} {
		i := strings.LastIndex(script, step)
		if i < last || i < 0 {
			t.Errorf("click step %q is missing or out of order", step)
		}
		last = i
	}
}

func TestThemeScriptToleratesUnavailableStorage(t *testing.T) {
	script := pageAsset(t, "theme.js")
	guarded := []string{
		"try{return localStorage.getItem(key);}catch(err){return null;}",
		"try{localStorage.setItem(key,theme);}catch(err){return;}",
	}
	requireAll(t, "theme script", script, guarded...)
	if n := strings.Count(script, "localStorage"); n != len(guarded) {
		t.Errorf("localStorage is used %d times, want only %d guarded calls", n, len(guarded))
	}
}

func TestLiveRefreshLeavesThemeAlone(t *testing.T) {
	script := pageAsset(t, "live.js")
	for _, bad := range []string{"data-theme", "theme-switch", "documentElement", "document.body.replace", ".fp-header"} {
		if strings.Contains(script, bad) {
			t.Errorf("live refresh must not touch %q", bad)
		}
	}
}

func TestThemeSwitchStyles(t *testing.T) {
	css := pageAsset(t, "factory-panel.css")
	requireAll(t, "factory-panel.css", css,
		".theme-switch{display:inline-flex;flex:none;", "width:var(--target);height:var(--target);",
		`.theme-switch .icon-sun,[data-theme="light"] .theme-switch .icon-moon{display:none}`,
		`[data-theme="light"] .theme-switch .icon-sun{display:inline}`,
		`@media (prefers-color-scheme:light){:root:not([data-theme="dark"]) .theme-switch .icon-moon{display:none}:root:not([data-theme="dark"]) .theme-switch .icon-sun{display:inline}}`,
		".fp :focus-visible{outline:2px solid var(--info);", ".header-meta{display:flex;flex-wrap:wrap;",
	)
	if regexp.MustCompile(`\.theme-switch[^{]*\{[^}]*outline`).MatchString(css) {
		t.Error("the theme switch must keep the shared focus outline")
	}
}
