package main

import (
	"context"
	"log/slog"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/store"
)

func resumeOptions(owner *store.RepoLock, d *delivery.Delivery, logger *slog.Logger) *factory.ResumeOptions {
	target := func(req store.ResumeRequest) delivery.ResumeTarget {
		return delivery.ResumeTarget{Repo: req.Repository, PR: req.PR, Head: req.ObservedSHA}
	}
	return &factory.ResumeOptions{
		Owner:   owner,
		Watched: func(req store.ResumeRequest) bool { return d.ResumeWatched(target(req)) },
		Prepare: func(ctx context.Context, req store.ResumeRequest) (factory.ResumeWork, error) {
			prepared, err := d.PrepareResume(ctx, target(req))
			if err != nil {
				refusal := store.ResumeReason{Code: delivery.ResumeFailureReason(err), Detail: delivery.ResumeFailureDetail(err)}
				logger.Debug("resume preflight refused", "request_id", req.ID, "pr", req.PR, "head", req.ObservedSHA,
					"reason", refusal.Code, "detail", refusal.Detail)
				return factory.ResumeWork{Refusal: refusal}, err
			}
			return factory.ResumeWork{
				Issue: prepared.Issue.Number, ReopenCount: prepared.Issue.ReopenCount,
				Reserve: prepared.Reserve, Release: prepared.Release,
				Run: func(ctx context.Context, slot int, replyLost bool) factory.WorkResult {
					return workResult(prepared.RunContinuous(ctx, slot, req, replyLost))
				},
			}, nil
		},
	}
}
