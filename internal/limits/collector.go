package limits

import (
	"context"
	"log/slog"
	"time"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const (
	readTimeout = 30 * time.Second
	maxInterval = 2 * time.Hour
)

type Options struct {
	Programs map[string]Program
	Interval time.Duration
	Writer   *store.Writer
	Logger   *slog.Logger
	Clock    runner.Clock
}

type source struct {
	provider string
	program  Program
	adapter  Adapter

	interval  time.Duration
	next      time.Time
	failures  int
	reason    Reason
	startedAt time.Time
	timedOut  bool
	cancel    context.CancelFunc
	stopped   bool
}

type result struct {
	source  *source
	entries []store.ProviderLimits
	reason  Reason
}

type collector struct {
	Options
	sources []*source
	results chan result
}

func Start(ctx context.Context, opts Options) (stop func()) {
	return start(ctx, opts, adapters)
}

func start(ctx context.Context, opts Options, adapters map[string]Adapter) (stop func()) {
	c := &collector{Options: opts}
	for provider, program := range opts.Programs {
		if adapter := adapters[provider]; adapter != nil {
			c.sources = append(c.sources, &source{provider: provider, program: program, adapter: adapter, interval: opts.Interval})
		}
	}
	c.results = make(chan result, len(c.sources))
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (c *collector) run(ctx context.Context) {
	for ctx.Err() == nil {
		timer := c.Clock.NewTimer(c.startDue(ctx))
		select {
		case <-ctx.Done():
		case <-timer.C():
			c.Writer.Refresh()
		case r := <-c.results:
			c.finish(ctx, r)
			c.Writer.Refresh()
		}
		timer.Stop()
	}
	for _, s := range c.sources {
		if s.cancel != nil {
			s.cancel()
			<-c.results
		}
	}
}

func (c *collector) startDue(ctx context.Context) (wait time.Duration) {
	now := c.Clock.Now()
	wait = c.Interval
	readings := c.Writer.Snapshot().ProviderLimits
	for _, s := range c.sources {
		if s.stopped {
			continue
		}
		if s.cancel == nil {
			if delay := c.untilRead(s, readings, now); delay > 0 {
				wait = min(wait, delay)
				continue
			}
			c.read(ctx, s, now)
		}
		if s.timedOut {
			continue
		}
		if remaining := s.startedAt.Add(readTimeout).Sub(now); remaining > 0 {
			wait = min(wait, remaining)
		} else {
			s.timedOut = true
			s.cancel()
		}
	}
	return wait
}

func (c *collector) untilRead(s *source, readings []store.ProviderLimits, now time.Time) time.Duration {
	var ages []time.Duration
	for _, l := range readings {
		if l.Provider == s.provider {
			ages = append(ages, now.Sub(l.ObservedAt))
		}
	}
	return longestDelay(s.next.Sub(now), c.Interval, ages)
}

func longestDelay(untilPlanned, interval time.Duration, readingAges []time.Duration) time.Duration {
	delay := untilPlanned
	for _, age := range readingAges {
		if age >= 0 && age < interval {
			delay = max(delay, interval-age)
		}
	}
	return delay
}

func (c *collector) read(ctx context.Context, s *source, now time.Time) {
	ctx, s.cancel = context.WithCancel(ctx)
	s.startedAt, s.timedOut = now, false
	go func() {
		entries, reason := s.adapter(ctx, s.program)
		c.results <- result{source: s, entries: entries, reason: reason}
	}()
}

func (c *collector) finish(ctx context.Context, r result) {
	s := r.source
	s.cancel()
	s.cancel = nil
	if ctx.Err() != nil {
		return
	}
	if r.reason == ReasonModelUsed {
		s.stopped = true
		c.Logger.Warn("provider limit read used the model, not reading this provider again before a restart", "provider", s.provider, "reason", r.reason)
		return
	}
	if r.reason == "" {
		c.Writer.RecordLimits(s.provider, s.startedAt, r.entries)
		if s.failures > 0 {
			c.Logger.Info("provider limits are read again", "provider", s.provider, "reason", s.reason, "failed_reads", s.failures)
		}
		s.failures, s.interval = 0, c.Interval
	} else {
		s.reason = r.reason
		if s.timedOut {
			s.reason = ReasonTimeout
		}
		s.failures++
		s.interval = min(2*s.interval, maxInterval)
		if s.failures == 1 {
			c.Logger.Warn("provider limits were not read, retrying in the background", "provider", s.provider, "reason", s.reason, "next_read_in", s.interval)
		}
	}
	s.next = s.startedAt.Add(s.interval)
}
