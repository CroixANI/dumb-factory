package hub

import (
	"strings"
	"testing"

	"dumb-factory/internal/fleet"
)

func TestRowCountsPRsThatNeedTheOwner(t *testing.T) {
	quiet, one, two := activeRepository("o/quiet"), activeRepository("o/one"), activeRepository("o/two")
	quiet.WaitingPRs = 3
	one.OwnerPRs, one.NeedsAttention = 1, true
	two.OwnerPRs, two.NeedsAttention = 2, true
	two.Pauses = []fleet.Pause{{Provider: "codex"}}
	snap := snapshot(quiet, one, two)
	page := render(t, snap)
	if text := plainText(row(t, page, "o/quiet")); strings.Contains(text, "need") {
		t.Errorf("merge waits count as PRs that need the owner: %s", text)
	}
	requireAll(t, "one PR", plainText(row(t, page, "o/one")), "! 1 PR needs you")
	last := row(t, page, "o/two")
	requireAll(t, "two PRs", plainText(last), "! 2 PRs need you ! ")
	requireAll(t, "alert style", last, `<p class="repo-alert" data-owner-prs>`)

	status := readStatus(t, newTestServer(t, snap))
	for i, want := range []int{0, 1, 2} {
		if got := status.Repositories[i]; got.OwnerPRs != want || got.NeedsAttention != (want > 0) {
			t.Errorf("status of %s = %d PRs, attention %v; want %d", got.Repository, got.OwnerPRs, got.NeedsAttention, want)
		}
	}
}
