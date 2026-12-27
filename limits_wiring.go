package main

import (
	"context"
	"path/filepath"

	"dumb-factory/internal/config"
	"dumb-factory/internal/limits"
	"dumb-factory/internal/runner"
)

func (t *telemetry) collectLimits(ctx context.Context, cfg *config.Config, repoRoot string, clock runner.Clock) (stop func()) {
	if t == nil {
		return func() {}
	}
	return limits.Start(ctx, limits.Options{
		Programs: limitPrograms(cfg, repoRoot),
		Interval: cfg.LimitPollInterval(),
		Writer:   t.w,
		Logger:   t.logger,
		Clock:    clock,
	})
}

func limitPrograms(cfg *config.Config, repoRoot string) map[string]limits.Program {
	programs := map[string]limits.Program{}
	for _, provider := range cfg.LimitProviders() {
		binary := cfg.ProviderBinary(provider)
		if filepath.Base(binary) != binary && !filepath.IsAbs(binary) {
			binary = filepath.Join(repoRoot, binary)
		}
		programs[provider] = limits.Program{Binary: binary}
	}
	return programs
}
