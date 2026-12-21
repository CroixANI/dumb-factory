package delivery

import (
	"context"
	"log/slog"
	"maps"
	"net/url"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
)

// reportExternalConflict reports an external change at the observed head. A
// non-nil labels pins the attribution of a recovered PR.
func (w prWrites) reportExternalConflict(ctx context.Context, logger *slog.Logger, repo, prURL string, number int, branch, head string,
	labels map[string]struct{},
) bool {
	return w.reportConflictWithAdmission(ctx, logger, repo, prURL, conflictUnsafe, func(snap github.PRSnapshot) bool {
		current, eligible := readyRepairLabels(snap)
		return eligible && !automationHeld(snap) && strings.EqualFold(snap.HeadSHA, head) &&
			(labels == nil || maps.Equal(current, labels)) &&
			matchesLivePRSource(repo, number, branch, snap)
	})
}

// fetchBranchHead reads the current branch ref independently of PR snapshots.
func fetchBranchHead(ctx context.Context, repo, branch string) (string, error) {
	return hostcmd.GH(ctx, "api", "repos/"+repo+"/git/ref/heads/"+url.PathEscape(branch), "--jq", ".object.sha")
}

func confirmsBranchHead(ctx context.Context, read func(context.Context, string, string) (string, error), repo string, snap github.PRSnapshot) bool {
	if read == nil {
		return false
	}
	head, err := read(ctx, repo, snap.HeadRefName)
	return err == nil && strings.EqualFold(head, snap.HeadSHA)
}

const agentLabelPrefix = "agent:"

// tracked reports whether the listing identifies a Ready factory PR to check.
func (c *conflictReconciler) tracked(pr github.PullRequest) bool {
	if !pr.DraftKnown || pr.Draft || !strings.EqualFold(pr.HeadRepo, c.repo) ||
		pr.BaseRef != "main" || !git.IsFullCommitSHA(pr.HeadSHA) ||
		git.ValidateBranchName(pr.HeadRef) != nil || automationHeld(pr) ||
		!idleArchiveMatchesMilestone(pr.HeadRef, pr.MilestoneNumber) {
		return false
	}
	_, attributed := idleRepairLabels(pr.Labels)
	return attributed && matchesIdlePR(c.repo, pr.Number, pr.URL)
}

// matchesLivePRSource confirms the identity and source of a live PR.
func matchesLivePRSource(repo string, number int, branch string, snap github.PRSnapshot) bool {
	return snap.URLVerified && snap.Number == number && matchesIdlePR(repo, number, snap.URL) &&
		strings.EqualFold(snap.State, "OPEN") && !snap.IsMerged() &&
		snap.SameRepo && branch != "" && snap.HeadRefName == branch && git.IsFullCommitSHA(snap.HeadSHA)
}

// eligibleForIdleRepair checks repair eligibility for a PR with a confirmed source.
func eligibleForIdleRepair(pr github.PullRequest, snap github.PRSnapshot) bool {
	currentLabels, eligible := readyRepairLabels(snap)
	listedLabels, _ := idleRepairLabels(pr.Labels)
	return eligible && !automationHeld(snap) && maps.Equal(listedLabels, currentLabels)
}

// readyRepairLabels verifies Ready status, target and attribution.
func readyRepairLabels(snap github.PRSnapshot) (map[string]struct{}, bool) {
	if !snap.DraftKnown || snap.IsDraft || snap.BaseRefName != "main" ||
		!snap.LabelsComplete ||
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
	prRepo, prNumber, err := github.ParsePRURL(prURL)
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
