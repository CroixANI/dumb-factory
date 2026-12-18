package dashboard

import (
	"fmt"
	"sync"

	"dumb-factory/internal/store"
)

// StaticOptions configures a Static publisher.
type StaticOptions struct {
	// Repository is the normalized owner/repo shown on the page.
	Repository string
	// Slots is the configured slot capacity.
	Slots int
	// HistoryLimit bounds the finished runs shown (DefaultHistoryLimit by
	// default).
	HistoryLimit int
	// Warn receives write failures. Nil discards them.
	Warn func(error)
}

// Static keeps the offline dashboard.html in sync with telemetry snapshots.
// Publish matches store.WriterOptions.OnSnapshot, so the single telemetry
// writer regenerates the page on transitions but never on heartbeats alone.
// Failures are reported as warnings and never stop the factory.
type Static struct {
	path string
	opts StaticOptions

	mu        sync.Mutex
	providers []ProviderPause
	failing   int
}

// NewStatic returns a publisher that writes the dashboard to path.
func NewStatic(path string, opts StaticOptions) *Static {
	return &Static{path: path, opts: opts}
}

// SetProviders replaces the provider availability notices rendered by later
// Publish calls.
func (s *Static) SetProviders(p []ProviderPause) {
	cp := make([]ProviderPause, len(p))
	for i := range p {
		cp[i] = p[i]
		cp[i].Slots = append([]int(nil), p[i].Slots...)
	}
	s.mu.Lock()
	s.providers = cp
	s.mu.Unlock()
}

// Publish renders snap and atomically replaces the dashboard file. A failure
// is passed to Warn on the first failure of a streak only.
func (s *Static) Publish(snap *store.Snapshot) {
	_ = s.Write(snap)
}

// Write is Publish with the error returned.
func (s *Static) Write(snap *store.Snapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := WriteFile(s.path, Input{
		Repository:   s.opts.Repository,
		Slots:        s.opts.Slots,
		Snapshot:     snap,
		Providers:    s.providers,
		HistoryLimit: s.opts.HistoryLimit,
	})
	if err != nil {
		s.failing++
		if s.failing == 1 {
			s.warn(fmt.Errorf("dashboard update failed, continuing without it: %w", err))
		}
		return err
	}
	if s.failing > 0 {
		s.warn(fmt.Errorf("dashboard recovered after %d failed writes", s.failing))
		s.failing = 0
	}
	return nil
}

func (s *Static) warn(err error) {
	if s.opts.Warn != nil {
		s.opts.Warn(err)
	}
}
