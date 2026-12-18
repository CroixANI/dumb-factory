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

// matchesLivePRSource confirms the identity and source of a live PR.
func matchesLivePRSource(repo string, number int, branch string, snap runner.PRSnapshot) bool {
	return snap.URLVerified && snap.Number == number && matchesIdlePR(repo, number, snap.URL) &&
		strings.EqualFold(snap.State, "OPEN") && !snap.IsMerged() &&
		snap.SameRepo && branch != "" && snap.HeadRefName == branch && runner.IsFullCommitSHA(snap.HeadSHA)
}

// eligibleForIdleRepair checks repair eligibility for a PR with a confirmed source.
func eligibleForIdleRepair(pr github.PullRequest, snap runner.PRSnapshot) bool {
	currentLabels, eligible := readyRepairLabels(snap)
	listedLabels, _ := idleRepairLabels(pr.Labels)
	return eligible && maps.Equal(listedLabels, currentLabels)
}

// readyRepairLabels verifies current Ready status and label evidence,
// including attribution and automation holds.
func readyRepairLabels(snap runner.PRSnapshot) (map[string]struct{}, bool) {
	if !snap.DraftKnown || snap.IsDraft || snap.BaseRefName != "main" ||
		!snap.LabelsComplete || automationHeld(snap) ||
		!idleArchiveMatchesMilestone(snap.HeadRefName, snap.MilestoneNumber) {
		return nil, false
	}
	return idleRepairLabels(snap.Labels)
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
	if number := github.ParseArchiveBranch(branch); number > 0 {
		return number == milestone
	}
	prefix := strings.TrimSuffix(github.ArchiveBranchName(0), "0")
	return !strings.HasPrefix(branch, prefix)
}
