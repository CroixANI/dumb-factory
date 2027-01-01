package delivery

import (
	"context"
	"log/slog"

	"dumb-factory/internal/git"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
)

type reviewFixCoder struct {
	runner.Coder
	edits *git.EditSession
}

func (w *issueWorker) newReviewFixCoder(runLabel string, logger *slog.Logger) runner.Coder {
	coder := w.newCoder(runLabel, logger)
	edits := configureEdits(coder, w.cfg, w.wm, "")
	gated := w.gate.gateCoder(coder, roleFix)
	if w.gate != nil && !w.gate.once {
		return reviewFixCoder{Coder: gated, edits: edits}
	}
	return gated
}

func reviewFixRetryPrompt(ctx context.Context, coder runner.Coder, dir, branch, publishedSHA string) (string, error) {
	fix, ok := coder.(reviewFixCoder)
	if !ok || fix.edits.Branch() == "" {
		return reviewFixResume(publishedSHA), nil
	}
	snapshot, err := collectEditSnapshot(ctx, dir, func(ctx context.Context, dir string) (git.ImplementationSnapshot, error) {
		return fix.edits.ReviewFixSnapshot(ctx, dir, branch, publishedSHA)
	}, "review fix")
	if err != nil {
		return "", err
	}
	return prompts.ResumeReviewWithSnapshot(publishedSHA, &snapshot), nil
}
