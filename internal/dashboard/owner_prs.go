package dashboard

import (
	"slices"
	"strconv"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

type ownerPRsView struct {
	Read   panel.Clock
	Failed panel.Clock
	PRs    []ownerPRView
	Cards  []ownerPRView
}

type ownerPRView struct {
	Number      int
	Issue       int
	IssueURL    string
	PRURL       string
	PRLabel     string
	Title       string
	Status      string
	StatusLabel string
	Reason      string
	Resumable   bool
	Approved    bool
}

func newOwnerPRs(snap *store.Snapshot, repository string, slots []slotView) *ownerPRsView {
	if snap.OwnerPRs == nil || len(snap.OwnerPRs.PRs) == 0 && snap.OwnerPRs.FailedAt == nil {
		return nil
	}
	v := &ownerPRsView{}
	if at := snap.OwnerPRs.ObservedAt; at != nil {
		v.Read = panel.NewClock(*at, snap.GeneratedAt)
	}
	if at := snap.OwnerPRs.FailedAt; at != nil {
		v.Failed = panel.NewClock(*at, snap.GeneratedAt)
	}
	for _, pr := range snap.OwnerPRs.PRs {
		label := "Human review required"
		if pr.Status == store.OwnerPRResume {
			label = "Resume required"
		}
		view := ownerPRView{
			Number: pr.Number, PRURL: pr.URL, PRLabel: "PR #" + strconv.Itoa(pr.Number), Title: pr.Title,
			Issue: pr.IssueNumber, IssueURL: store.IssueLink(repository, pr.IssueNumber),
			Status: string(pr.Status), StatusLabel: label, Reason: pr.Reason, Resumable: pr.Resumable, Approved: pr.Approved,
		}
		v.PRs = append(v.PRs, view)
		slot := slices.IndexFunc(slots, func(card slotView) bool { return store.SamePR(card.PRURL, pr.URL) })
		if slot < 0 {
			v.Cards = append(v.Cards, view)
			continue
		}
		slots[slot].Hold = &view
	}
	return v
}
