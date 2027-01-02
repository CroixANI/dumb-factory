package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

type AgentRole string

const (
	AgentCoder    AgentRole = "coder"
	AgentReviewer AgentRole = "reviewer"
)

const maxAgentValueLength = 200

type AgentSettings struct {
	Provider  string
	Binary    string
	Transport string
	Model     string
	Effort    string
}

type AgentChange struct {
	Provider  *string
	Binary    *string
	Transport *string
	Model     *string
	Effort    *string
}

type RoleSnapshot struct {
	Enabled   bool
	Settings  AgentSettings
	Temporary bool
}

type AgentSnapshot struct {
	Revision uint64
	Coder    RoleSnapshot
	Reviewer RoleSnapshot

	generations roleGenerations
}

type roleGenerations struct {
	coder    uint64
	reviewer uint64
}

func (s AgentSnapshot) Generation(role AgentRole) uint64 {
	if role == AgentReviewer {
		return s.generations.reviewer
	}
	return s.generations.coder
}

type AgentUpdate struct {
	Before AgentSnapshot
	After  AgentSnapshot
}

func (u AgentUpdate) Changed() bool {
	return u.Before.Revision != u.After.Revision
}

type agentPair struct {
	coder    AgentSettings
	reviewer AgentSettings
}

func (p *agentPair) role(role AgentRole) *AgentSettings {
	if role == AgentReviewer {
		return &p.reviewer
	}
	return &p.coder
}

type LiveAgents struct {
	repo            string
	reviewerEnabled bool

	mu          sync.Mutex
	accepted    agentPair
	current     agentPair
	revision    uint64
	generations roleGenerations
	changed     chan struct{}
	observers   []func(AgentSnapshot)
}

func NewLiveAgents(cfg *Config) *LiveAgents {
	pair := agentPairFrom(cfg)
	return &LiveAgents{
		repo:            cfg.Repo,
		reviewerEnabled: cfg.Reviewer.Enabled(),
		accepted:        pair,
		current:         pair,
		changed:         make(chan struct{}),
	}
}

func (l *LiveAgents) Notify(observe func(AgentSnapshot)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.observers = append(l.observers, observe)
	observe(l.snapshot())
}

func (l *LiveAgents) Changes() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changed
}

func (l *LiveAgents) Snapshot() AgentSnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.snapshot()
}

func (l *LiveAgents) Hold(use func(AgentSnapshot) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return use(l.snapshot())
}

func (l *LiveAgents) Switch(role AgentRole, change AgentChange, preconditions ...func() error) (AgentUpdate, error) {
	if change == (AgentChange{}) {
		return AgentUpdate{}, errors.New("a switch must name at least one setting")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.checkRole(role); err != nil {
		return AgentUpdate{}, err
	}
	next := l.current
	target := next.role(role)
	settings, err := target.with(change)
	if err != nil {
		return AgentUpdate{}, fmt.Errorf("switch %s: %w", role, err)
	}
	if err := settings.validate(role); err != nil {
		return AgentUpdate{}, fmt.Errorf("switch %s: %w", role, err)
	}
	if !l.binaryAccepted(settings) {
		return AgentUpdate{}, fmt.Errorf("switch %s: binary %q is neither the default program of %s nor named for it in the accepted configuration; add it to the configuration file and reload",
			role, settings.Binary, settings.Provider)
	}
	if err := settings.validateProgramPath(); err != nil {
		return AgentUpdate{}, fmt.Errorf("switch %s: %w", role, err)
	}
	if err := checkPreconditions(preconditions); err != nil {
		return AgentUpdate{}, fmt.Errorf("switch %s: %w", role, err)
	}
	*target = settings
	return l.commit(l.accepted, next), nil
}

func (l *LiveAgents) Reset(role AgentRole, preconditions ...func() error) (AgentUpdate, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.checkRole(role); err != nil {
		return AgentUpdate{}, err
	}
	if err := checkPreconditions(preconditions); err != nil {
		return AgentUpdate{}, fmt.Errorf("reset %s: %w", role, err)
	}
	next := l.current
	*next.role(role) = *l.accepted.role(role)
	return l.commit(l.accepted, next), nil
}

func (l *LiveAgents) Reload(cfg *Config, preconditions ...func() error) (AgentUpdate, error) {
	if cfg == nil {
		return AgentUpdate{}, errors.New("reload: no configuration")
	}
	if !strings.EqualFold(cfg.Repo, l.repo) {
		return AgentUpdate{}, fmt.Errorf("reload: configuration names repository %q, but this factory runs %q", cfg.Repo, l.repo)
	}
	if cfg.Reviewer.Enabled() != l.reviewerEnabled {
		return AgentUpdate{}, errors.New("reload: enabling or disabling the reviewer needs a restart")
	}
	next := agentPairFrom(cfg)
	roles := []AgentRole{AgentCoder}
	if l.reviewerEnabled {
		roles = append(roles, AgentReviewer)
	}
	for _, role := range roles {
		settings := *next.role(role)
		if err := settings.validate(role); err != nil {
			return AgentUpdate{}, fmt.Errorf("reload %s: %w", role, err)
		}
		if err := settings.validateProgramPath(); err != nil {
			return AgentUpdate{}, fmt.Errorf("reload %s: %w", role, err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := checkPreconditions(preconditions); err != nil {
		return AgentUpdate{}, fmt.Errorf("reload: %w", err)
	}
	return l.commit(next, next), nil
}

func checkPreconditions(preconditions []func() error) error {
	for _, check := range preconditions {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func (l *LiveAgents) commit(accepted, current agentPair) AgentUpdate {
	before := l.snapshot()
	if accepted != l.accepted || current != l.current {
		if current.coder != l.current.coder {
			l.generations.coder++
		}
		if current.reviewer != l.current.reviewer {
			l.generations.reviewer++
		}
		l.accepted, l.current = accepted, current
		l.revision++
		for _, observe := range l.observers {
			observe(l.snapshot())
		}
		close(l.changed)
		l.changed = make(chan struct{})
	}
	return AgentUpdate{Before: before, After: l.snapshot()}
}

func (l *LiveAgents) snapshot() AgentSnapshot {
	snap := AgentSnapshot{
		Revision: l.revision,
		Coder:    RoleSnapshot{Enabled: true, Settings: l.current.coder, Temporary: l.current.coder != l.accepted.coder},

		generations: l.generations,
	}
	if l.reviewerEnabled {
		snap.Reviewer = RoleSnapshot{Enabled: true, Settings: l.current.reviewer, Temporary: l.current.reviewer != l.accepted.reviewer}
	}
	return snap
}

func (l *LiveAgents) checkRole(role AgentRole) error {
	switch role {
	case AgentCoder:
		return nil
	case AgentReviewer:
		if l.reviewerEnabled {
			return nil
		}
		return errors.New("the reviewer is disabled in the startup configuration; enabling it needs a restart")
	}
	return fmt.Errorf("unknown role %q, expected %s or %s", role, AgentCoder, AgentReviewer)
}

func (l *LiveAgents) binaryAccepted(settings AgentSettings) bool {
	if settings.Binary == defaultBinary(settings.Provider) {
		return true
	}
	for _, accepted := range []AgentSettings{l.accepted.coder, l.accepted.reviewer} {
		if accepted.Provider == settings.Provider && accepted.Binary == settings.Binary {
			return true
		}
	}
	return false
}

func agentPairFrom(cfg *Config) agentPair {
	pair := agentPair{coder: agentSettingsFrom(cfg.Coder.ResolvedCoder())}
	if cfg.Reviewer.Enabled() {
		pair.reviewer = agentSettingsFrom(cfg.Reviewer.ResolvedReviewer())
	}
	return pair
}

func agentSettingsFrom(agent AgentConfig) AgentSettings {
	return AgentSettings{
		Provider:  agent.Provider,
		Binary:    agent.Binary,
		Transport: agent.EffectiveTransport(),
		Model:     strings.TrimSpace(agent.Model),
		Effort:    strings.TrimSpace(agent.Effort),
	}
}

func (s AgentSettings) AgentConfig() AgentConfig {
	return AgentConfig{Provider: s.Provider, Binary: s.Binary, Transport: s.Transport, Model: s.Model, Effort: s.Effort}
}

func (s AgentSettings) with(change AgentChange) (AgentSettings, error) {
	if change.Provider != nil {
		provider := normalizeProvider(*change.Provider)
		if !IsSupportedProvider(provider) {
			return AgentSettings{}, fmt.Errorf("unsupported provider %q", *change.Provider)
		}
		if provider != s.Provider {
			s = AgentSettings{Provider: provider}
		}
	}
	for _, field := range []struct {
		target *string
		value  *string
	}{
		{&s.Binary, change.Binary},
		{&s.Transport, change.Transport},
		{&s.Model, change.Model},
		{&s.Effort, change.Effort},
	} {
		if field.value != nil {
			*field.target = strings.TrimSpace(*field.value)
		}
	}
	if s.Binary == "" {
		s.Binary = defaultBinary(s.Provider)
	}
	return agentSettingsFrom(s.AgentConfig()), nil
}

func (s AgentSettings) validate(role AgentRole) error {
	if !IsSupportedProvider(s.Provider) {
		return fmt.Errorf("unsupported provider %q", s.Provider)
	}
	if err := s.AgentConfig().validateTransport(string(role)); err != nil {
		return err
	}
	if err := validateAgentValue("model", s.Model); err != nil {
		return err
	}
	return validateAgentValue("effort", s.Effort)
}

func (s AgentSettings) validateProgramPath() error {
	isPath := strings.ContainsAny(s.Binary, `/\`) || filepath.VolumeName(s.Binary) != ""
	if isPath && !filepath.IsAbs(s.Binary) {
		return fmt.Errorf("binary %q must be a program name or an absolute path; correct it in the configuration file and reload", s.Binary)
	}
	return nil
}

func validateAgentValue(field, value string) error {
	if len(value) > maxAgentValueLength || strings.HasPrefix(value, "-") || strings.ContainsFunc(value, unicode.IsControl) {
		return fmt.Errorf("%s %q is not a valid value", field, value)
	}
	return nil
}

func defaultBinary(provider string) string {
	return AgentConfig{Provider: provider}.EffectiveBinary()
}
