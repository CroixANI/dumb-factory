package dashboard

import (
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const staleMark = `<span class="limit-old">stale</span>`

func readingAged(provider string, age time.Duration, windows []store.LimitWindow) store.ProviderLimits {
	return store.ProviderLimits{Provider: provider, ObservedAt: t0.Add(-age), Windows: windows}
}

func TestLimitRowTurnsStaleAfterThirtyMinutes(t *testing.T) {
	windows := limitPair(72, t0.Add(177*time.Minute), 60, t0.Add(100*time.Hour))
	for name, c := range map[string]struct {
		age   time.Duration
		stale bool
	}{
		"just below": {30*time.Minute - time.Second, false},
		"at":         {30 * time.Minute, false},
		"just above": {30*time.Minute + time.Second, true},
	} {
		snap := limitsSnapshot(readingAged("claude", c.age, windows))
		for mode, page := range shellPages(t, "o/r", snap, nil) {
			row := limitRow(t, page, "claude", "")
			requireAll(t, name+" "+mode, row, "5h 72%", "wk 60%", `aria-valuenow="72"`,
				`5h resets <time datetime="2026-12-18T13:27:00Z"`, `wk resets <time datetime="2026-12-22T14:30:00Z"`, ` title="read at `)
			marks := []string{"at this pace", "limit-tick", "limit-alert", "limit-strong", "of the window elapsed"}
			for _, mark := range marks {
				if strings.Contains(row, mark) == c.stale {
					t.Errorf("%s, %s: stale = %t, row has %q = %t: %s", name, mode, c.stale, mark, !c.stale, row)
				}
			}
			if strings.Contains(row, staleMark) != c.stale {
				t.Errorf("%s, %s: want stale mark = %t: %s", name, mode, c.stale, row)
			}
			if strings.Contains(page, `id="attention"`) == c.stale {
				t.Errorf("%s, %s: want needs attention = %t", name, mode, !c.stale)
			}
			if c.stale {
				requireAll(t, name+" "+mode+" mark", row,
					`<span><strong class="mono limit-name">claude</strong> `+staleMark+`</span><span class="mono limit-used">`,
					`aria-valuetext="72% used, stale"`)
			}
		}
	}
}

func TestStaleFullWindowDoesNotHighlightTheRow(t *testing.T) {
	snap := limitsSnapshot(readingAged("claude", 45*time.Minute, limitPair(100, t0.Add(time.Hour), 100, t0.Add(time.Hour))))
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row := limitRow(t, page, "claude", "")
		requireAll(t, mode+" full stale window", row, `<li class="limit" `, staleMark, `<span>5h 100%</span> · <span>wk 100%</span>`)
		if strings.Contains(row, "limit-strong") {
			t.Errorf("%s: a stale full window stands out: %s", mode, row)
		}
	}
}

func TestStaleRowKeepsThePause(t *testing.T) {
	snap, pauses := waitingSlots(t)
	snap.ProviderLimits[0].ObservedAt = slotAt(-30)
	snap.ProviderLimits[0].Windows = limitPair(100, slotAt(90), 72, slotAt(6000))
	for mode, page := range pausedPages(t, 4, snap, pauses) {
		row := limitRow(t, page, "antigravity", "claude-gpt")
		requireAll(t, mode+" paused stale row", row, `<li class="limit limit-alert limit-paused"`, `data-status="paused"`, `data-reason="quota"`,
			`data-retry-at="2026-12-18T09:40:00Z"`, staleMark, "Quota exhausted · usage_limit", "Next attempt at", "Provider reset", "affected slots: 1, 2", "Recovery is pending",
			`aria-valuetext="100% used, stale"`)
		for _, mark := range []string{"limit-strong", "limit-tick", "at this pace"} {
			if strings.Contains(row, mark) {
				t.Errorf("%s: a paused stale row has %q: %s", mode, mark, row)
			}
		}
		attention := dashboardSection(t, page, "attention")
		requireAll(t, mode+" paused attention", attention, `data-attention="slot"`, "waiting on antigravity Claude/GPT")
		if strings.Contains(attention, `data-attention="limit"`) {
			t.Errorf("%s: a stale reading needs attention: %s", mode, attention)
		}
	}
}

func TestStaleRowWithAPassedReset(t *testing.T) {
	snap := limitsSnapshot(readingAged("claude", 3*time.Hour, limitPair(90, t0.Add(-time.Hour), 40, t0.Add(100*time.Hour))))
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row := limitRow(t, page, "claude", "")
		requireAll(t, mode+" passed reset", row, staleMark,
			`<span>5h 90%</span> <span class="limit-old">out of date</span> · <span>wk 40%</span></span>`,
			`aria-valuetext="90% used, out of date"`, "5h window ended <time")
		if strings.Count(row, ">stale<") != 1 || strings.Count(row, "out of date</span>") != 1 {
			t.Errorf("%s: a mark is repeated: %s", mode, row)
		}
	}
}

func TestStaleWeeklyOnlyRow(t *testing.T) {
	snap := limitsSnapshot(readingAged("codex", 45*time.Minute, []store.LimitWindow{limitWindow(store.LimitWindowWeekly, 60, t0.Add(100*time.Hour))}))
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row := limitRow(t, page, "codex", "")
		requireAll(t, mode+" stale weekly only", row, `<li class="limit" `,
			`<span><strong class="mono limit-name">codex</strong> `+staleMark+`</span>`+limitUsed+`<span>wk 60%</span></span></div>`,
			`aria-label="codex weekly window"`, `aria-valuetext="60% used, stale"`, `<p class="limit-note">wk resets <time`, ` title="read at `)
		requireWeeklyOnly(t, mode, row)
		for _, mark := range []string{"at this pace", "limit-tick", "limit-strong", "no data yet"} {
			if strings.Contains(row, mark) {
				t.Errorf("%s: a stale weekly row has %q: %s", mode, mark, row)
			}
		}
		if strings.Contains(page, `id="attention"`) {
			t.Errorf("%s: a stale reading needs attention", mode)
		}
	}
}

func TestStaleMarkNeedsAMeasuredReading(t *testing.T) {
	reset := t0.Add(time.Hour)
	unmeasured := store.LimitWindow{Kind: store.LimitWindow5h, DurationSeconds: store.LimitWindow5hSeconds, ResetsAt: &reset}
	snap := limitsSnapshot(
		readingAged("empty", time.Hour, nil),
		readingAged("reset", time.Hour, []store.LimitWindow{unmeasured}),
		readingAged("partial", time.Hour, []store.LimitWindow{unmeasured, limitWindow(store.LimitWindowWeekly, 15, t0.Add(72*time.Hour))}),
	)
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		for _, provider := range []string{"empty", "reset"} {
			if row := limitRow(t, page, provider, ""); strings.Contains(row, "stale") {
				t.Errorf("%s: a row without a percentage is stale: %s", mode, row)
			}
		}
		requireAll(t, mode+" partial reading", limitRow(t, page, "partial", ""), staleMark, "no data yet", `aria-valuetext="no data yet"`)
	}
}
