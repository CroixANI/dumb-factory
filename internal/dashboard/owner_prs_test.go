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
		{Number: 47, URL: "https://github.com/o/r/pull/47", IssueNumber: 32, Status: store.OwnerPRHumanReview, Reason: "reviewer failed", HoldLabels: []string{"automation-stopped"}, Resumable: true},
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
			`href="https://github.com/o/r/pull/41"`, "PR #41", "PR #47", "PR #45", "PR #44")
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
			`href="https://github.com/o/r/issues/31"`, `href="https://github.com/o/r/pull/41"`, "Check the PR on GitHub, then fix or finish it by hand.")
		requireAll(t, mode+" failure card", ownerCard(t, waiting, "47"), "Reason: reviewer failed", "<code>dumb-factory resume --pr 47</code>")
		requireAll(t, mode+" resume card", ownerCard(t, waiting, "45"), "Resume required", "Reason: the review has not started", "<code>dumb-factory resume --pr 45</code>")
		unknown := ownerCard(t, waiting, "44")
		requireAll(t, mode+" unknown card", unknown, `Reason: <span class="unknown">unknown</span>`, "Check the PR on GitHub, then fix or finish it by hand.")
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

func TestApprovedDraftCardNamesTheManualStep(t *testing.T) {
	observed := slotAt(58)
	approved := store.OwnerPR{Number: 48, URL: "https://github.com/o/r/pull/48", Status: store.OwnerPRHumanReview, Reason: "the review approved the PR, but it is still a Draft", Approved: true}
	resumable := approved
	resumable.Number, resumable.URL, resumable.Status, resumable.Resumable = 49, "https://github.com/o/r/pull/49", store.OwnerPRResume, true
	pages, _ := ownerPages(t, &store.Snapshot{GeneratedAt: slotAt(60), OwnerPRs: &store.OwnerPRs{ObservedAt: &observed, PRs: []store.OwnerPR{approved, resumable}}})
	for mode, page := range pages {
		waiting := dashboardSection(t, page, "waiting")
		card := ownerCard(t, waiting, "48")
		requireAll(t, mode, card, "Reason: the review approved the PR, but it is still a Draft", "Mark it ready for review by hand only if its head and base are still the reviewed ones and it is a Draft without a hold label or a merge conflict.")
		if strings.Contains(card, "resume --pr") || strings.Contains(card, "fix or finish it") {
			t.Errorf("%s: the card names a step that does not apply: %s", mode, card)
		}
		requireAll(t, mode+" resumable", ownerCard(t, waiting, "49"), "<code>dumb-factory resume --pr 49</code>")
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

func TestOwnerPRsReportAFailedReadWithoutEntries(t *testing.T) {
	observed, failed := slotAt(58), slotAt(59)
	for name, prs := range map[string]*store.OwnerPRs{
		"first read":                  {FailedAt: &failed},
		"refresh after an empty list": {ObservedAt: &observed, FailedAt: &failed, PRs: []store.OwnerPR{}},
	} {
		pages, _ := ownerPages(t, &store.Snapshot{GeneratedAt: slotAt(60), OwnerPRs: prs})
		for mode, page := range pages {
			waiting := dashboardSection(t, page, "waiting")
			requireAll(t, name+" "+mode, waiting, "data-stale", "GitHub read failed", "PRs that need you can be missing", failed.Format(time.RFC3339))
			if prs.ObservedAt == nil {
				requireAll(t, name+" "+mode, waiting, `GitHub read time <span class="unknown">unknown</span>`)
			} else {
				requireAll(t, name+" "+mode, waiting, "last read from GitHub", observed.Format(time.RFC3339))
			}
			for _, unwanted := range []string{`id="attention"`, "0 PRs", "PRs need you", "<article"} {
				if strings.Contains(waiting, unwanted) || unwanted == `id="attention"` && strings.Contains(page, unwanted) {
					t.Errorf("%s %s: the page has %q", name, mode, unwanted)
				}
			}
		}
	}
}

func TestHeldPRInASlotHasOneCard(t *testing.T) {
	const prURL = "https://github.com/o/r/pull/46"
	observed := slotAt(58)
	run := store.RunSummary{RunID: "held", CycleID: "held", Kind: store.KindIssue, IssueNumber: 36, Slot: 1, Stage: store.StageWaitingMerge,
		Status: store.StatusRunning, StartedAt: slotAt(1), UpdatedAt: slotAt(58), PRURL: prURL}
	snap := &store.Snapshot{GeneratedAt: slotAt(60), Active: []store.RunSummary{run}, OwnerPRs: &store.OwnerPRs{ObservedAt: &observed, PRs: []store.OwnerPR{
		{Number: 46, URL: prURL, IssueNumber: 36, Status: store.OwnerPRHumanReview, Reason: "<b>", HoldLabels: []string{"needs-human-review"}},
	}}}
	pages, status := ownerPages(t, snap)
	if len(status.OwnerPRs.PRs) != 1 {
		t.Errorf("status API = %+v", status.OwnerPRs)
	}
	for mode, page := range pages {
		if strings.Count(page, `data-owner-pr="46"`) != 1 || strings.Contains(page, `id="waiting"`) {
			t.Fatalf("%s: the PR does not have exactly one card", mode)
		}
		requireAll(t, mode+" slot", dashboardSection(t, page, "active"), "is-held", `data-owner-pr="46"`, "Human review required", "Reason: &lt;b&gt;", "Check the PR on GitHub, then fix or finish it by hand.")
		requireAll(t, mode+" attention", dashboardSection(t, page, "attention"), `data-count="1"`, "1 PR needs you", `href="`+prURL+`"`)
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
