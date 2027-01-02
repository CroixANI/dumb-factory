package factory

import (
	"context"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

type discoveryKey struct{}

type discovery struct {
	incomplete bool
	paused     bool
	blockers   [][]string
}

func (d *discovery) reason(issues map[int]issueClaim) string {
	if d == nil {
		return "unknown"
	}
	if d.paused {
		return "paused"
	}
	watched := make(map[string]readypr.WatchState)
	for n, claim := range issues {
		if claim.watch != readypr.Unwatched {
			ref := github.RelatedIssue{Number: n}
			watched[ref.Ref("", "")] = claim.watch
		}
	}
	unknown := d.incomplete
	for _, blockers := range d.blockers {
		ready, unread := true, false
		for _, ref := range blockers {
			switch watched[ref] {
			case readypr.WatchReady:
			case readypr.WatchUnknown:
				unread = true
			default:
				ready = false
			}
		}
		if ready && !unread {
			return "blocked_by_merge"
		}
		unknown = unknown || ready && unread
	}
	switch {
	case unknown:
		return "unknown"
	case len(d.blockers) != 0:
		return "blocked"
	default:
		return "no_tasks"
	}
}

func (s *slotClaims) watchContext(ctx context.Context, owner claimOwner) context.Context {
	if s == nil || s.freeSlots.report == nil {
		return ctx
	}
	return readypr.WithWatch(ctx, func(state readypr.WatchState) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if claim, ok := s.issues[owner.issue]; ok && claim.owner == owner {
			claim.watch = state
			s.issues[owner.issue] = claim
		}
	})
}

type freeSlots struct {
	report    func(string)
	capacity  prCapacity
	discovery string
	paused    bool
	last      string
}

func (s *slotClaims) claimsFailed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.freeSlots.capacity.open = nil
	s.freeSlots.discovery = "unknown"
	s.reportFreeSlots()
}

func (s *slotClaims) recordCapacity(capacity prCapacity) (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prs, reserved := capacity.count(s.issues)
	s.freeSlots.capacity = capacity
	s.freeSlots.publish(prs + reserved)
	return prs, reserved
}

func (s *slotClaims) reportFreeSlots() {
	f := &s.freeSlots
	if f.report == nil {
		return
	}
	var prs, reserved int
	if f.capacity.limit > 0 {
		prs, reserved = f.capacity.count(s.issues)
	}
	f.publish(prs + reserved)
}

func (f *freeSlots) publish(used int) {
	if f.report == nil {
		return
	}
	reason := f.discovery
	switch {
	case f.paused:
		reason = "paused"
	case f.capacity.limit > 0 && used >= f.capacity.limit:
		reason = "pr_limit"
	case reason == "":
		reason = "unknown"
	}
	if reason != f.last {
		f.last = reason
		f.report(reason)
	}
}

func (s *slotClaims) discovered(d *discovery) {
	if s.freeSlots.report == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.freeSlots.discovery = d.reason(s.issues)
	s.reportFreeSlots()
}

func (p *Pool) observeGate(s *slotClaims) (bool, <-chan struct{}, time.Time) {
	if s.freeSlots.report == nil {
		return p.dispatchReady()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ready, changed, next := p.dispatchReady()
	if s.freeSlots.paused == ready || s.freeSlots.last == "" {
		s.freeSlots.paused = !ready
		s.reportFreeSlots()
	}
	return ready, changed, next
}

func (p *Pool) trackGate(ctx context.Context, s *slotClaims, now func() time.Time) func() {
	gate, ok := p.Gate.(interface{ DispatchChanges() <-chan struct{} })
	if !ok || s.freeSlots.report == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			changed := gate.DispatchChanges()
			_, _, next := p.observeGate(s)
			var tick <-chan time.Time
			var timer *time.Timer
			if !next.IsZero() {
				timer = time.NewTimer(max(next.Sub(now()), time.Millisecond))
				tick = timer.C
			}
			select {
			case <-changed:
			case <-tick:
			case <-ctx.Done():
			}
			if timer != nil {
				timer.Stop()
			}
		}
	}()
	return func() { cancel(); <-done }
}
