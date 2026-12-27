package config

import (
	"fmt"
	"slices"
	"time"
)

const (
	DefaultLimitPollMinutes = 10
	minLimitPollMinutes     = 5
	maxLimitPollMinutes     = 15
)

type ProviderLimitsConfig struct {
	Providers   []string `json:"providers"`
	PollMinutes *int     `json:"poll_minutes,omitempty"`
}

func (p *ProviderLimitsConfig) validate() error {
	if p == nil {
		return nil
	}
	for _, name := range p.Providers {
		if !IsSupportedProvider(normalizeProvider(name)) {
			return fmt.Errorf("provider_limits.providers: unknown provider %q, expected %s, %s or %s", name, ProviderClaude, ProviderCodex, ProviderAntigravity)
		}
	}
	if m := p.PollMinutes; m != nil && (*m < minLimitPollMinutes || *m > maxLimitPollMinutes) {
		return fmt.Errorf("provider_limits.poll_minutes must be between %d and %d, got %d", minLimitPollMinutes, maxLimitPollMinutes, *m)
	}
	return nil
}

func (c *Config) RoleProviders() []string {
	providers := []string{c.Coder.ResolvedCoder().Provider}
	if c.Reviewer.Enabled() {
		providers = append(providers, c.Reviewer.ResolvedReviewer().Provider)
	}
	slices.Sort(providers)
	return slices.Compact(providers)
}

func (c *Config) LimitProviders() []string {
	if c.ProviderLimits == nil || c.ProviderLimits.Providers == nil {
		return slices.DeleteFunc(c.RoleProviders(), func(provider string) bool { return provider == ProviderAntigravity })
	}
	providers := make([]string, 0, len(c.ProviderLimits.Providers))
	for _, name := range c.ProviderLimits.Providers {
		providers = append(providers, normalizeProvider(name))
	}
	slices.Sort(providers)
	return slices.Compact(providers)
}

func (c *Config) LimitPollInterval() time.Duration {
	if c.ProviderLimits == nil || c.ProviderLimits.PollMinutes == nil {
		return DefaultLimitPollMinutes * time.Minute
	}
	return time.Duration(*c.ProviderLimits.PollMinutes) * time.Minute
}

func (c *Config) ProviderBinary(provider string) string {
	if coder := c.Coder.ResolvedCoder(); coder.Provider == provider {
		return coder.Binary
	}
	if c.Reviewer.Enabled() {
		if reviewer := c.Reviewer.ResolvedReviewer(); reviewer.Provider == provider {
			return reviewer.Binary
		}
	}
	return AgentConfig{Provider: provider}.EffectiveBinary()
}
