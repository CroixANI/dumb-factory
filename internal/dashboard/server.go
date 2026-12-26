package dashboard

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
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

const StatusPath = "/api/status"

const DefaultRefreshInterval = 5 * time.Second

const readHeaderTimeout = 10 * time.Second

const contentSecurityPolicy = "default-src 'none'; img-src data:; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

type ServerOptions struct {
	Repository      string
	Slots           int
	HistoryLimit    int
	RefreshInterval time.Duration
	Warn            func(error)
}

type ProviderStatus struct {
	Provider    string     `json:"provider"`
	Groups      []string   `json:"groups,omitempty"`
	Status      string     `json:"status"`
	Reason      string     `json:"reason,omitempty"`
	ReasonCode  string     `json:"reason_code,omitempty"`
	ObservedAt  *time.Time `json:"observed_at,omitempty"`
	NextAttempt *time.Time `json:"next_attempt,omitempty"`
	ResetAt     *time.Time `json:"reset_at,omitempty"`
	Slots       []int      `json:"slots"`
	Cycles      []string   `json:"cycles"`
}

type Status struct {
	InstanceID  string                `json:"instance_id"`
	Repository  string                `json:"repository"`
	Version     uint64                `json:"version"`
	GeneratedAt *time.Time            `json:"generated_at,omitempty"`
	UpdatedAt   *time.Time            `json:"updated_at,omitempty"`
	Slots       int                   `json:"slots"`
	SlotCards   []store.SlotCard      `json:"slot_cards"`
	WaitingPRs  []store.WaitingCard   `json:"waiting_prs"`
	Active      []store.RunSummary    `json:"active"`
	Waiting     []store.RunSummary    `json:"waiting"`
	Recent      []store.RunSummary    `json:"recent"`
	Aggregates  store.Aggregates      `json:"aggregates"`
	Tasks       store.TaskSummary     `json:"tasks"`
	Releases    ReleaseStatus         `json:"releases"`
	Telemetry   store.TelemetryHealth `json:"telemetry"`
	Providers   []ProviderStatus      `json:"providers"`

	ProviderLimits []store.ProviderLimits `json:"provider_limits"`
}

type liveState struct {
	version uint64
	html    []byte
	status  []byte
}

type Server struct {
	opts       ServerOptions
	instanceID string

	mu        sync.Mutex
	snap      *store.Snapshot
	providers []ProviderPause
	version   uint64
	state     atomic.Pointer[liveState]

	wrap func(http.Handler) http.Handler

	srvMu   sync.Mutex
	srv     *http.Server
	addr    net.Addr
	served  chan struct{}
	stopped bool
}

func NewServer(opts ServerOptions) *Server {
	if opts.HistoryLimit <= 0 {
		opts.HistoryLimit = DefaultHistoryLimit
	}
	if opts.RefreshInterval <= 0 {
		opts.RefreshInterval = DefaultRefreshInterval
	}
	s := &Server{opts: opts, instanceID: newInstanceID()}
	s.mu.Lock()
	s.rebuildLocked()
	s.mu.Unlock()
	return s
}

func newInstanceID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	return hex.EncodeToString(id[:])
}

func (s *Server) Publish(snap *store.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap = snap
	s.rebuildLocked()
}

func (s *Server) SetProviders(p []ProviderPause) {
	cp := copyProviders(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers = cp
	s.rebuildLocked()
}

func (s *Server) Version() uint64 { return s.state.Load().version }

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
		live:         true,
	}
	p := buildPage(in)
	p.InstanceID = s.instanceID
	p.Version = version
	p.RefreshMS = s.opts.RefreshInterval.Milliseconds()
	var html bytes.Buffer
	if err := pageTemplate.Execute(&html, p); err != nil {
		return nil, fmt.Errorf("render live dashboard: %w", err)
	}
	status, err := json.Marshal(newStatus(in, s.instanceID, version))
	if err != nil {
		return nil, fmt.Errorf("encode dashboard status: %w", err)
	}
	return &liveState{version: version, html: html.Bytes(), status: append(status, '\n')}, nil
}

func newStatus(in Input, instanceID string, version uint64) Status {
	entries := providerEntries(in)
	st := Status{
		InstanceID: instanceID,
		Repository: in.Repository,
		Version:    version,
		Slots:      in.Slots,
		SlotCards:  store.ProjectSlots(withLivePauses(in.Snapshot, entries), in.Slots),
		WaitingPRs: store.ProjectWaiting(in.Snapshot),
		Active:     []store.RunSummary{},
		Waiting:    []store.RunSummary{},
		Recent:     []store.RunSummary{},
		Tasks:      statusTasks(store.TaskSummary{}, in.HistoryLimit),
		Releases:   statusReleases(nil, in.HistoryLimit),
		Providers:  []ProviderStatus{},

		ProviderLimits: []store.ProviderLimits{},
	}
	if snap := in.Snapshot; snap != nil {
		st.Tasks = statusTasks(snap.Tasks, in.HistoryLimit)
		st.Releases = statusReleases(snap.Releases, in.HistoryLimit)
		st.GeneratedAt = timePtr(snap.GeneratedAt)
		st.Active = append(st.Active, snap.Active...)
		st.Waiting = append(st.Waiting, snap.Waiting...)
		recent := snap.Recent
		if len(recent) > in.HistoryLimit {
			recent = recent[:in.HistoryLimit]
		}
		st.Recent = append(st.Recent, recent...)
		st.Aggregates = snap.Aggregates
		st.Telemetry = snap.Health
		st.ProviderLimits = store.CloneProviderLimits(snap.ProviderLimits)
	}
	st.UpdatedAt = timePtr(lastDataChange(in))
	for _, e := range entries {
		st.Providers = append(st.Providers, newProviderStatus(e))
	}
	return st
}

func statusTasks(t store.TaskSummary, historyLimit int) store.TaskSummary {
	t.ByDay = nonNil(t.ByDay)
	t.Active = nonNil(t.Active)
	t.Waiting = nonNil(t.Waiting)
	t.History = nonNil(t.History)
	if historyLimit > 0 && len(t.History) > historyLimit {
		t.History = t.History[:historyLimit]
	}
	return t
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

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

func (s *Server) Addr() net.Addr {
	s.srvMu.Lock()
	defer s.srvMu.Unlock()
	return s.addr
}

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
