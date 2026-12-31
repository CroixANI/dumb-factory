package dashboard

import (
	"strconv"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

type ownerPRsView struct {
	Read   panel.Clock
	Failed panel.Clock
	PRs    []ownerPRView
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
}

func newOwnerPRs(snap *store.Snapshot, repository string) *ownerPRsView {
	if snap.OwnerPRs == nil || len(snap.OwnerPRs.PRs) == 0 {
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
		v.PRs = append(v.PRs, ownerPRView{
			Number: pr.Number, PRURL: pr.URL, PRLabel: "PR #" + strconv.Itoa(pr.Number), Title: pr.Title,
			Issue: pr.IssueNumber, IssueURL: store.IssueLink(repository, pr.IssueNumber),
			Status: string(pr.Status), StatusLabel: label, Reason: pr.Reason, Resumable: pr.Resumable,
		})
	}
	return v
}
