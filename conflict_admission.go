package main

import (
	"maps"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

const agentLabelPrefix = "agent:"

// tracked reports whether the listing identifies a Ready factory PR to check.
func (c *conflictReconciler) tracked(pr github.PullRequest) bool {
	if !pr.DraftKnown || pr.Draft || !strings.EqualFold(pr.HeadRepo, c.repo) ||
		pr.BaseRef != "main" || !runner.IsFullCommitSHA(pr.HeadSHA) ||
		runner.ValidateBranchName(pr.HeadRef) != nil || automationHeld(pr) ||
		!archiveBranchMatchesMilestone(pr.HeadRef, pr.MilestoneNumber) {
		return false
	}
	_, attributed := idleRepairLabels(pr.Labels)
	return attributed && matchesPRURL(c.repo, pr.Number, pr.URL)
}

// matchesListedSource confirms a live PR and its source branch before the
// reconciler uses its head as evidence of an external change.
func (c *conflictReconciler) matchesListedSource(pr github.PullRequest, snap runner.PRSnapshot) bool {
	return snap.URLVerified && snap.Number == pr.Number && matchesPRURL(c.repo, pr.Number, snap.URL) &&
		strings.EqualFold(snap.State, "OPEN") && !snap.IsMerged() &&
		snap.SameRepo && snap.HeadRefName == pr.HeadRef && runner.IsFullCommitSHA(snap.HeadSHA)
}

// eligibleForIdleRepair checks repair eligibility for a PR with a confirmed source.
func eligibleForIdleRepair(pr github.PullRequest, snap runner.PRSnapshot) bool {
	if !snap.DraftKnown || snap.IsDraft || snap.BaseRefName != "main" ||
		!snap.LabelsComplete || automationHeld(snap) ||
		!archiveBranchMatchesMilestone(snap.HeadRefName, snap.MilestoneNumber) {
		return false
	}
	listedLabels, _ := idleRepairLabels(pr.Labels)
	currentLabels, attributed := idleRepairLabels(snap.Labels)
	return attributed && maps.Equal(listedLabels, currentLabels)
}

type idleHeadStatus int

const (
	idleHeadMatches idleHeadStatus = iota
	idleHeadListingDiffers
	idleHeadChangedExternally
)

// compareIdleHeads uses the head the factory already owns when available.
// readSnapshot has already handled the pending pre-push head.
func compareIdleHeads(listed, current, expected string) idleHeadStatus {
	if expected == "" {
		expected = listed
	}
	if !strings.EqualFold(current, expected) {
		return idleHeadChangedExternally
	}
	if !strings.EqualFold(current, listed) {
		return idleHeadListingDiffers
	}
	return idleHeadMatches
}

func matchesPRURL(repo string, number int, prURL string) bool {
	prRepo, prNumber, err := runner.ParsePRURL(prURL)
	return err == nil && prNumber == number && strings.EqualFold(prRepo, repo)
}

// idleRepairLabels returns the label set and whether it proves attribution.
// An unnamed label makes the set incomplete.
func idleRepairLabels(labels []string) (map[string]struct{}, bool) {
	names := make(map[string]struct{}, len(labels))
	attributed := false
	for _, name := range labels {
		if strings.TrimSpace(name) == "" {
			return nil, false
		}
		name = strings.ToLower(name)
		names[name] = struct{}{}
		if provider, ok := strings.CutPrefix(name, agentLabelPrefix); ok && strings.TrimSpace(provider) != "" {
			attributed = true
		}
	}
	return names, attributed
}

// archiveBranchMatchesMilestone reserves the archive branch namespace for PRs
// attached to the milestone encoded in the canonical branch name.
func archiveBranchMatchesMilestone(branch string, milestone int) bool {
	if number := github.ParseArchiveBranch(branch); number > 0 {
		return number == milestone
	}
	prefix := strings.TrimSuffix(github.ArchiveBranchName(0), "0")
	return !strings.HasPrefix(branch, prefix)
}
