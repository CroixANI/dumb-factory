package main

import (
	"dumb-factory/internal/factory"
	"dumb-factory/internal/release"
)

// releaseIdleResult maps an idle reconciliation of release to the scheduler's
// equivalent. Release cannot import factory, so the mapping lives here.
func releaseIdleResult(r release.IdleResult) factory.IdleResult {
	return factory.IdleResult{Changed: r.Changed, Failed: r.Failed}
}
