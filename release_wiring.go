package main

import (
	"dumb-factory/internal/factory"
	"dumb-factory/internal/release"
)

func releaseIdleResult(r release.IdleResult) factory.IdleResult {
	return factory.IdleResult{Changed: r.Changed, Failed: r.Failed}
}
