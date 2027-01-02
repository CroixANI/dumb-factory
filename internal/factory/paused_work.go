package factory

import (
	"time"

	"dumb-factory/internal/github"
)

type pausedIssue struct {
	issue   github.Issue
	retryAt time.Time
	ready   CoderReadiness
}

type pausedIssues []pausedIssue

func (p *pausedIssues) release() bool {
	var waiting pausedIssues
	for _, paused := range *p {
		ready, retryAt := paused.ready(paused.issue)
		if !ready {
			paused.retryAt = retryAt
			waiting = append(waiting, paused)
		}
	}
	released := len(waiting) != len(*p)
	*p = waiting
	return released
}

func (p pausedIssues) retryAt() time.Time {
	var earliest time.Time
	for _, paused := range p {
		earliest = earlierRetry(earliest, paused.retryAt)
	}
	return earliest
}

func earlierRetry(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}
