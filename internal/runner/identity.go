package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
)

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
func VerifyPublication(ctx context.Context, req PublicationRequest) (git.VerifiedCheckout, *github.PRInfo, error) {
	return productionPublisher().verifyPublication(ctx, req)
}

func (p *publisher) verifyPublication(ctx context.Context, req PublicationRequest) (git.VerifiedCheckout, *github.PRInfo, error) {
	checkout, err := p.git.VerifyCheckout(ctx, req.WorkDir, req.Repo, req.Branch)
	if err != nil {
		return git.VerifiedCheckout{}, nil, err
	}
	prURL := strings.TrimSpace(req.PRURL)
	if prURL == "" {
		return checkout, nil, nil
	}
	pr, err := p.gh.VerifyPR(ctx, prURL, github.PRExpectation{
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
	return productionPublisher().verifyReviewHead(ctx, repo, workDir, branch, prURL)
}

func (p *publisher) verifyReviewHead(ctx context.Context, repo, workDir, branch, prURL string) (string, error) {
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("verify review head: branch is empty")
	}
	checkout, err := p.git.VerifyCheckout(ctx, workDir, repo, branch)
	if err != nil {
		return "", fmt.Errorf("verify review head: %w", err)
	}
	if _, err := p.gh.VerifyPR(ctx, prURL, github.PRExpectation{
		Repo:         repo,
		Branch:       checkout.Branch,
		HeadSHA:      checkout.HeadSHA,
		RequireDraft: true,
	}); err != nil {
		return "", fmt.Errorf("verify review head: %w", err)
	}
	return checkout.HeadSHA, nil
}
