package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"dumb-factory/internal/store"
)

// StatusPath is the read-only JSON status endpoint of the live dashboard.
const StatusPath = "/api/status"

// DefaultRefreshInterval is how often the live page polls StatusPath.
const DefaultRefreshInterval = 5 * time.Second

// readHeaderTimeout bounds slow clients that never finish their headers.
const readHeaderTimeout = 10 * time.Second

// contentSecurityPolicy keeps the served page offline: it may run only its
// own inline script and styles and talk only to this server.
const contentSecurityPolicy = "default-src 'none'; img-src data:; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// ServerOptions configures a live dashboard Server.
type ServerOptions struct {
	// Repository is the normalized owner/repo shown on the page.
	Repository string
	// Slots is the configured slot capacity.
	Slots int
	// HistoryLimit bounds the finished runs shown and returned by the API
	// (DefaultHistoryLimit by default).
	HistoryLimit int
	// RefreshInterval is how often the page polls for changes
	// (DefaultRefreshInterval when zero or negative).
	RefreshInterval time.Duration
	// Warn receives render and serve failures. Nil discards them.
	Warn func(error)
}

// ProviderStatus is the sanitized provider availability returned by the
// status API. Status is "paused", "probing" or "recovered"; an expired
// NextAttempt never turns a paused provider into a recovered one.
type ProviderStatus struct {
	Provider    string     `json:"provider"`
	Status      string     `json:"status"`
	Reason      string     `json:"reason,omitempty"`
	ObservedAt  *time.Time `json:"observed_at,omitempty"`
	NextAttempt *time.Time `json:"next_attempt,omitempty"`
	ResetAt     *time.Time `json:"reset_at,omitempty"`
	Slots       []int      `json:"slots"`
}

// Status is the JSON document served at StatusPath. Runs carry log file
// paths only, never transcript content. Metric totals are null when no
// sample was measured, distinguishing unknown values from measured zeros.
type Status struct {
	Repository string `json:"repository"`
	// Version increases whenever the snapshot or provider state changes.
	Version     uint64                `json:"version"`
	GeneratedAt *time.Time            `json:"generated_at,omitempty"`
	Slots       int                   `json:"slots"`
	Active      []store.RunSummary    `json:"active"`
	Recent      []store.RunSummary    `json:"recent"`
	Aggregates  store.Aggregates      `json:"aggregates"`
	Telemetry   store.TelemetryHealth `json:"telemetry"`
	Providers   []ProviderStatus      `json:"providers"`
}

// liveState is one immutable, pre-rendered view. Readers load it atomically
// and never observe a partial update.
type liveState struct {
	version uint64
	html    []byte
	status  []byte
}

// Server serves the live dashboard at "/" and the read-only status API at
// StatusPath from immutable snapshots. Publish matches
// store.WriterOptions.OnSnapshot. The server binds no port until Start is
// called with an explicit address.
type Server struct {
	opts ServerOptions

	// mu serializes updates; readers use state only.
	mu        sync.Mutex
	snap      *store.Snapshot
	providers []ProviderPause
	version   uint64
	state     atomic.Pointer[liveState]

	// wrap, if set, wraps the handler installed by Start (tests only).
	wrap func(http.Handler) http.Handler

	srvMu   sync.Mutex
	srv     *http.Server
	addr    net.Addr
	served  chan struct{}
	stopped bool
}

// NewServer returns a live dashboard showing an empty snapshot until the
// first Publish.
func NewServer(opts ServerOptions) *Server {
	if opts.HistoryLimit <= 0 {
		opts.HistoryLimit = DefaultHistoryLimit
	}
	if opts.RefreshInterval <= 0 {
		opts.RefreshInterval = DefaultRefreshInterval
	}
	s := &Server{opts: opts}
	s.mu.Lock()
	s.rebuildLocked()
	s.mu.Unlock()
	return s
}

// Publish replaces the served snapshot. Snapshots published by the
// telemetry writer are immutable and are not copied.
func (s *Server) Publish(snap *store.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap = snap
	s.rebuildLocked()
}

// SetProviders replaces the provider availability notices. A deadline
// change shows up as a new NextAttempt; recovery is shown only when a notice
// reports Paused false.
func (s *Server) SetProviders(p []ProviderPause) {
	cp := copyProviders(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers = cp
	s.rebuildLocked()
}

// Version reports the version of the currently served state.
func (s *Server) Version() uint64 { return s.state.Load().version }

// rebuildLocked renders a new immutable state. On a render failure the
// previous state stays served.
func (s *Server) rebuildLocked() {
	s.version++
	st, err := s.render(s.version)
	if err != nil {
		s.warn(err)
		return
	}
	s.state.Store(st)
}

func (s *Server) render(version uint64) (*liveState, error) {
	in := Input{
		Repository:   s.opts.Repository,
		Slots:        s.opts.Slots,
		Snapshot:     s.snap,
		Providers:    s.providers,
		HistoryLimit: s.opts.HistoryLimit,
	}
	p := buildPage(in)
	p.Live = true
	p.Version = version
	p.RefreshMS = s.opts.RefreshInterval.Milliseconds()
	var html bytes.Buffer
	if err := pageTemplate.Execute(&html, p); err != nil {
		return nil, fmt.Errorf("render live dashboard: %w", err)
	}
	status, err := json.Marshal(newStatus(in, version))
	if err != nil {
		return nil, fmt.Errorf("encode dashboard status: %w", err)
	}
	return &liveState{version: version, html: html.Bytes(), status: append(status, '\n')}, nil
}

func newStatus(in Input, version uint64) Status {
	st := Status{
		Repository: in.Repository,
		Version:    version,
		Slots:      in.Slots,
		Active:     []store.RunSummary{},
		Recent:     []store.RunSummary{},
		Providers:  []ProviderStatus{},
	}
	if snap := in.Snapshot; snap != nil {
		st.GeneratedAt = timePtr(snap.GeneratedAt)
		st.Active = append(st.Active, snap.Active...)
		recent := snap.Recent
		if len(recent) > in.HistoryLimit {
			recent = recent[:in.HistoryLimit]
		}
		st.Recent = append(st.Recent, recent...)
		st.Aggregates = snap.Aggregates
		st.Telemetry = snap.Health
	}
	for _, p := range sortedProviders(in.Providers) {
		ps := ProviderStatus{
			Provider:    p.Provider,
			Status:      newPause(p).Status,
			Reason:      p.Reason,
			ObservedAt:  timePtr(p.ObservedAt),
			NextAttempt: timePtr(p.NextAttempt),
			ResetAt:     timePtr(p.ResetAt),
			Slots:       append([]int{}, p.Slots...),
		}
		if !p.Paused {
			ps.NextAttempt = nil
		}
		st.Providers = append(st.Providers, ps)
	}
	return st
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// Handler returns the read-only HTTP handler. It accepts GET and HEAD on
// "/" and StatusPath only.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	var body []byte
	var contentType string
	st := s.state.Load()
	switch r.URL.Path {
	case "/":
		body, contentType = st.html, "text/html; charset=utf-8"
	case StatusPath:
		body, contentType = st.status, "application/json; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Dashboard-Version", strconv.FormatUint(st.version, 10))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}

// Start binds addr and serves the dashboard in the background until
// Shutdown. The address must be explicit; a bind failure is returned and
// leaves nothing listening.
func (s *Server) Start(addr string) error {
	if addr == "" {
		return errors.New("dashboard listen: an explicit address is required")
	}
	s.srvMu.Lock()
	defer s.srvMu.Unlock()
	if s.srv != nil || s.stopped {
		return errors.New("dashboard listen: server already started")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("dashboard listen %s: %w", addr, err)
	}
	h := s.Handler()
	if s.wrap != nil {
		h = s.wrap(h)
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
	}
	s.srv, s.addr, s.served = srv, ln.Addr(), make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.warn(fmt.Errorf("dashboard server stopped: %w", err))
		}
	}(s.served)
	return nil
}

// Addr returns the bound address, or nil before Start.
func (s *Server) Addr() net.Addr {
	s.srvMu.Lock()
	defer s.srvMu.Unlock()
	return s.addr
}

// Shutdown stops accepting connections, waits for in-flight requests until
// ctx ends and returns after the serve loop has exited. It is a no-op when
// the server never started and may be called more than once.
func (s *Server) Shutdown(ctx context.Context) error {
	s.srvMu.Lock()
	s.stopped = true
	srv, done := s.srv, s.served
	s.srvMu.Unlock()
	if srv == nil {
		return nil
	}
	err := srv.Shutdown(ctx)
	if err != nil {
		_ = srv.Close()
	}
	<-done
	if err != nil {
		return fmt.Errorf("dashboard shutdown: %w", err)
	}
	return nil
}

func (s *Server) warn(err error) {
	if s.opts.Warn != nil {
		s.opts.Warn(err)
	}
}
