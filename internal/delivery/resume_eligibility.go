package delivery

import (
	"fmt"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
)

type ResumeRefusalCode string

const (
	ResumeRefusedIdentity            ResumeRefusalCode = "identity"
	ResumeRefusedNotOpen             ResumeRefusalCode = "not-open"
	ResumeRefusedNotDraft            ResumeRefusalCode = "not-draft"
	ResumeRefusedBase                ResumeRefusalCode = "base"
	ResumeRefusedFork                ResumeRefusalCode = "fork"
	ResumeRefusedBranch              ResumeRefusalCode = "branch"
	ResumeRefusedHeadChanged         ResumeRefusalCode = "head-changed"
	ResumeRefusedAuthor              ResumeRefusalCode = "author"
	ResumeRefusedAttribution         ResumeRefusalCode = "attribution"
	ResumeRefusedClaim               ResumeRefusalCode = "claim"
	ResumeRefusedHumanHold           ResumeRefusalCode = "human-hold"
	ResumeRefusedAutomationStopped   ResumeRefusalCode = "automation-stopped"
	ResumeRefusedConflict            ResumeRefusalCode = "conflict"
	ResumeRefusedMergeabilityUnknown ResumeRefusalCode = "mergeability-unknown"
	ResumeRefusedReviewRequested     ResumeRefusalCode = "review-requested"
	ResumeRefusedChangesRequested    ResumeRefusalCode = "changes-requested"
	ResumeRefusedReviewUnrecognized  ResumeRefusalCode = "review-unrecognized"
)

type ResumeRefusal struct {
	Code   ResumeRefusalCode
	Detail string
	Err    error
}

func (r ResumeRefusal) Error() string {
	return "resume refused (" + string(r.Code) + "): " + r.explanation()
}

func (r ResumeRefusal) explanation() string {
	if r.Err != nil {
		return r.Detail + ": " + r.Err.Error()
	}
	return r.Detail
}

func (r ResumeRefusal) Unwrap() error { return r.Err }

type ResumeEligibility struct {
	Refusals []ResumeRefusal
}

func (e ResumeEligibility) Eligible() bool { return len(e.Refusals) == 0 }

func (e ResumeEligibility) Has(code ResumeRefusalCode) bool {
	for _, r := range e.Refusals {
		if r.Code == code {
			return true
		}
	}
	return false
}

type ResumeCandidate struct {
	Repo     string
	Number   int
	Head     string
	Evidence github.PREligibilityEvidence
	Claim    github.PRIssueClaim
}

var reviewStates = map[string]bool{"APPROVED": true, "CHANGES_REQUESTED": true, "COMMENTED": true, "DISMISSED": true, "PENDING": true}

func CheckResumeEligibility(c ResumeCandidate) ResumeEligibility {
	var out ResumeEligibility
	refuse := func(code ResumeRefusalCode, format string, args ...any) {
		out.Refusals = append(out.Refusals, ResumeRefusal{Code: code, Detail: fmt.Sprintf(format, args...)})
	}
	ev := c.Evidence

	switch urlRepo, urlNumber, err := github.ParsePRURL(ev.URL); {
	case !strings.EqualFold(ev.Repo, c.Repo):
		refuse(ResumeRefusedIdentity, "evidence is for another repository")
	case ev.Number != c.Number:
		refuse(ResumeRefusedIdentity, "evidence is for another pull request")
	case err != nil || urlNumber != c.Number || !strings.EqualFold(urlRepo, c.Repo):
		refuse(ResumeRefusedIdentity, "evidence URL does not name the pull request")
	}

	switch ev.State {
	case "OPEN":
	case "CLOSED":
		refuse(ResumeRefusedNotOpen, "pull request is closed")
	case "MERGED":
		refuse(ResumeRefusedNotOpen, "pull request is merged")
	default:
		refuse(ResumeRefusedNotOpen, "pull request state is not recognized")
	}
	if !ev.Draft {
		refuse(ResumeRefusedNotDraft, "pull request is Ready for review, not a Draft")
	}
	if ev.BaseRef != "main" {
		refuse(ResumeRefusedBase, "base branch is not main")
	}
	switch {
	case ev.CrossRepository:
		refuse(ResumeRefusedFork, "pull request comes from a fork")
	case ev.HeadRepo == "":
		refuse(ResumeRefusedFork, "head repository is unknown")
	case !strings.EqualFold(ev.HeadRepo, c.Repo):
		refuse(ResumeRefusedFork, "head repository is not %s", c.Repo)
	}
	if git.ValidateBranchName(ev.HeadRef) != nil {
		refuse(ResumeRefusedBranch, "head branch is not a plain publishable branch name")
	}

	cl := c.Claim
	claimed := cl != (github.PRIssueClaim{})
	want := strings.ToLower(c.Head)
	switch {
	case !git.IsCommitID(want):
		refuse(ResumeRefusedHeadChanged, "expected head is not a full commit")
	case strings.ToLower(ev.HeadSHA) != want:
		refuse(ResumeRefusedHeadChanged, "head moved since it was observed")
	}
	switch claimHead := strings.ToLower(cl.HeadSHA); {
	case !claimed:
	case !git.IsCommitID(claimHead):
		refuse(ResumeRefusedHeadChanged, "issue claim head is missing or not a full commit")
	case git.IsCommitID(want) && claimHead != want:
		refuse(ResumeRefusedHeadChanged, "issue claim was verified at another head")
	}

	switch {
	case ev.Viewer.Login == "" || ev.Viewer.Type == "":
		refuse(ResumeRefusedAuthor, "authenticated account is not identified")
	case ev.Author != ev.Viewer:
		refuse(ResumeRefusedAuthor, "author is not the authenticated account")
	}
	switch providers := agentProviders(ev.Labels); {
	case len(providers) == 0:
		refuse(ResumeRefusedAttribution, "no agent attribution label")
	case len(providers) > 1:
		refuse(ResumeRefusedAttribution, "several agent attribution labels")
	}

	switch {
	case !claimed:
		refuse(ResumeRefusedClaim, "issue claim is not verified")
	case !strings.EqualFold(cl.Repo, c.Repo) || cl.PRNumber != c.Number:
		refuse(ResumeRefusedClaim, "issue claim is for another repository or pull request")
	case !matchesIdlePR(c.Repo, c.Number, cl.PRURL):
		refuse(ResumeRefusedClaim, "issue claim URL does not name the pull request")
	case cl.HeadRef != ev.HeadRef:
		refuse(ResumeRefusedClaim, "issue claim names another branch")
	case cl.IssueNumber <= 0:
		refuse(ResumeRefusedClaim, "issue claim names no issue")
	}

	if ev.HasLabel(needsHumanReviewLabel) {
		refuse(ResumeRefusedHumanHold, "%s label is present", needsHumanReviewLabel)
	}
	if ev.HasLabel(automationStoppedLabel) {
		refuse(ResumeRefusedAutomationStopped, "%s label is present and proof of a technical handoff is required", automationStoppedLabel)
	}

	switch ev.Mergeable {
	case github.MergeableClean:
	case github.MergeableConflicting:
		refuse(ResumeRefusedConflict, "pull request has merge conflicts")
	case github.MergeableUnknown:
		refuse(ResumeRefusedMergeabilityUnknown, "mergeability is unknown; GitHub has not computed it")
	default:
		refuse(ResumeRefusedMergeabilityUnknown, "mergeability value is unrecognized")
	}

	if n := len(ev.ReviewRequests); n > 0 {
		refuse(ResumeRefusedReviewRequested, "%d pending review request(s)", n)
	}
	var changes []string
	unrecognized := 0
	for _, r := range ev.Reviews {
		switch {
		case r.State == "CHANGES_REQUESTED":
			changes = append(changes, r.Author.Login)
		case !reviewStates[r.State]:
			unrecognized++
		}
	}
	if len(changes) > 0 {
		refuse(ResumeRefusedChangesRequested, "changes requested by %s", strings.Join(changes, ", "))
	}
	if unrecognized > 0 {
		refuse(ResumeRefusedReviewUnrecognized, "%d review(s) with an unrecognized state", unrecognized)
	}
	return out
}

func agentProviders(labels []string) map[string]bool {
	providers := map[string]bool{}
	for _, l := range labels {
		name := strings.ToLower(l)
		if provider, ok := strings.CutPrefix(name, agentLabelPrefix); ok && agentProviderRe.MatchString(provider) {
			providers[provider] = true
		}
	}
	return providers
}
