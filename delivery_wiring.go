package main

import (
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
)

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
