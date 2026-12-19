package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/github"
)

const (
	resumeRepo = "o/r"
	resumePR   = 7
	resumeHead = "0123456789abcdef0123456789abcdef01234567"
)

// resumeCandidate is a healthy Draft factory PR: same repository, main base,
// authored by the authenticated account, attributed, clean, no pending review.
func resumeCandidate() ResumeCandidate {
	factory := github.PRActor{Login: "factory-bot", Type: "User"}
	return ResumeCandidate{
		Repo: resumeRepo, Number: resumePR, Head: resumeHead,
		Evidence: github.PREligibilityEvidence{
			Repo: resumeRepo, URL: "https://github.com/o/r/pull/7", Number: resumePR,
			Viewer: factory, Author: factory, State: "OPEN", Draft: true,
			BaseRef: "main", HeadRef: "feat/issue-3-x", HeadSHA: resumeHead, HeadRepo: "o/r",
			Mergeable: github.MergeableClean, Labels: []string{"agent:claude"},
		},
		Claim: github.PRIssueClaim{
			Repo: resumeRepo, PRNumber: resumePR, PRURL: "https://github.com/o/r/pull/7",
			HeadRef: "feat/issue-3-x", HeadSHA: resumeHead, IssueNumber: 3,
		},
	}
}

func refusalCodes(e ResumeEligibility) []ResumeRefusalCode {
	var codes []ResumeRefusalCode
	for _, r := range e.Refusals {
		codes = append(codes, r.Code)
	}
	return codes
}

func TestCheckResumeEligibilityAcceptsHealthyDraft(t *testing.T) {
	got := CheckResumeEligibility(resumeCandidate())
	if !got.Eligible() || len(got.Refusals) != 0 {
		t.Fatalf("healthy Draft refused: %+v", got.Refusals)
	}
	// The head comparison ignores case, as GitHub may report upper-case digits.
	c := resumeCandidate()
	c.Head = strings.ToUpper(resumeHead)
	c.Evidence.Labels = []string{"AGENT:Claude", "enhancement"}
	if got := CheckResumeEligibility(c); !got.Eligible() {
		t.Fatalf("case-insensitive head or label refused: %+v", got.Refusals)
	}
	// Human approval or comments by other people do not block a resume.
	c = resumeCandidate()
	c.Evidence.Reviews = []github.PRReview{
		{State: "APPROVED", Author: github.PRActor{Login: "alice", Type: "User"}},
		{State: "COMMENTED", Author: github.PRActor{Login: "bob", Type: "User"}},
		{State: "DISMISSED", Author: github.PRActor{Login: "carol", Type: "User"}},
	}
	if got := CheckResumeEligibility(c); !got.Eligible() {
		t.Fatalf("approval, comment and dismissed review refused: %+v", got.Refusals)
	}
}

// TestCheckResumeEligibilityRefusals checks that every unsafe or unknown fact
// is refused alone with its own specific reason and detail.
func TestCheckResumeEligibilityRefusals(t *testing.T) {
	other := github.PRActor{Login: "alice", Type: "User"}
	for _, tc := range []struct {
		name   string
		mutate func(*ResumeCandidate)
		code   ResumeRefusalCode
		detail string
	}{
		{"evidence for another repository", func(c *ResumeCandidate) { c.Evidence.Repo = "x/y" }, ResumeRefusedIdentity, "another repository"},
		{"evidence for another pull request", func(c *ResumeCandidate) { c.Evidence.Number = 8 }, ResumeRefusedIdentity, "another pull request"},
		{"evidence URL for another pull request", func(c *ResumeCandidate) { c.Evidence.URL = "https://github.com/o/r/pull/8" }, ResumeRefusedIdentity, "URL"},
		{"empty evidence", func(c *ResumeCandidate) { c.Evidence = github.PREligibilityEvidence{} }, ResumeRefusedIdentity, ""},
		{"closed", func(c *ResumeCandidate) { c.Evidence.State = "CLOSED" }, ResumeRefusedNotOpen, "closed"},
		{"merged", func(c *ResumeCandidate) { c.Evidence.State = "MERGED" }, ResumeRefusedNotOpen, "merged"},
		{"unrecognized state", func(c *ResumeCandidate) { c.Evidence.State = "WEIRD" }, ResumeRefusedNotOpen, "state"},
		{"Ready", func(c *ResumeCandidate) { c.Evidence.Draft = false }, ResumeRefusedNotDraft, "Ready"},
		{"base is not main", func(c *ResumeCandidate) { c.Evidence.BaseRef = "release" }, ResumeRefusedBase, "main"},
		{"fork flag", func(c *ResumeCandidate) { c.Evidence.CrossRepository = true }, ResumeRefusedFork, "fork"},
		{"head repository differs", func(c *ResumeCandidate) { c.Evidence.HeadRepo = "fork/r" }, ResumeRefusedFork, "head repository"},
		{"head repository unknown", func(c *ResumeCandidate) { c.Evidence.HeadRepo = "" }, ResumeRefusedFork, "unknown"},
		{"unsafe branch name", func(c *ResumeCandidate) { c.Evidence.HeadRef = "main"; c.Claim.HeadRef = "main" }, ResumeRefusedBranch, "branch"},
		{"branch with option prefix", func(c *ResumeCandidate) { c.Evidence.HeadRef = "-x"; c.Claim.HeadRef = "-x" }, ResumeRefusedBranch, "branch"},
		{"head moved", func(c *ResumeCandidate) { c.Evidence.HeadSHA = strings.Repeat("a", 40) }, ResumeRefusedHeadChanged, "head"},
		{"expected head is not a commit", func(c *ResumeCandidate) { c.Head = "abc123" }, ResumeRefusedHeadChanged, "expected head"},
		{"author is someone else", func(c *ResumeCandidate) { c.Evidence.Author = other }, ResumeRefusedAuthor, "author"},
		{"author is a bot with the viewer login", func(c *ResumeCandidate) { c.Evidence.Author.Type = "Bot" }, ResumeRefusedAuthor, "author"},
		{"author differs by case", func(c *ResumeCandidate) { c.Evidence.Author.Login = "Factory-Bot" }, ResumeRefusedAuthor, "author"},
		{"viewer and author both without a type", func(c *ResumeCandidate) {
			c.Evidence.Viewer.Type, c.Evidence.Author.Type = "", ""
		}, ResumeRefusedAuthor, "not identified"},
		{"viewer and author both without a login", func(c *ResumeCandidate) {
			c.Evidence.Viewer.Login, c.Evidence.Author.Login = "", ""
		}, ResumeRefusedAuthor, "not identified"},
		{"viewer without a type only", func(c *ResumeCandidate) { c.Evidence.Viewer.Type = "" }, ResumeRefusedAuthor, "not identified"},
		{"author without a login only", func(c *ResumeCandidate) { c.Evidence.Author.Login = "" }, ResumeRefusedAuthor, "author is not"},
		{"no attribution label", func(c *ResumeCandidate) { c.Evidence.Labels = []string{"enhancement"} }, ResumeRefusedAttribution, "no agent"},
		{"blank attribution provider", func(c *ResumeCandidate) { c.Evidence.Labels = []string{"agent:"} }, ResumeRefusedAttribution, "no agent"},
		{"two providers", func(c *ResumeCandidate) { c.Evidence.Labels = []string{"agent:claude", "agent:codex"} }, ResumeRefusedAttribution, "several"},
		{"claim missing", func(c *ResumeCandidate) { c.Claim = github.PRIssueClaim{} }, ResumeRefusedClaim, "not verified"},
		{"claim for another pull request", func(c *ResumeCandidate) { c.Claim.PRNumber = 8 }, ResumeRefusedClaim, "another"},
		{"claim for another repository", func(c *ResumeCandidate) { c.Claim.Repo = "x/y" }, ResumeRefusedClaim, "another"},
		{"claim for another branch", func(c *ResumeCandidate) { c.Claim.HeadRef = "feat/issue-4-y" }, ResumeRefusedClaim, "branch"},
		{"claim read at another head", func(c *ResumeCandidate) { c.Claim.HeadSHA = strings.Repeat("b", 40) }, ResumeRefusedHeadChanged, "claim"},
		{"claim without an issue", func(c *ResumeCandidate) { c.Claim.IssueNumber = 0 }, ResumeRefusedClaim, "issue"},
		{"claim without a head", func(c *ResumeCandidate) { c.Claim.HeadSHA = "" }, ResumeRefusedHeadChanged, "missing"},
		{"claim with a short head", func(c *ResumeCandidate) { c.Claim.HeadSHA = resumeHead[:7] }, ResumeRefusedHeadChanged, "not a full commit"},
		{"claim with a non-hex head", func(c *ResumeCandidate) { c.Claim.HeadSHA = strings.Repeat("z", 40) }, ResumeRefusedHeadChanged, "not a full commit"},
		{"claim without a URL", func(c *ResumeCandidate) { c.Claim.PRURL = "" }, ResumeRefusedClaim, "URL"},
		{"claim URL for another pull request", func(c *ResumeCandidate) { c.Claim.PRURL = "https://github.com/o/r/pull/8" }, ResumeRefusedClaim, "URL"},
		{"claim URL for another repository", func(c *ResumeCandidate) { c.Claim.PRURL = "https://github.com/x/y/pull/7" }, ResumeRefusedClaim, "URL"},
		{"claim URL that is not a pull request", func(c *ResumeCandidate) { c.Claim.PRURL = "https://github.com/o/r/issues/7" }, ResumeRefusedClaim, "URL"},
		{"human hold", func(c *ResumeCandidate) { c.Evidence.Labels = append(c.Evidence.Labels, "needs-human-review") }, ResumeRefusedHumanHold, "needs-human-review"},
		{"human hold in other case", func(c *ResumeCandidate) { c.Evidence.Labels = append(c.Evidence.Labels, "Needs-Human-Review") }, ResumeRefusedHumanHold, "needs-human-review"},
		{"automation stopped", func(c *ResumeCandidate) { c.Evidence.Labels = append(c.Evidence.Labels, "automation-stopped") }, ResumeRefusedAutomationStopped, "technical handoff"},
		{"conflict", func(c *ResumeCandidate) { c.Evidence.Mergeable = github.MergeableConflicting }, ResumeRefusedConflict, "conflict"},
		{"unknown mergeability", func(c *ResumeCandidate) { c.Evidence.Mergeable = github.MergeableUnknown }, ResumeRefusedMergeabilityUnknown, "unknown"},
		{"unrecognized mergeability", func(c *ResumeCandidate) { c.Evidence.Mergeable = "SOMETHING" }, ResumeRefusedMergeabilityUnknown, "unrecognized"},
		{"empty mergeability", func(c *ResumeCandidate) { c.Evidence.Mergeable = "" }, ResumeRefusedMergeabilityUnknown, "unrecognized"},
		{"user review request", func(c *ResumeCandidate) {
			c.Evidence.ReviewRequests = []github.PRReviewer{{Type: "User", Name: "alice"}}
		}, ResumeRefusedReviewRequested, "1 pending"},
		{"team review request", func(c *ResumeCandidate) {
			c.Evidence.ReviewRequests = []github.PRReviewer{{Type: "Team", Name: "core"}, {Type: "User", Name: "bob"}}
		}, ResumeRefusedReviewRequested, "2 pending"},
		{"changes requested", func(c *ResumeCandidate) {
			c.Evidence.Reviews = []github.PRReview{{State: "CHANGES_REQUESTED", Author: other}}
		}, ResumeRefusedChangesRequested, "alice"},
		{"unrecognized review state", func(c *ResumeCandidate) {
			c.Evidence.Reviews = []github.PRReview{{State: "WEIRD", Author: other}}
		}, ResumeRefusedReviewUnrecognized, "state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := resumeCandidate()
			tc.mutate(&c)
			got := CheckResumeEligibility(c)
			if got.Eligible() {
				t.Fatal("unsafe candidate is eligible")
			}
			if tc.name == "empty evidence" {
				if !got.Has(tc.code) {
					t.Fatalf("refusals = %+v; want %s", got.Refusals, tc.code)
				}
				return
			}
			if codes := refusalCodes(got); !reflect.DeepEqual(codes, []ResumeRefusalCode{tc.code}) {
				t.Fatalf("refusal codes = %v; want exactly [%s] (%+v)", codes, tc.code, got.Refusals)
			}
			if d := got.Refusals[0].Detail; !strings.Contains(d, tc.detail) {
				t.Fatalf("detail %q does not mention %q", d, tc.detail)
			}
		})
	}
}

// TestResumeConflictAndUnknownMergeabilityAreDistinct pins that confirmed
// conflicts and an unknown (not yet computed) mergeability are different
// reasons, so a caller can retry only the latter later.
func TestResumeConflictAndUnknownMergeabilityAreDistinct(t *testing.T) {
	c := resumeCandidate()
	c.Evidence.Mergeable = github.MergeableConflicting
	conflict := CheckResumeEligibility(c)
	c.Evidence.Mergeable = github.MergeableUnknown
	unknown := CheckResumeEligibility(c)
	if !conflict.Has(ResumeRefusedConflict) || conflict.Has(ResumeRefusedMergeabilityUnknown) ||
		!unknown.Has(ResumeRefusedMergeabilityUnknown) || unknown.Has(ResumeRefusedConflict) {
		t.Fatalf("conflict = %+v, unknown = %+v", conflict.Refusals, unknown.Refusals)
	}
}

// TestResumeHumanHoldAlwaysBlocks pins that needs-human-review is never
// neutralized by any other evidence, including a proven-looking handoff.
func TestResumeHumanHoldAlwaysBlocks(t *testing.T) {
	for _, labels := range [][]string{
		{"agent:claude", "needs-human-review"},
		{"agent:claude", "needs-human-review", "automation-stopped"},
		{"needs-human-review"},
		{"NEEDS-HUMAN-REVIEW", "agent:codex", "automation-stopped"},
	} {
		c := resumeCandidate()
		c.Evidence.Labels = labels
		got := CheckResumeEligibility(c)
		if got.Eligible() || !got.Has(ResumeRefusedHumanHold) {
			t.Errorf("labels %v: refusals = %+v; want a human hold", labels, got.Refusals)
		}
	}
}

// TestResumeAutomationStoppedIsNeverAuthorizedHere pins that this evidence
// cannot authorize a stopped PR, however clean it otherwise is: only later
// proof of a technical handoff may, and it needs the refusal to stay visible.
func TestResumeAutomationStoppedIsNeverAuthorizedHere(t *testing.T) {
	c := resumeCandidate()
	c.Evidence.Labels = []string{"agent:claude", "automation-stopped"}
	got := CheckResumeEligibility(c)
	if got.Eligible() || !got.Has(ResumeRefusedAutomationStopped) || len(got.Refusals) != 1 {
		t.Fatalf("refusals = %+v", got.Refusals)
	}
	if !strings.Contains(got.Refusals[0].Detail, "technical handoff") {
		t.Fatalf("detail %q does not say what proof is missing", got.Refusals[0].Detail)
	}
	// A comment, a reviewer or the same author cannot turn it into consent.
	c.Evidence.Reviews = []github.PRReview{{State: "APPROVED", Author: github.PRActor{Login: "alice", Type: "User"}}}
	if got := CheckResumeEligibility(c); got.Eligible() {
		t.Fatal("approval authorized an automation-stopped PR")
	}
}

// TestResumeOwnershipNeedsMoreThanBranchOrLabel pins that a factory-looking
// branch, an attribution label or an issue claim alone never prove ownership.
func TestResumeOwnershipNeedsMoreThanBranchOrLabel(t *testing.T) {
	stranger := github.PRActor{Login: "mallory", Type: "User"}

	c := resumeCandidate() // branch, label and claim all look like the factory's
	c.Evidence.Author = stranger
	if got := CheckResumeEligibility(c); got.Eligible() || !got.Has(ResumeRefusedAuthor) {
		t.Fatalf("branch, label and claim alone made a stranger's PR eligible: %+v", got.Refusals)
	}

	c = resumeCandidate() // the right author without any attribution
	c.Evidence.Labels = nil
	if got := CheckResumeEligibility(c); got.Eligible() || !got.Has(ResumeRefusedAttribution) {
		t.Fatalf("author alone made an unattributed PR eligible: %+v", got.Refusals)
	}

	c = resumeCandidate() // a different viewer than the PR author
	c.Evidence.Viewer = stranger
	if got := CheckResumeEligibility(c); got.Eligible() || !got.Has(ResumeRefusedAuthor) {
		t.Fatalf("another authenticated account resumed the PR: %+v", got.Refusals)
	}
}

// TestResumeRefusalsAreDeterministicAndComplete pins that several problems are
// all reported, in a fixed order, so an operator fixes them in one pass.
func TestResumeRefusalsAreDeterministicAndComplete(t *testing.T) {
	c := resumeCandidate()
	c.Evidence.Draft = false
	c.Evidence.CrossRepository = true
	c.Evidence.Mergeable = github.MergeableConflicting
	c.Evidence.Labels = []string{"needs-human-review"}
	want := []ResumeRefusalCode{ResumeRefusedNotDraft, ResumeRefusedFork, ResumeRefusedAttribution, ResumeRefusedHumanHold, ResumeRefusedConflict}
	for range [3]struct{}{} {
		if got := refusalCodes(CheckResumeEligibility(c)); !reflect.DeepEqual(got, want) {
			t.Fatalf("refusal codes = %v; want %v", got, want)
		}
	}
}

// ghEvidence builds the response of a fake gh for the GraphQL eligibility
// read, with tweak applied to the healthy baseline.
func ghEvidence(t *testing.T, tweak func(pr map[string]any)) func(context.Context, ...string) (string, error) {
	t.Helper()
	conn := func(nodes ...any) map[string]any {
		if nodes == nil {
			nodes = []any{}
		}
		return map[string]any{
			"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes,
		}
	}
	pr := map[string]any{
		"number": resumePR, "url": "https://github.com/o/r/pull/7", "state": "OPEN", "isDraft": true,
		"baseRefName": "main", "headRefName": "feat/issue-3-x", "headRefOid": resumeHead,
		"isCrossRepository": false, "headRepository": map[string]any{"nameWithOwner": "o/r"},
		"author":    map[string]any{"__typename": "User", "login": "factory-bot"},
		"mergeable": "MERGEABLE", "labels": conn(map[string]any{"name": "agent:claude"}),
		"reviewRequests": conn(), "latestOpinionatedReviews": conn(),
	}
	if tweak != nil {
		tweak(pr)
	}
	out, err := json.Marshal(map[string]any{"data": map[string]any{
		"viewer":     map[string]any{"__typename": "User", "login": "factory-bot"},
		"repository": map[string]any{"pullRequest": pr},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return func(context.Context, ...string) (string, error) { return string(out), nil }
}

// TestResumeEligibilityFromFakeGH runs the real GitHub read against a fake gh
// and feeds it to the policy: forks, holds, conflicts, unknown mergeability and
// pending human review are refused, and missing data never reaches the policy.
func TestResumeEligibilityFromFakeGH(t *testing.T) {
	label := func(names ...string) map[string]any {
		var nodes []any
		for _, n := range names {
			nodes = append(nodes, map[string]any{"name": n})
		}
		return map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
	}
	for _, tc := range []struct {
		name  string
		tweak func(pr map[string]any)
		want  []ResumeRefusalCode
	}{
		{"healthy", nil, nil},
		{"fork", func(pr map[string]any) {
			pr["isCrossRepository"] = true
			pr["headRepository"] = map[string]any{"nameWithOwner": "fork/r"}
		}, []ResumeRefusalCode{ResumeRefusedFork}},
		{"deleted fork", func(pr map[string]any) { pr["isCrossRepository"] = true; pr["headRepository"] = nil }, []ResumeRefusalCode{ResumeRefusedFork}},
		{"human hold", func(pr map[string]any) { pr["labels"] = label("agent:claude", "needs-human-review") }, []ResumeRefusalCode{ResumeRefusedHumanHold}},
		{"automation stopped", func(pr map[string]any) { pr["labels"] = label("agent:claude", "automation-stopped") }, []ResumeRefusalCode{ResumeRefusedAutomationStopped}},
		{"conflict", func(pr map[string]any) { pr["mergeable"] = "CONFLICTING" }, []ResumeRefusalCode{ResumeRefusedConflict}},
		{"unknown mergeability", func(pr map[string]any) { pr["mergeable"] = "UNKNOWN" }, []ResumeRefusalCode{ResumeRefusedMergeabilityUnknown}},
		{"stranger", func(pr map[string]any) { pr["author"] = map[string]any{"__typename": "User", "login": "mallory"} }, []ResumeRefusalCode{ResumeRefusedAuthor}},
		{"human review request", func(pr map[string]any) {
			pr["reviewRequests"] = map[string]any{
				"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{map[string]any{"requestedReviewer": map[string]any{"__typename": "User", "login": "alice"}}},
			}
		}, []ResumeRefusalCode{ResumeRefusedReviewRequested}},
		{"changes requested", func(pr map[string]any) {
			pr["latestOpinionatedReviews"] = map[string]any{
				"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{map[string]any{"state": "CHANGES_REQUESTED", "author": map[string]any{"__typename": "User", "login": "alice"}}},
			}
		}, []ResumeRefusalCode{ResumeRefusedChangesRequested}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := github.NewClient(ghEvidence(t, tc.tweak)).FetchPREligibilityEvidence(context.Background(), resumeRepo, resumePR)
			if err != nil {
				t.Fatal(err)
			}
			c := resumeCandidate()
			c.Evidence = ev
			if got := refusalCodes(CheckResumeEligibility(c)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("refusal codes = %v; want %v", got, tc.want)
			}
		})
	}

	// Missing data is a read error: the consumer never sees evidence to judge.
	_, err := github.NewClient(ghEvidence(t, func(pr map[string]any) { pr["mergeable"] = nil })).
		FetchPREligibilityEvidence(context.Background(), resumeRepo, resumePR)
	if !errors.Is(err, github.ErrIncomplete) {
		t.Fatalf("missing mergeability error = %v; want ErrIncomplete", err)
	}
}

// TestResumeEligibilityDoesNotChangeOrdinaryHolds characterizes the existing
// ordinary hold rule that resume must not weaken: either label holds repair.
func TestResumeEligibilityDoesNotChangeOrdinaryHolds(t *testing.T) {
	for _, label := range []string{needsHumanReviewLabel, automationStoppedLabel} {
		ev := github.PREligibilityEvidence{Labels: []string{strings.ToUpper(label)}}
		if !automationHeld(ev) {
			t.Errorf("%s no longer holds automation", label)
		}
	}
	if automationHeld(github.PREligibilityEvidence{Labels: []string{"agent:claude"}}) {
		t.Error("attribution label holds automation")
	}
}

// TestResumeClaimMustBeCompleteAndMatchTheObservedHead pins that a partial
// nonzero claim is never eligible, and that only a zero claim reads as
// "not verified".
func TestResumeClaimMustBeCompleteAndMatchTheObservedHead(t *testing.T) {
	good := resumeCandidate().Claim
	for name, claim := range map[string]github.PRIssueClaim{
		"all but the head": {Repo: good.Repo, PRNumber: good.PRNumber, PRURL: good.PRURL, HeadRef: good.HeadRef, IssueNumber: good.IssueNumber},
		"only the head":    {HeadSHA: good.HeadSHA},
		"only the issue":   {IssueNumber: good.IssueNumber},
	} {
		c := resumeCandidate()
		c.Claim = claim
		got := CheckResumeEligibility(c)
		if got.Eligible() {
			t.Errorf("%s: partial claim is eligible", name)
		}
		for _, r := range got.Refusals {
			if r.Code == ResumeRefusedClaim && strings.Contains(r.Detail, "not verified") {
				t.Errorf("%s: a partial claim reads as the zero claim: %+v", name, r)
			}
		}
	}
	c := resumeCandidate()
	c.Claim = github.PRIssueClaim{}
	got := CheckResumeEligibility(c)
	if codes := refusalCodes(got); !reflect.DeepEqual(codes, []ResumeRefusalCode{ResumeRefusedClaim}) ||
		got.Refusals[0].Detail != "issue claim is not verified" {
		t.Fatalf("zero claim refusals = %+v", got.Refusals)
	}
	// The claim head is compared with the observed head ignoring case.
	c = resumeCandidate()
	c.Claim.HeadSHA = strings.ToUpper(resumeHead)
	if got := CheckResumeEligibility(c); !got.Eligible() {
		t.Fatalf("upper-case claim head refused: %+v", got.Refusals)
	}
}
