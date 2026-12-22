package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
)

type publicationRequest struct {
	Repo         string
	WorkDir      string
	Branch       string
	PRURL        string
	RequireDraft bool
}

func (p *publisher) verifyPublication(ctx context.Context, req publicationRequest) (git.VerifiedCheckout, *github.PRInfo, error) {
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
