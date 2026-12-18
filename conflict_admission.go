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
		!idleArchiveMatchesMilestone(pr.HeadRef, pr.MilestoneNumber) {
		return false
	}
	_, attributed := idleRepairLabels(pr.Labels)
	return attributed && matchesIdlePR(c.repo, pr.Number, pr.URL)
}

// candidate compares every fresh read with the listing that selected the PR.
func (c *conflictReconciler) candidate(pr github.PullRequest, snap runner.PRSnapshot) bool {
	if !snap.URLVerified || snap.Number != pr.Number || !matchesIdlePR(c.repo, pr.Number, snap.URL) ||
		!strings.EqualFold(snap.State, "OPEN") || snap.IsMerged() || !snap.DraftKnown || snap.IsDraft ||
		!snap.SameRepo || snap.BaseRefName != "main" || snap.HeadRefName != pr.HeadRef ||
		!strings.EqualFold(snap.HeadSHA, pr.HeadSHA) || !snap.LabelsComplete || automationHeld(snap) ||
		!idleArchiveMatchesMilestone(snap.HeadRefName, snap.MilestoneNumber) {
		return false
	}
	listedLabels, _ := idleRepairLabels(pr.Labels)
	currentLabels, attributed := idleRepairLabels(snap.Labels)
	return attributed && maps.Equal(listedLabels, currentLabels)
}

func matchesIdlePR(repo string, number int, prURL string) bool {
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

// idleArchiveMatchesMilestone reserves the archive branch namespace for PRs
// attached to the milestone encoded in the canonical branch name.
func idleArchiveMatchesMilestone(branch string, milestone int) bool {
	prefix := strings.TrimSuffix(github.ArchiveBranchName(0), "0")
	return !strings.HasPrefix(branch, prefix) ||
		(milestone > 0 && branch == github.ArchiveBranchName(milestone))
}
