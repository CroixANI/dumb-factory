package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func (c *contentsReports) recordLimits(windows ...store.LimitWindow) {
	c.t.Helper()
	c.write(func(w *store.Writer) {
		if !w.RecordLimits("claude", t0, []store.ProviderLimits{{Source: "claude_rate_limits", Windows: windows}}) {
			c.t.Error("limit reading was not accepted")
		}
	})
}

func (c *contentsReports) requireLimitRow(stage string, want ...string) {
	c.t.Helper()
	for mode, page := range c.pages() {
		row := limitRow(c.t, page, "claude", "")
		requireAll(c.t, stage+" "+mode, row, append(want, `read at <time datetime="2026-12-18T10:30:00Z"`)...)
		if strings.Contains(row, "no data yet") {
			c.t.Errorf("%s %s: a measured share is labelled: %s", stage, mode, row)
		}
	}
}

func TestCollectedLimitsReachThePage(t *testing.T) {
	for name, tc := range map[string]struct {
		hours, week float64
		want        []string
	}{
		"used": {15, 7, []string{`<span>5h 15%</span> · <span>wk 7%</span></span>`, `aria-valuenow="15"`}},
		"full": {100, 7, []string{`<li class="limit limit-alert"`, `<span class="limit-strong">5h 100%</span> · <span>wk 7%</span></span>`, `aria-valuenow="100"`}},
		"zero": {0, 0, []string{`<span>5h 0%</span> · <span>wk 0%</span></span>`, `aria-valuetext="0% used, 60% of the window elapsed"`}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newContentsReports(t, "owner/repo")
			c.recordLimits(limitPair(tc.hours, t0.Add(2*time.Hour), tc.week, t0.Add(72*time.Hour))...)
			c.requireLimitRow("first run", tc.want...)
			c.session()
			c.requireLimitRow("restart", tc.want...)
		})
	}
}

func TestCollectedLimitsKeepAMissingWindowUnknown(t *testing.T) {
	c := newContentsReports(t, "owner/repo")
	c.recordLimits(limitWindow(store.LimitWindowWeekly, 7, t0.Add(72*time.Hour)))
	for mode, page := range c.pages() {
		row := limitRow(t, page, "claude", "")
		requireAll(t, mode, row, limitUsed+`<span>wk 7%</span></span></div>`, `aria-label="claude weekly window"`)
		requireWeeklyOnly(t, mode, row)
		if strings.Contains(row, "no data yet") {
			t.Errorf("%s: a missing window is labelled: %s", mode, row)
		}
	}
	var status struct {
		ProviderLimits []store.ProviderLimits `json:"provider_limits"`
	}
	if err := json.Unmarshal([]byte(liveResponse(t, c.live, "/api/status")), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.ProviderLimits) != 1 || len(status.ProviderLimits[0].Windows) != 1 || status.ProviderLimits[0].Windows[0].Kind != store.LimitWindowWeekly {
		t.Errorf("limits = %+v, want only the weekly window", status.ProviderLimits)
	}
}

func TestRestoredLimitsTurnStale(t *testing.T) {
	c := newContentsReports(t, "owner/repo")
	c.recordLimits(limitPair(72, t0.Add(177*time.Minute), 60, t0.Add(100*time.Hour))...)
	want := []string{"5h 72%", "wk 60%"}
	c.requireLimitRow("run", want...)
	for mode, page := range c.pages() {
		if strings.Contains(limitRow(t, page, "claude", ""), staleMark) {
			t.Errorf("%s: a new reading is stale", mode)
		}
	}
	c.clock = t0.Add(31 * time.Minute)
	c.session()
	c.requireLimitRow("restart", append(want, staleMark)...)
}
