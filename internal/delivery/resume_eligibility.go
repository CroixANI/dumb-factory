package delivery

import (
	"fmt"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
)

// ResumeRefusalCode names why a pull request is not safe for an explicit
// resume. The codes are stable so a caller can react to one of them (for
// example retry later on ResumeRefusedMergeabilityUnknown only).
type ResumeRefusalCode string

const (
	// ResumeRefusedIdentity means the evidence is for another repository or PR.
	ResumeRefusedIdentity ResumeRefusalCode = "identity"
	// ResumeRefusedNotOpen means the pull request is closed, merged or in a state
	// this host does not know.
	ResumeRefusedNotOpen ResumeRefusalCode = "not-open"
	// ResumeRefusedNotDraft means the pull request is already Ready.
	ResumeRefusedNotDraft ResumeRefusalCode = "not-draft"
	// ResumeRefusedBase means the pull request does not target main.
	ResumeRefusedBase ResumeRefusalCode = "base"
	// ResumeRefusedFork means the head is a fork or its repository is unknown.
	ResumeRefusedFork ResumeRefusalCode = "fork"
	// ResumeRefusedBranch means the head branch is not a plain publishable name.
	ResumeRefusedBranch ResumeRefusalCode = "branch"
	// ResumeRefusedHeadChanged means the head is not the observed commit.
	ResumeRefusedHeadChanged ResumeRefusalCode = "head-changed"
	// ResumeRefusedAuthor means the author is not the authenticated account.
	ResumeRefusedAuthor ResumeRefusalCode = "author"
	// ResumeRefusedAttribution means there is not exactly one agent label.
	ResumeRefusedAttribution ResumeRefusalCode = "attribution"
	// ResumeRefusedClaim means the verified issue claim is missing or belongs to
	// another pull request, repository or branch.
	ResumeRefusedClaim ResumeRefusalCode = "claim"
	// ResumeRefusedHumanHold means needs-human-review is present. It always blocks.
	ResumeRefusedHumanHold ResumeRefusalCode = "human-hold"
	// ResumeRefusedAutomationStopped means automation-stopped is present. Only a
	// later proof of a technical handoff may clear it; this evidence cannot.
	ResumeRefusedAutomationStopped ResumeRefusalCode = "automation-stopped"
	// ResumeRefusedConflict means GitHub confirmed merge conflicts.
	ResumeRefusedConflict ResumeRefusalCode = "conflict"
	// ResumeRefusedMergeabilityUnknown means GitHub has not computed mergeability.
	ResumeRefusedMergeabilityUnknown ResumeRefusalCode = "mergeability-unknown"
	// ResumeRefusedReviewRequested means a review request is pending.
	ResumeRefusedReviewRequested ResumeRefusalCode = "review-requested"
	// ResumeRefusedChangesRequested means a reviewer's latest review requests
	// changes.
	ResumeRefusedChangesRequested ResumeRefusalCode = "changes-requested"
	// ResumeRefusedReviewUnrecognized means a latest review has an unknown state.
	ResumeRefusedReviewUnrecognized ResumeRefusalCode = "review-unrecognized"
)

// ResumeRefusal is one specific reason. Detail is for operators and holds no
// text taken from the pull request, only logins, counts and fixed wording. Err
// is the sanitized cause of a refusal of DecideResume that wraps another proof.
type ResumeRefusal struct {
	Code   ResumeRefusalCode
	Detail string
	Err    error
}

func (r ResumeRefusal) Error() string {
	s := "resume refused (" + string(r.Code) + "): " + r.Detail
	if r.Err != nil {
		s += ": " + r.Err.Error()
	}
	return s
}

func (r ResumeRefusal) Unwrap() error { return r.Err }

// ResumeEligibility is the verdict of CheckResumeEligibility. It lists every
// refusal in a fixed order; it never authorizes an automation-stopped PR.
type ResumeEligibility struct {
	Refusals []ResumeRefusal
}

// Eligible reports that nothing in the evidence blocks a resume.
func (e ResumeEligibility) Eligible() bool { return len(e.Refusals) == 0 }

// Has reports whether code is among the refusals.
func (e ResumeEligibility) Has(code ResumeRefusalCode) bool {
	for _, r := range e.Refusals {
		if r.Code == code {
			return true
		}
	}
	return false
}

// ResumeCandidate is the evidence one resume decision rests on. The issue
// claim is the verified result of Client.VerifyPRIssueClaim, so the policy
// never reads issue linkage a second time.
type ResumeCandidate struct {
	// Repo, Number and Head are what the operator asked to resume and the full
	// head commit the caller observed.
	Repo   string
	Number int
	Head   string
	// Evidence is Client.FetchPREligibilityEvidence and Claim is
	// Client.VerifyPRIssueClaim for the same pull request.
	Evidence github.PREligibilityEvidence
	Claim    github.PRIssueClaim
}

// reviewStates are the latest-review states GitHub documents.
var reviewStates = map[string]bool{"APPROVED": true, "CHANGES_REQUESTED": true, "COMMENTED": true, "DISMISSED": true, "PENDING": true}

// CheckResumeEligibility judges the evidence of one pull request and returns
// every reason it must not be resumed, in a fixed order. It only reads values
// and never writes. It is the policy of the read-only evidence in
// internal/github; the caller still revalidates before any write.
//
// Ownership needs all of: the pull request author is exactly the authenticated
// account (login and account type), exactly one agent attribution label, and
// a verified exclusive claim on the same repository, pull request and branch.
// A factory-looking branch, a label or a claim alone proves nothing. Comment
// authorship is a separate, later proof.
//
// needs-human-review always refuses. automation-stopped always refuses here
// too: resuming it needs proof of a technical handoff that this evidence
// cannot give, so the refusal stays for the caller that has that proof. A
// confirmed conflict and an unknown mergeability are separate reasons. Any
// pending review request or changes-requested review refuses, whoever it
// comes from, because the policy cannot tell a human from a bot reliably.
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

	// A zero claim is refused below as unverified. Any other claim must carry
	// a full head of its own, so a partial claim cannot pass unchecked.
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

// agentProviders returns the distinct providers of the agent:<provider> labels
// that name a usable provider.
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
