package git

import (
	"context"
	"regexp"
	"time"
)

const (
	fetchAttempts   = 4
	fetchRetryDelay = 250 * time.Millisecond
)

var trackingRefContention = regexp.MustCompile(`cannot lock ref 'refs/remotes/origin/[^']+': (?:is at [0-9a-f]+ but expected |reference already exists|reference is missing but expected |Unable to create '.*\.lock': File exists)` +
	`|cannot lock ref 'refs/remotes/origin/[^']+': unable to resolve reference 'refs/remotes/origin/[^']+'(?:\s|$)` +
	`|fetching ref refs/remotes/origin/\S+ failed: (?:incorrect old value provided|reference already exists)` +
	`|cannot lock references`)

type waitFunc func(context.Context, time.Duration) error

func waitContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	return ctx.Err()
}

func retryFetch(ctx context.Context, wait waitFunc, fetch func() error) error {
	for attempt := 1; ; attempt++ {
		err := fetch()
		if err == nil || attempt == fetchAttempts || !trackingRefContention.MatchString(err.Error()) {
			return err
		}
		if waitErr := wait(ctx, fetchRetryDelay); waitErr != nil {
			return waitErr
		}
	}
}
