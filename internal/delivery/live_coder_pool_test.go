package delivery_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
)

func TestPoolDoesNotRetryAHeldConflictMerge(t *testing.T) {
	held := delivery.NewHeldConflict(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var attempts, independent, idle atomic.Int32
	var ticks atomic.Int64
	pool := &factory.Pool{
		Slots: 1, Poll: 10 * time.Millisecond, Logger: discardLogger(),
		Now:         func() time.Time { return time.Unix(ticks.Add(3600), 0) },
		FetchClaims: func(context.Context) ([]github.OpenPRClaim, error) { return nil, nil },
		FetchIssues: func(_ context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
			var found []github.Issue
			for _, issue := range []github.Issue{held.Issue, {Number: 8}} {
				if !exclude[issue.Number] && len(found) < limit && (issue.Number != 8 || independent.Load() < 3) {
					found = append(found, issue)
				}
			}
			return found, nil
		},
		Work: func(ctx context.Context, slot int, issue github.Issue, _ func(string)) factory.WorkResult {
			if issue.Number == 8 {
				independent.Add(1)
				return factory.WorkMerged
			}
			attempts.Add(1)
			switch result := held.Work(ctx, slot, issue); result {
			case delivery.ResultHeld:
				return factory.WorkHeld
			case delivery.ResultFailed:
				return factory.WorkFailed
			default:
				t.Errorf("result = %v", result)
				return factory.WorkCanceled
			}
		},
		OnIdle: func(context.Context) factory.IdleResult {
			if idle.Add(1) > 5 {
				cancel()
			}
			return factory.IdleResult{Changed: true}
		},
	}
	done := make(chan struct{})
	go func() { pool.Run(ctx); close(done) }()
	held.ChangeWhilePaused()
	<-done
	if attempts.Load() != 1 || independent.Load() == 0 {
		t.Fatalf("held issue attempts = %d, independent runs = %d", attempts.Load(), independent.Load())
	}
	held.WantNoNewCoder()
}
