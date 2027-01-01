package delivery

import (
	"context"
	"errors"
	"fmt"

	"dumb-factory/internal/github"
)

var errFixCommentStale = errors.New("the recorded review comment does not authorize the coder fix")

type reviewFixEvidence struct {
	round    int
	head     string
	base     string
	comment  string
	recorded bool
}

func (l *reviewLoop) publishedFix(evidence reviewFixEvidence, approve func(ctx context.Context) error) publishedStep {
	pr := l.publication()
	pr.reviewedBase = evidence.base
	return publishedStep{
		pr: pr, head: evidence.head, snapshot: l.snapshot, verifyClaim: l.verifyClaim, approve: approve, retryDelay: l.retryDelay,
		confirm: func(ctx context.Context, _ github.PRSnapshot) error { return l.confirmFixEvidence(ctx, evidence) },
	}
}

func (l *reviewLoop) confirmFixEvidence(ctx context.Context, evidence reviewFixEvidence) error {
	if evidence.base != "" {
		if err := l.verifyLocalBase(ctx, evidence.base); err != nil {
			return fmt.Errorf("%w: %w: %w", errPublishedStale, errPRWriteBlocked, err)
		}
	}
	if !evidence.recorded {
		return nil
	}
	err := l.checkpoint.verifyFixComment(ctx, evidence.round, evidence.head, evidence.comment)
	if err == nil || errors.Is(err, errFixCommentUnread) {
		return err
	}
	return fmt.Errorf("%w: %w: %w: %w", errPublishedStale, errPRWriteBlocked, errFixCommentStale, err)
}

func staleFixReason(err error, moved escalationReason) escalationReason {
	if errors.Is(err, errFixCommentStale) {
		return fixFailed
	}
	return moved
}
