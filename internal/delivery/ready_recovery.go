package delivery

import (
	"context"
	"errors"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/repoid"
)

func (d *Delivery) RecoverReady(ctx context.Context, listed github.OpenPRClaim) (*readypr.Recovered, error) {
	return d.recoverReady(ctx, github.NewClient(nil), listed)
}

func (d *Delivery) recoverReady(ctx context.Context, gh *github.Client, listed github.OpenPRClaim) (*readypr.Recovered, error) {
	repo := d.cfg.Repo
	if d.worker.repairReady == nil || !strings.EqualFold(listed.Repo, repo) || !matchesIdlePR(repo, listed.Number, listed.URL) ||
		len(listed.Issues) != 1 {
		return nil, nil
	}
	if d.registry.watched(listed.URL) {
		return nil, readypr.ErrHeld
	}
	ev, err := gh.FetchPREligibilityEvidence(ctx, repo, listed.Number)
	if err != nil {
		return nil, err
	}
	if ev.State != "OPEN" || ev.CrossRepository || !strings.EqualFold(ev.HeadRepo, repo) || ev.BaseRef != "main" ||
		ev.Author != ev.Viewer || len(agentProviders(ev.Labels)) != 1 ||
		git.ValidateBranchName(ev.HeadRef) != nil || !automationAdmitsBranch(ev.HeadRef, 0) {
		return nil, nil
	}
	if ev.Draft || AutomationHeld(ev) {
		return nil, readypr.ErrHeld
	}
	state := d.registry.acquire(listed.URL)
	if state == nil {
		return nil, readypr.ErrHeld
	}
	watching := false
	defer func() {
		if !watching {
			d.registry.release(listed.URL)
		}
	}()
	if state.externalHead != "" || state.expectedHead != "" && !state.isExpectedHead(ev.HeadSHA) {
		return nil, nil
	}
	state.expectedHead = ev.HeadSHA
	claim, err := gh.VerifyPRIssueClaim(ctx, repo, listed.Number, ev.HeadSHA)
	if errors.Is(err, github.ErrUnverifiedClaim) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if claim.HeadRef != ev.HeadRef || claim.IssueNumber != listed.Issues[0] {
		return nil, github.ErrInconsistent
	}
	owner, name, _ := repoid.Split(repo)
	reopens, open, err := gh.DispatchState(ctx, owner, name, claim.IssueNumber)
	if err != nil || !open {
		return nil, err
	}
	public, err := gh.PublicApprovalRequired(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	watching = true
	labels, _ := idleRepairLabels(ev.Labels)
	pr := publishedPR{repo: repo, url: ev.URL, branch: ev.HeadRef, recoveredLabels: labels}
	return &readypr.Recovered{
		Issue: github.Issue{Number: claim.IssueNumber, ReopenCount: reopens, PublicApprovalRequired: public},
		Monitor: &PendingReadyPR{
			observer: newReadyPRObserver(pr, state, d.poll, gh).updateWith(d.worker.updates, gh.VerifyPRIssueClaim, claim.IssueNumber),
			repair:   d.worker.repairReady,
			issue:    claim.IssueNumber, registry: d.registry, trace: d.worker.tele.beginRecovered(claim),
		},
	}, nil
}
