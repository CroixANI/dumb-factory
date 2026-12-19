package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
)

// PRExpectation describes the pull request identity the host requires before
// it acts on a PR URL it did not create itself.
type PRExpectation struct {
	// Repo is the configured GitHub repository in "owner/repo" format.
	Repo string
	// Branch is the verified local branch that must be the PR head.
	Branch string
	// HeadSHA is the verified local commit that must be the PR head commit.
	HeadSHA string
	// RequireDraft requires the PR to be a Draft (automated review target).
	RequireDraft bool
}

// PRInfo is the verified identity of a pull request.
type PRInfo struct {
	// URL is the canonical PR URL reported by GitHub.
	URL string
	// Number is the PR number.
	Number int
	// IsDraft reports whether the PR is a Draft.
	IsDraft bool
}

// PublicationRequest describes a coder result the host is about to publish or
// act on.
type PublicationRequest struct {
	// Repo is the configured GitHub repository in "owner/repo" format.
	Repo string
	// WorkDir is the worktree containing the coder's commit.
	WorkDir string
	// Branch is the branch reported by the coder or required by the workflow.
	// Empty means "use the verified checked-out branch".
	Branch string
	// PRURL is an optional PR URL reported by the coder. It is only a hint and
	// is verified against GitHub before use.
	PRURL string
	// RequireDraft requires a supplied PR to be a Draft (automated review).
	RequireDraft bool
}

// VerifyPublication verifies the checkout in req.WorkDir and, when the coder
// supplied a PR URL, the identity of that PR. It returns the verified checkout
// and, for a supplied PR, its verified identity (nil when the host still has
// to publish). It performs no writes.
func VerifyPublication(ctx context.Context, req PublicationRequest) (git.VerifiedCheckout, *PRInfo, error) {
	checkout, err := git.NewChecker(gitRunner).VerifyCheckout(ctx, req.WorkDir, req.Repo, req.Branch)
	if err != nil {
		return git.VerifiedCheckout{}, nil, err
	}
	prURL := strings.TrimSpace(req.PRURL)
	if prURL == "" {
		return checkout, nil, nil
	}
	pr, err := VerifyPR(ctx, prURL, PRExpectation{
		Repo:         req.Repo,
		Branch:       checkout.Branch,
		HeadSHA:      checkout.HeadSHA,
		RequireDraft: req.RequireDraft,
	})
	if err != nil {
		return git.VerifiedCheckout{}, nil, err
	}
	return checkout, pr, nil
}

// VerifyReviewHead binds an automated review round to a published commit. It
// verifies that workDir has a clean checkout of branch whose origin is repo,
// and that prURL is the open Draft PR in repo whose head is that branch at the
// same commit. It returns the commit both agree on and performs no writes.
func VerifyReviewHead(ctx context.Context, repo, workDir, branch, prURL string) (string, error) {
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("verify review head: branch is empty")
	}
	checkout, err := git.NewChecker(gitRunner).VerifyCheckout(ctx, workDir, repo, branch)
	if err != nil {
		return "", fmt.Errorf("verify review head: %w", err)
	}
	if _, err := VerifyPR(ctx, prURL, PRExpectation{
		Repo:         repo,
		Branch:       checkout.Branch,
		HeadSHA:      checkout.HeadSHA,
		RequireDraft: true,
	}); err != nil {
		return "", fmt.Errorf("verify review head: %w", err)
	}
	return checkout.HeadSHA, nil
}

// prViewFields are the gh pr view JSON fields needed to verify PR identity.
const prViewFields = "number,url,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,headRepository,headRepositoryOwner"

// HeadMismatchError identifies a commit mismatch after all other PR identity
// checks have passed.
type HeadMismatchError struct {
	URL, Published, Local string
}

func (e *HeadMismatchError) Error() string {
	return fmt.Sprintf("PR %s head commit %s does not match local %s", e.URL, e.Published, e.Local)
}

// PRNotOpenError identifies a pull request that can no longer be updated.
type PRNotOpenError struct {
	URL, State string
}

func (e *PRNotOpenError) Error() string {
	return fmt.Sprintf("PR %s is %s, not open", e.URL, e.State)
}

// VerifyPR checks that prURL identifies an open pull request in want.Repo
// whose source is the same repository and want.Branch at want.HeadSHA, whose
// base is main, and which is a Draft when want.RequireDraft is set. It only
// reads from GitHub.
func VerifyPR(ctx context.Context, prURL string, want PRExpectation) (*PRInfo, error) {
	repo, number, err := github.ParsePRURL(prURL)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(repo, want.Repo) {
		return nil, fmt.Errorf("PR %s belongs to %s, not configured repository %s", prURL, repo, want.Repo)
	}
	if err := git.ValidateBranchName(want.Branch); err != nil {
		return nil, fmt.Errorf("verify PR %s: %w", prURL, err)
	}
	if !git.IsCommitID(want.HeadSHA) {
		return nil, fmt.Errorf("verify PR %s: invalid expected head %q", prURL, want.HeadSHA)
	}

	out, err := ghRunner(ctx, "pr", "view", strconv.Itoa(number), "--repo", want.Repo, "--json", prViewFields)
	if err != nil {
		return nil, fmt.Errorf("gh pr view %s: %w", prURL, err)
	}
	var v struct {
		Number            int    `json:"number"`
		URL               string `json:"url"`
		State             string `json:"state"`
		IsDraft           bool   `json:"isDraft"`
		IsCrossRepository *bool  `json:"isCrossRepository"`
		BaseRefName       string `json:"baseRefName"`
		HeadRefName       string `json:"headRefName"`
		HeadRefOid        string `json:"headRefOid"`
		HeadRepository    *struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		HeadRepositoryOwner *struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return nil, fmt.Errorf("decode gh pr view %s: %w", prURL, err)
	}

	switch {
	case v.Number != number:
		return nil, fmt.Errorf("PR %s: GitHub returned PR #%d", prURL, v.Number)
	case !strings.EqualFold(v.State, "OPEN"):
		return nil, &PRNotOpenError{URL: prURL, State: v.State}
	case v.BaseRefName != "main":
		return nil, fmt.Errorf("PR %s targets %q, not main", prURL, v.BaseRefName)
	case v.IsCrossRepository == nil || *v.IsCrossRepository ||
		v.HeadRepository == nil || v.HeadRepositoryOwner == nil ||
		!strings.EqualFold(v.HeadRepositoryOwner.Login+"/"+v.HeadRepository.Name, want.Repo):
		return nil, fmt.Errorf("PR %s does not come from configured repository %s", prURL, want.Repo)
	case v.HeadRefName != want.Branch:
		return nil, fmt.Errorf("PR %s head branch is %q, not %q", prURL, v.HeadRefName, want.Branch)
	case want.RequireDraft && !v.IsDraft:
		return nil, fmt.Errorf("PR %s is not a Draft; refusing automated review", prURL)
	case !strings.EqualFold(v.HeadRefOid, want.HeadSHA):
		return nil, &HeadMismatchError{URL: prURL, Published: v.HeadRefOid, Local: want.HeadSHA}
	}

	canonical := strings.TrimSpace(v.URL)
	if r, n, err := github.ParsePRURL(canonical); err != nil || !strings.EqualFold(r, want.Repo) || n != number {
		canonical = prURL
	}
	return &PRInfo{URL: canonical, Number: number, IsDraft: v.IsDraft}, nil
}
