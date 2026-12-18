package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// dashboardShutdownTimeout bounds how long shutdown waits for in-flight
// dashboard requests before the live server is closed forcibly.
const dashboardShutdownTimeout = 5 * time.Second

// validateUIAddr checks the value of --ui: an explicit host:port. A bare
// port or a missing port is rejected so the factory never guesses which
// interface to expose; ":8080" is accepted because the operator wrote it
// explicitly.
func validateUIAddr(addr string) error {
	if addr == "" {
		return errors.New("--ui needs an address such as 127.0.0.1:8080")
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--ui %q is not a host:port address such as 127.0.0.1:8080: %w", addr, err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("--ui %q has an invalid port %q", addr, port)
	}
	return nil
}

// dashboardFeed keeps the offline dashboard.html and the optional live
// server in sync with the telemetry writer. Both views render the same
// immutable snapshots and the same provider notices, so they agree on every
// observed value. Nothing it does can stop the factory: failures are
// warnings, and a panic while rendering is contained.
type dashboardFeed struct {
	logger *slog.Logger
	static *dashboard.Static
	server *dashboard.Server

	mu        sync.Mutex
	providers map[string]dashboard.ProviderPause
}

// newDashboardFeed returns the feed that writes the static page to path. The
// live server is created and bound only by listen.
func newDashboardFeed(logger *slog.Logger, path, repository string, slots int) *dashboardFeed {
	warn := func(err error) { logger.Warn("dashboard", "err", err) }
	return &dashboardFeed{
		logger:    logger,
		static:    dashboard.NewStatic(path, dashboard.StaticOptions{Repository: repository, Slots: slots, Warn: warn}),
		providers: map[string]dashboard.ProviderPause{},
	}
}

// listen starts the live dashboard on exactly addr and returns the bound
// address. A bind failure is logged and leaves nothing listening: the
// factory keeps working with the offline file only.
func (d *dashboardFeed) listen(addr, repository string, slots int) string {
	srv := dashboard.NewServer(dashboard.ServerOptions{
		Repository: repository,
		Slots:      slots,
		Warn:       func(err error) { d.logger.Warn("dashboard", "err", err) },
	})
	if err := srv.Start(addr); err != nil {
		d.logger.Error("live dashboard not started; continuing with the offline dashboard only", "addr", addr, "err", err)
		return ""
	}
	d.server = srv
	bound := srv.Addr().String()
	d.logger.Info("live dashboard listening", "addr", bound)
	return bound
}

// publish is the telemetry writer's OnSnapshot callback. It renders both
// views from snap on the writer goroutine, so it must neither block for long
// nor panic.
func (d *dashboardFeed) publish(snap *store.Snapshot) {
	defer func() {
		if r := recover(); r != nil {
			d.logger.Warn("dashboard update failed, continuing without it", "panic", fmt.Sprint(r))
		}
	}()
	d.static.Publish(snap)
	if d.server != nil {
		d.server.Publish(snap)
	}
}

// observePause records a sanitized provider transition for both views. It
// runs before the transition reaches the writer, so the snapshot that the
// writer publishes for it already renders the new notice. Notices only
// describe pauses of this process: nothing is restored from an earlier run.
func (d *dashboardFeed) observePause(ev runner.PauseEvent, slots []int) {
	p := dashboard.ProviderPause{
		Provider:   ev.Provider,
		Paused:     ev.Kind != runner.PauseEventRecovered,
		Probing:    ev.Kind == runner.PauseEventProbe,
		Reason:     ev.Reason,
		ObservedAt: ev.Time,
		ResetAt:    ev.ResetAt,
		Slots:      append([]int(nil), slots...),
	}
	if p.Paused {
		p.NextAttempt = ev.NextAttempt
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.providers[ev.Provider] = p
	list := make([]dashboard.ProviderPause, 0, len(d.providers))
	for _, v := range d.providers {
		list = append(list, v)
	}
	d.static.SetProviders(list)
	if d.server != nil {
		d.server.SetProviders(list)
	}
}

// shutdown stops the live server, waiting for in-flight requests until the
// timeout. It is safe to call more than once and without a live server.
func (d *dashboardFeed) shutdown(timeout time.Duration) {
	if d == nil || d.server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := d.server.Shutdown(ctx); err != nil {
		d.logger.Warn("live dashboard did not stop cleanly", "err", err)
	}
}
