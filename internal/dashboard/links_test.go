package dashboard

import (
	"regexp"
	"strings"
	"testing"
)

func TestOnlyExternalLinksOpenANewTab(t *testing.T) {
	anchor := regexp.MustCompile(`<a\s[^>]*>`)
	_, pages := fullPages(t)
	for mode, page := range pages {
		var external, local int
		for _, tag := range anchor.FindAllString(page, -1) {
			if strings.Contains(tag, `href="https://`) {
				external++
				if !strings.Contains(tag, `target="_blank" rel="noopener"`) {
					t.Errorf("%s: external link stays in the dashboard tab: %s", mode, tag)
				}
				continue
			}
			local++
			if strings.Contains(tag, "target=") {
				t.Errorf("%s: dashboard link opens a new tab: %s", mode, tag)
			}
		}
		if external == 0 || local == 0 {
			t.Errorf("%s: %d external and %d local links, want both", mode, external, local)
		}
	}
}
