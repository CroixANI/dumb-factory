package main

import (
	"log/slog"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func openReviewRecords(logger *slog.Logger, lock *store.RepoLock) *store.ReviewRecords {
	records, err := lock.ReviewRecords()
	if err != nil {
		logger.Warn("review checkpointing unavailable; reviews run without durable records",
			"repo", lock.Repository(), "err", err)
		return nil
	}
	return records
}

func workResult(r delivery.Result) factory.WorkResult {
	switch r {
	case delivery.ResultMerged:
		return factory.WorkMerged
	case delivery.ResultTransferred:
		return factory.WorkTransferred
	case delivery.ResultHandoff:
		return factory.WorkHandoff
	case delivery.ResultEscalated:
		return factory.WorkEscalated
	case delivery.ResultCanceled:
		return factory.WorkCanceled
	case delivery.ResultHeld:
		return factory.WorkHeld
	case delivery.ResultFailed:
		return factory.WorkFailed
	}
	return factory.WorkFailed
}

func idleResult(r delivery.IdleResult) factory.IdleResult {
	return factory.IdleResult{Changed: r.Changed, Failed: r.Failed}
}

func coderLabelCheck(cfg *config.Config, live *config.LiveAgents) func(github.Issue) error {
	if !cfg.CoderLabelsEnabled() {
		return nil
	}
	return func(issue github.Issue) error {
		coder := cfg.Coder.ResolvedCoder()
		if live != nil {
			coder = live.Snapshot().Coder.Settings.AgentConfig()
		}
		_, _, err := cfg.AssignCoder(coder, issue.Number, issue.LabelNames())
		return err
	}
}
