package delivery

import (
	"context"
	"errors"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// The caller has already verified the PR and its published head. Transport
// selection belongs here so local inspection never collects headless evidence.
type reviewAssignment struct {
	repoRoot, skill, workDir string
	issue                    *github.Issue
	prURL, branch, head      string
	round, maxRounds         int
}

type preparedReview struct {
	prompt    string
	inventory *acpInventory
}

func (a reviewAssignment) prepare(ctx context.Context, provider, transport string) (preparedReview, error) {
	if transport == "acp" && provider == runner.ProviderAntigravity {
		return a.prepareACP(ctx)
	}
	if transport != "headless" {
		return preparedReview{}, errors.New("unsupported reviewer transport")
	}
	prompt, err := buildReviewPrompt(a.repoRoot, a.skill, a.issue, a.prURL, a.branch, a.round, a.maxRounds)
	if err == nil && provider == runner.ProviderAntigravity {
		prompt, err = agyReviewPrompt(ctx, a.workDir, prompt, a.issue.Body)
	}
	return preparedReview{prompt: prompt}, err
}
