package release

import (
	"slices"
	"strings"

	"dumb-factory/internal/github"
)

type FeatureArchiveDecisionKind string

const (
	FeatureArchiveLaunch  FeatureArchiveDecisionKind = "launch"
	FeatureArchivePublish FeatureArchiveDecisionKind = "publish"
	FeatureArchiveReuse   FeatureArchiveDecisionKind = "reuse"
	FeatureArchiveNoWork  FeatureArchiveDecisionKind = "no work"
	FeatureArchiveHandoff FeatureArchiveDecisionKind = "handoff"
)

func (k FeatureArchiveDecisionKind) NeedsGrant() bool {
	return k == FeatureArchiveLaunch || k == FeatureArchivePublish
}

type FeatureArchiveDecision struct {
	Kind   FeatureArchiveDecisionKind
	PRURL  string
	Reason string
}

type FeatureArchiveEvidence struct {
	Request      FeatureArchiveRequest
	Record       *FeatureArchiveRecord
	PullRequests []github.FeatureArchivePR
	BranchHead   string
}

func featureArchiveHandoff(url, reason string) FeatureArchiveDecision {
	return FeatureArchiveDecision{Kind: FeatureArchiveHandoff, PRURL: url, Reason: reason}
}

func DecideFeatureArchive(e FeatureArchiveEvidence) FeatureArchiveDecision {
	request, record := e.Request, e.Record
	branch := github.FeatureArchiveBranchName(request.Feature.Number)
	if record != nil && (!strings.EqualFold(record.Repository, request.Repository) || record.Feature != request.Feature.Number || record.Branch != branch) {
		return featureArchiveHandoff(record.PRURL, "the local record belongs to another archive request")
	}
	var open []github.FeatureArchivePR
	var latest *github.FeatureArchivePR
	for i, pr := range e.PullRequests {
		if pr.Branch != branch {
			return featureArchiveHandoff(pr.URL, "a pull request does not use the Feature archive branch")
		}
		switch {
		case pr.State == github.PRStateOpen:
			open = append(open, pr)
		case latest == nil || pr.Number > latest.Number:
			latest = &e.PullRequests[i]
		}
	}
	if len(open) > 1 {
		return featureArchiveHandoff(open[0].URL, "several archive PRs are open")
	}
	if len(open) == 1 {
		return decideOpenFeatureArchive(request, record, open[0], e.BranchHead)
	}
	if latest != nil {
		return decideClosedFeatureArchive(request, record, *latest)
	}
	if record != nil && record.PRNumber != 0 {
		return featureArchiveHandoff(record.PRURL, "the recorded archive PR no longer targets main")
	}
	if request.NoWork() {
		return FeatureArchiveDecision{Kind: FeatureArchiveNoWork, Reason: "all referenced changes are absent from main"}
	}
	switch {
	case e.BranchHead == "":
		return FeatureArchiveDecision{Kind: FeatureArchiveLaunch}
	case record != nil && record.Fingerprint == request.Fingerprint() && record.ExpectedHead == e.BranchHead:
		return FeatureArchiveDecision{Kind: FeatureArchivePublish, Reason: "the recorded head was pushed without a PR"}
	}
	return featureArchiveHandoff("", "branch "+branch+" is occupied with unknown provenance")
}

func decideOpenFeatureArchive(request FeatureArchiveRequest, record *FeatureArchiveRecord, pr github.FeatureArchivePR, branchHead string) FeatureArchiveDecision {
	switch {
	case record == nil:
		return featureArchiveHandoff(pr.URL, "no local record confirms the archive PR provenance")
	case record.Fingerprint != request.Fingerprint():
		return featureArchiveHandoff(pr.URL, "the Feature archive request changed since publication")
	case record.ExpectedHead != pr.HeadSHA:
		return featureArchiveHandoff(pr.URL, "the archive PR head changed")
	case branchHead != "" && branchHead != pr.HeadSHA:
		return featureArchiveHandoff(pr.URL, "the archive branch head differs from the PR head")
	case record.PRNumber != 0 && record.PRNumber != pr.Number:
		return featureArchiveHandoff(pr.URL, "the archive PR differs from the recorded PR")
	}
	return FeatureArchiveDecision{Kind: FeatureArchiveReuse, PRURL: pr.URL}
}

func decideClosedFeatureArchive(request FeatureArchiveRequest, record *FeatureArchiveRecord, pr github.FeatureArchivePR) FeatureArchiveDecision {
	switch {
	case pr.State != github.PRStateMerged:
		return featureArchiveHandoff(pr.URL, "the prior archive PR closed without merging")
	case record == nil:
		return featureArchiveHandoff(pr.URL, "a merged archive PR has no matching local record")
	case record.ExpectedHead != pr.HeadSHA:
		return featureArchiveHandoff(pr.URL, "the merged archive PR head differs from the recorded head")
	case record.PRNumber != 0 && record.PRNumber != pr.Number:
		return featureArchiveHandoff(pr.URL, "the merged archive PR differs from the recorded PR")
	case !selectedChangesAbsent(record.Changes, request.Absent):
		return featureArchiveHandoff(pr.URL, "the merged archive PR left selected changes active")
	case !request.NoWork():
		return featureArchiveHandoff(pr.URL, "the Feature references active changes after the archive PR merged")
	}
	return FeatureArchiveDecision{Kind: FeatureArchiveNoWork, PRURL: pr.URL, Reason: "the verified archive PR merged"}
}

func selectedChangesAbsent(selected, absent []string) bool {
	for _, name := range selected {
		if !slices.Contains(absent, name) {
			return false
		}
	}
	return len(selected) > 0
}
