package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/panel"
)

const (
	OverviewPath    = "/api/overview"
	RefreshInterval = 5 * time.Second
	jsonContent     = "application/json; charset=utf-8"
	htmlContent     = "text/html; charset=utf-8"
	noScanYet       = "the first scan has not finished"
)

type timeouts struct {
	read  time.Duration
	write time.Duration
	idle  time.Duration
	stop  time.Duration
}

var defaultTimeouts = timeouts{read: 10 * time.Second, write: 2 * time.Minute, idle: time.Minute, stop: 5 * time.Second}

type Server struct {
	home       string
	warn       func(error)
	instanceID string
	timeouts   timeouts
	factories  *factoryClient

	mu      sync.Mutex
	version uint64
	state   atomic.Pointer[overviewState]

	statistics statisticsPages
}

type overviewState struct {
	snapshot     *fleet.Snapshot
	signalCount  string
	html         []byte
	status       []byte
	repositories map[string]fleet.Repository
}

func NewServer(home string, schedule Schedule, warn func(error)) *Server {
	s := &Server{home: home, warn: warn, instanceID: panel.NewInstanceID(), timeouts: defaultTimeouts, factories: newFactoryClient()}
	s.statistics = statisticsPages{schedule: schedule, now: time.Now, render: s.renderStatistics}
	return s
}

func (s *Server) Publish(snap *fleet.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishOverview(snap)
}

func (s *Server) publishOverview(snap *fleet.Snapshot) {
	if err := s.render(snap); err != nil {
		s.warn(fmt.Errorf("overview not updated: %w", err))
	}
}

func (s *Server) render(snap *fleet.Snapshot) error {
	p := newPage(snap, s.home)
	if latest := s.statistics.latest.Load(); latest != nil {
		p.SignalCount = latest.signalCount
	}
	p.InstanceID = s.instanceID
	p.Assets = assetFingerprint
	p.RefreshMS = RefreshInterval.Milliseconds()
	html, err := renderPage(p, s.version)
	if err != nil {
		return err
	}
	version := s.version
	if previous := s.state.Load(); previous == nil || !bytes.Equal(html, previous.html) {
		version++
		if html, err = renderPage(p, version); err != nil {
			return err
		}
	}
	status, err := json.Marshal(newStatus(snap, s.instanceID, version))
	if err != nil {
		return fmt.Errorf("encode overview: %w", err)
	}
	s.version = version
	repositories := make(map[string]fleet.Repository, len(snap.Repositories))
	for _, repo := range snap.Repositories {
		repositories[repo.Name] = repo
	}
	s.state.Store(&overviewState{snapshot: snap, signalCount: p.SignalCount, html: html, status: append(status, '\n'), repositories: repositories})
	return nil
}

func renderPage(p page, version uint64) ([]byte, error) {
	p.Version = version
	return execute(pageTemplate, p)
}

func execute(t *template.Template, data any) ([]byte, error) {
	var html bytes.Buffer
	if err := t.Execute(&html, data); err != nil {
		return nil, fmt.Errorf("render %s: %w", t.Name(), err)
	}
	return html.Bytes(), nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !panel.AllowRead(w, r) {
		return
	}
	if r.URL.Path == StatisticsPath || r.URL.Path == statisticsStatusPath {
		s.serveStatistics(w, r)
		return
	}
	inRepository := strings.HasPrefix(r.URL.EscapedPath(), repositoryPrefix)
	if r.URL.Path != "/" && r.URL.Path != OverviewPath && !inRepository {
		http.NotFound(w, r)
		return
	}
	state := s.state.Load()
	if state == nil {
		http.Error(w, noScanYet, http.StatusServiceUnavailable)
		return
	}
	switch {
	case inRepository:
		s.serveRepository(w, r, state.repositories)
	case r.URL.Path == OverviewPath:
		panel.WriteResponse(w, r, jsonContent, state.status)
	default:
		panel.WriteResponse(w, r, htmlContent, state.html)
	}
}

func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	defer s.factories.close()
	srv := &http.Server{
		Handler:                      s,
		ReadTimeout:                  s.timeouts.read,
		WriteTimeout:                 s.timeouts.write,
		IdleTimeout:                  s.timeouts.idle,
		DisableGeneralOptionsHandler: true,
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	select {
	case err := <-served:
		return fmt.Errorf("serve overview: %w", err)
	case <-ctx.Done():
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), s.timeouts.stop)
	defer cancel()
	err := srv.Shutdown(stopCtx)
	if errors.Is(err, context.DeadlineExceeded) {
		err = srv.Close()
	}
	if stopped := <-served; !errors.Is(stopped, http.ErrServerClosed) {
		err = errors.Join(err, stopped)
	}
	if err != nil {
		return fmt.Errorf("stop overview: %w", err)
	}
	return nil
}
