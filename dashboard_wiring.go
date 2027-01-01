package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const dashboardShutdownTimeout = 5 * time.Second

const maxHostNameLength = 253

var numericEnding = regexp.MustCompile(`(^|\.)[0-9]+$`)

var uiHostName = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?)*$`)

func validateUIAddr(addr string) error {
	if addr == "" {
		return errors.New("--ui needs an address such as 127.0.0.1:8080")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--ui %q is not a host:port address such as 127.0.0.1:8080: %w", addr, err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("--ui %q has an invalid port %q", addr, port)
	}
	if !validUIHost(host, strings.HasPrefix(addr, "[")) {
		return fmt.Errorf("--ui %q has an invalid host %q", addr, host)
	}
	return nil
}

func validUIHost(host string, bracketed bool) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return bracketed == ip.Is6()
	}
	if bracketed || host == "" {
		return !bracketed
	}
	name := strings.TrimSuffix(host, ".")
	return len(name) <= maxHostNameLength && uiHostName.MatchString(name) && !numericEnding.MatchString(name)
}

func dashboardAgents(cfg *config.Config) dashboard.AgentRoles {
	agent := func(a config.AgentConfig) dashboard.Agent {
		return dashboard.Agent{Provider: a.Provider, Model: a.Model, Effort: a.Effort}
	}
	roles := dashboard.AgentRoles{Coder: agent(cfg.Coder.ResolvedCoder())}
	if cfg.Reviewer.Enabled() {
		roles.Reviewer = agent(cfg.Reviewer.ResolvedReviewer())
	}
	return roles
}

type dashboardFeed struct {
	agents dashboard.AgentRoles
	logger *slog.Logger
	static *dashboard.Static
	server *dashboard.Server

	mu        sync.Mutex
	providers map[string]dashboard.ProviderPause
}

func newDashboardFeed(logger *slog.Logger, path, repository string, slots int, agents dashboard.AgentRoles) *dashboardFeed {
	warn := func(err error) { logger.Warn("dashboard", "err", err) }
	return &dashboardFeed{
		logger:    logger,
		agents:    agents,
		static:    dashboard.NewStatic(path, dashboard.StaticOptions{Repository: repository, Slots: slots, Agents: agents, Home: userHome(), Warn: warn}),
		providers: map[string]dashboard.ProviderPause{},
	}
}

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Clean(home)
}

func (d *dashboardFeed) listen(addr, repository string, slots int) string {
	srv := dashboard.NewServer(dashboard.ServerOptions{
		Repository: repository,
		Slots:      slots,
		Agents:     d.agents,
		Home:       userHome(),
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

func (d *dashboardFeed) observePause(ev runner.PauseEvent, impact delivery.PauseImpact) {
	p := dashboard.ProviderPause{
		Provider:   ev.Provider,
		Paused:     ev.Kind != runner.PauseEventRecovered,
		Probing:    ev.Kind == runner.PauseEventProbe,
		Reason:     ev.Reason,
		ObservedAt: ev.Time,
		ResetAt:    ev.ResetAt,
		Slots:      append([]int(nil), impact.Slots...),
		Runs:       append([]string(nil), impact.Runs...),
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
