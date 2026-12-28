package delivery

import (
	"context"

	"dumb-factory/internal/git"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
)

type reviewFixCoder struct {
	runner.Coder
	edits *git.EditSession
}

func (l *reviewLoop) reviewFixRetryPrompt(ctx context.Context, coder runner.Coder, publishedSHA string) (string, error) {
	fix, ok := coder.(reviewFixCoder)
	if !ok {
		return reviewFixResume(publishedSHA), nil
	}
	snapshot, err := collectEditSnapshot(ctx, l.workDir, func(ctx context.Context, dir string) (git.ImplementationSnapshot, error) {
		return fix.edits.ReviewFixSnapshot(ctx, dir, l.branch, publishedSHA)
	}, "review fix")
	if err != nil {
		return "", err
	}
	return prompts.ResumeReviewWithSnapshot(publishedSHA, &snapshot), nil
}
