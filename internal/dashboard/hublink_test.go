package dashboard

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestHubLinkIsHiddenUntilTheHubServesThePage(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		header := between(t, page, `<header class="fp-header">`, "</header>")
		requireAll(t, mode+" header", header, `<div><a class="label" id="hub-link" href="../../../" hidden><span aria-hidden="true">← </span>All repositories</a><span class="label">dumb-factory</span><h1>`)
		requireAll(t, mode+" page", page, pageAsset(t, "hublink.js"))
	}
	requireAll(t, "hublink.js", pageAsset(t, "hublink.js"), `document.getElementById("hub-link");`, "hubLink.hidden=false;", "hubLink.nextElementSibling.hidden=true;")
	if strings.Contains(pageAsset(t, "live.js"), "hub-link") {
		t.Error("a live update must leave the hub link alone")
	}
	requireAll(t, "styles", pageAsset(t, "dashboard.css"), ".fp-header>div:first-child>span.label,", "#hub-link{display:inline-block;")
}

func TestHubLinkMatchesOnlyHubAddresses(t *testing.T) {
	script := pageAsset(t, "hublink.js")
	pattern := strings.ReplaceAll(between(t, script, "if(/", "/.test(window.location.pathname)"), `\/`, "/")
	hubAddress := regexp.MustCompile(pattern)
	for address, overview := range map[string]string{
		"http://hub/r/o/r/":                                "http://hub/",
		"http://hub/r/croixani/dumb.fact_1/":               "http://hub/",
		"http://host/factories/r/o/r/":                     "http://host/factories/",
		"http://127.0.0.1:8080/":                           "",
		"file:///state/dumb-factory/r/o/dashboard.html":    "",
		"file:///home/r/state/dumb-factory/dashboard.html": "",
		"file:///C:/state/dumb-factory/o/r/dashboard.html": "",
	} {
		page, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if hubAddress.MatchString(page.Path) != (overview != "") {
			t.Errorf("the link is shown at %s = %v", address, overview == "")
		}
		if overview == "" {
			continue
		}
		if target, err := page.Parse("../../../"); err != nil || target.String() != overview {
			t.Errorf("the link at %s leads to %s, %v, want %s", address, target, err, overview)
		}
	}
}
