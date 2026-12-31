package dashboard

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func ownerSnapshot() *store.Snapshot {
	snap, _ := fullSnapshot()
	observed := slotAt(58)
	snap.OwnerPRs = &store.OwnerPRs{ObservedAt: &observed, PRs: []store.OwnerPR{
		{Number: 41, URL: "https://github.com/o/r/pull/41", Title: "Add search", IssueNumber: 31, Status: store.OwnerPRHumanReview, Reason: "review limit reached (3/3)", HoldLabels: []string{"automation-stopped"}},
		{Number: 42, URL: "https://github.com/o/r/pull/42", IssueNumber: 32, Status: store.OwnerPRHumanReview, Reason: "reviewer failed", HoldLabels: []string{"automation-stopped"}, Resumable: true},
		{Number: 45, URL: "https://github.com/o/r/pull/45", IssueNumber: 33, Status: store.OwnerPRResume, Reason: "the review has not started", Resumable: true},
		{Number: 44, URL: "https://github.com/o/r/pull/44", Status: store.OwnerPRHumanReview, HoldLabels: []string{"needs-human-review"}},
	}}
	return snap
}

func ownerPages(t *testing.T, snap *store.Snapshot) (map[string]string, Status) {
	t.Helper()
	server := NewServer(ServerOptions{Repository: "o/r", Slots: fullSlots})
	server.Publish(snap)
	return map[string]string{
		"offline": render(t, Input{Repository: "o/r", Slots: fullSlots, Snapshot: snap}),
		"live":    liveResponse(t, server, "/"),
	}, statusBody(t, []byte(liveResponse(t, server, "/api/status")))
}

func ownerCard(t *testing.T, waiting, number string) string {
	t.Helper()
	return between(t, waiting, `data-owner-pr="`+number+`"`, "</article>")
}

func TestOwnerPRsComeFirstInEveryView(t *testing.T) {
	snap := ownerSnapshot()
	pages, status := ownerPages(t, snap)
	if !reflect.DeepEqual(status.OwnerPRs, snap.OwnerPRs) {
		t.Errorf("status API = %+v, want %+v", status.OwnerPRs, snap.OwnerPRs)
	}
	for mode, page := range pages {
		attention := dashboardSection(t, page, "attention")
		requireAll(t, mode+" attention", attention, `data-attention="owner-prs" data-count="4"`, "4 PRs need you",
			`href="https://github.com/o/r/pull/41"`, "PR #41", "PR #42", "PR #45", "PR #44")
		if first := indexOrFail(t, attention, `<li `); !strings.HasPrefix(attention[first:], `<li data-attention="owner-prs"`) {
			t.Errorf("%s: the PR line is not the first attention line", mode)
		}
		waiting := dashboardSection(t, page, "waiting")
		if n := strings.Count(waiting, `class="slot owner-pr"`); n != 4 {
			t.Fatalf("%s: owner cards = %d, want 4", mode, n)
		}
		if indexOrFail(t, waiting, `data-owner-pr="44"`) > indexOrFail(t, waiting, `data-key="waiting-card:`) {
			t.Errorf("%s: a merge wait comes before a PR that needs the owner", mode)
		}
		requireAll(t, mode+" waiting", waiting, "1 PR waiting for merge.", "4 PRs need you", "read from GitHub")
		requireAll(t, mode+" limit card", ownerCard(t, waiting, "41"), "Human review required", "Add search", "Reason: review limit reached (3/3)",
			`href="https://github.com/o/r/issues/31"`, `href="https://github.com/o/r/pull/41"`, "Fix the PR by hand.")
		requireAll(t, mode+" failure card", ownerCard(t, waiting, "42"), "Reason: reviewer failed", "<code>dumb-factory resume --pr 42</code>")
		requireAll(t, mode+" resume card", ownerCard(t, waiting, "45"), "Resume required", "Reason: the review has not started", "<code>dumb-factory resume --pr 45</code>")
		unknown := ownerCard(t, waiting, "44")
		requireAll(t, mode+" unknown card", unknown, `Reason: <span class="unknown">unknown</span>`, "Fix the PR by hand.")
		for _, card := range []string{unknown, ownerCard(t, waiting, "41")} {
			if strings.Contains(card, "resume --pr") {
				t.Errorf("%s: a card offers a resume that does not apply: %s", mode, card)
			}
		}
		if strings.Contains(unknown, "/issues/") || strings.Contains(waiting, "data-stale") {
			t.Errorf("%s: the page shows an unknown issue or a stale list", mode)
		}
	}
}

func TestHeldMergeWaitHasOneCard(t *testing.T) {
	snap, _ := fullSnapshot()
	observed := slotAt(58)
	snap.OwnerPRs = &store.OwnerPRs{ObservedAt: &observed, PRs: []store.OwnerPR{{Number: 43, URL: fullWaitingPR, Status: store.OwnerPRHumanReview, HoldLabels: []string{"needs-human-review"}}}}
	pages, status := ownerPages(t, snap)
	if len(status.WaitingPRs) != 0 || len(status.OwnerPRs.PRs) != 1 {
		t.Errorf("status API waits = %+v, owner PRs = %+v", status.WaitingPRs, status.OwnerPRs)
	}
	for mode, page := range pages {
		waiting := dashboardSection(t, page, "waiting")
		if strings.Count(waiting, "<article") != 1 || strings.Contains(waiting, "waiting for merge") {
			t.Errorf("%s: the PR has more than one card: %s", mode, waiting)
		}
		requireAll(t, mode+" attention", dashboardSection(t, page, "attention"), "1 PR needs you")
	}
}

func TestOwnerPRsShowAFailedRead(t *testing.T) {
	snap := ownerSnapshot()
	failed := slotAt(59)
	snap.OwnerPRs.FailedAt = &failed
	pages, status := ownerPages(t, snap)
	if status.OwnerPRs.FailedAt == nil || !status.OwnerPRs.ObservedAt.Equal(slotAt(58)) {
		t.Errorf("status API = %+v", status.OwnerPRs)
	}
	for mode, page := range pages {
		waiting := dashboardSection(t, page, "waiting")
		requireAll(t, mode, waiting, "data-stale", "GitHub read failed", "the list can be out of date",
			slotAt(58).Format(time.RFC3339), slotAt(59).Format(time.RFC3339), `data-owner-pr="41"`)
	}
}

func TestOwnerPRsStayAbsentWithoutEntries(t *testing.T) {
	observed := slotAt(58)
	for name, prs := range map[string]*store.OwnerPRs{"no read": nil, "empty": {ObservedAt: &observed, PRs: []store.OwnerPR{}}} {
		pages, _ := ownerPages(t, &store.Snapshot{GeneratedAt: slotAt(60), OwnerPRs: prs})
		for mode, page := range pages {
			for _, unwanted := range []string{`id="waiting"`, `id="attention"`, "need you", "needs you"} {
				if strings.Contains(page, unwanted) {
					t.Errorf("%s %s: the page has %q", name, mode, unwanted)
				}
			}
		}
	}
}

func TestOwnerPRTextIsEscaped(t *testing.T) {
	const hostile = `</p><script>alert("x")</script>`
	observed := slotAt(58)
	pages, _ := ownerPages(t, &store.Snapshot{GeneratedAt: slotAt(60), OwnerPRs: &store.OwnerPRs{ObservedAt: &observed, PRs: []store.OwnerPR{
		{Number: 41, URL: `javascript:alert(1)`, Title: hostile, Reason: hostile, Status: store.OwnerPRStatus(`"` + hostile)},
	}}})
	for mode, page := range pages {
		if strings.Contains(page, hostile) || strings.Contains(page, `href="javascript:`) {
			t.Errorf("%s: the page contains unescaped text", mode)
		}
		requireAll(t, mode, ownerCard(t, dashboardSection(t, page, "waiting"), "41"), "&lt;script&gt;")
	}
}

func TestOwnerPRTextWrapsOnNarrowScreens(t *testing.T) {
	page := render(t, Input{Repository: "o/r", Slots: fullSlots, Snapshot: ownerSnapshot()})
	requireAll(t, "style", page,
		".owner-note{font-size:var(--fs-data);overflow-wrap:anywhere}",
		".owner-pr>p{margin:0;font-size:var(--fs-data);overflow-wrap:anywhere}",
		`[data-page="now"] .slot-head{flex-wrap:wrap;`,
	)
}
