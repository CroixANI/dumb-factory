package factory

import (
	"context"
	"sync"

	"dumb-factory/internal/launch"
)

const maxLaunchFailures = 3

type launchFailures struct {
	mu          sync.Mutex
	limit       int
	consecutive int
	stopped     bool
}

func (f *launchFailures) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consecutive = 0
}

func (f *launchFailures) record() (stoppedNow bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.limit == 0 || f.stopped {
		return false
	}
	f.consecutive++
	f.stopped = f.consecutive >= f.limit
	return f.stopped
}

func (f *launchFailures) dispatchStopped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

func (p *Pool) trackLaunches(ctx context.Context, claims *slotClaims) context.Context {
	if !p.Once {
		claims.launchFailures.limit = maxLaunchFailures
	}
	ctx, _ = launch.Track(ctx, claims.launchFailures.reset)
	return ctx
}
