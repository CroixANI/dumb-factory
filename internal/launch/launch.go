package launch

import (
	"context"
	"sync"
)

type attemptKey struct{}

type Attempt struct {
	parent  *Attempt
	onStart func()
	mu      sync.Mutex
	started bool
	failure error
}

func Track(ctx context.Context, onStart func()) (context.Context, *Attempt) {
	attempt := &Attempt{parent: fromContext(ctx), onStart: onStart}
	return context.WithValue(ctx, attemptKey{}, attempt), attempt
}

func Started(ctx context.Context) {
	for attempt := fromContext(ctx); attempt != nil; attempt = attempt.parent {
		attempt.mu.Lock()
		attempt.started = true
		attempt.mu.Unlock()
		if attempt.onStart != nil {
			attempt.onStart()
		}
	}
}

func Failed(ctx context.Context, err error) {
	attempt := fromContext(ctx)
	if attempt == nil {
		return
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	if !attempt.started {
		attempt.failure = err
	}
}

func (a *Attempt) FailureBeforeStart() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.started {
		return nil
	}
	return a.failure
}

func fromContext(ctx context.Context) *Attempt {
	attempt, _ := ctx.Value(attemptKey{}).(*Attempt)
	return attempt
}
