package main

import (
	"log/slog"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/store"
)

// openReviewRecords returns the interim review record store of the repository
// the held lock owns, for delivery to checkpoint ordinary issue reviews. It
// returns nil, after one warning, when the store cannot be opened: reviews
// then run without durable records, exactly as they did before.
func openReviewRecords(logger *slog.Logger, lock *store.RepoLock) *store.ReviewRecords {
	records, err := lock.ReviewRecords()
	if err != nil {
		logger.Warn("review checkpointing unavailable; reviews run without durable records",
			"repo", lock.Repository(), "err", err)
		return nil
	}
	return records
}

// workResult maps the outcome of a delivered Issue to the scheduler's
// equivalent. Delivery cannot import factory, so the mapping lives here and
// names every case; an unknown value is a failure.
func workResult(r delivery.Result) factory.WorkResult {
	switch r {
	case delivery.ResultMerged:
		return factory.WorkMerged
	case delivery.ResultHandoff:
		return factory.WorkHandoff
	case delivery.ResultEscalated:
		return factory.WorkEscalated
	case delivery.ResultCanceled:
		return factory.WorkCanceled
	case delivery.ResultFailed:
		return factory.WorkFailed
	}
	return factory.WorkFailed
}

// idleResult maps an idle reconciliation of delivery to the scheduler's
// equivalent.
func idleResult(r delivery.IdleResult) factory.IdleResult {
	return factory.IdleResult{Changed: r.Changed, Failed: r.Failed}
}
