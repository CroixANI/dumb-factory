package dashboard

import (
	"fmt"
	"sync"

	"dumb-factory/internal/store"
)

type StaticOptions struct {
	Agents       AgentRoles
	Repository   string
	Slots        int
	HistoryLimit int
	Home         string
	Warn         func(error)
}

type Static struct {
	path string
	opts StaticOptions

	mu        sync.Mutex
	providers []ProviderPause
	failing   int
}

func NewStatic(path string, opts StaticOptions) *Static {
	return &Static{path: path, opts: opts}
}

func (s *Static) SetProviders(p []ProviderPause) {
	cp := copyProviders(p)
	s.mu.Lock()
	s.providers = cp
	s.mu.Unlock()
}

func (s *Static) Publish(snap *store.Snapshot) {
	_ = s.Write(snap)
}

func (s *Static) Write(snap *store.Snapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := WriteFile(s.path, Input{
		Repository:   s.opts.Repository,
		Slots:        s.opts.Slots,
		Agents:       s.opts.Agents,
		Snapshot:     snap,
		Providers:    s.providers,
		HistoryLimit: s.opts.HistoryLimit,
		Home:         s.opts.Home,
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
