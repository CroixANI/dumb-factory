package delivery

import (
	"context"
	"log/slog"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

const (
	RoleImplementation = roleImplementation
	RoleFix            = roleFix
	RoleArchive        = roleArchive
)

var ErrProviderPaused = errProviderPaused

type ProviderGate = providerGate

func NewProviderGate(pauses *runner.PauseCoordinator, clock runner.Clock, once bool, coderProvider string, logger *slog.Logger) *ProviderGate {
	return newProviderGate(pauses, clock, once, coderProvider, logger)
}

func NewConfiguredProviderGate(coder config.AgentConfig, once bool, logger *slog.Logger) *ProviderGate {
	return newConfiguredProviderGate(coder, once, logger, nil)
}

func (g *ProviderGate) Invoke(ctx context.Context, provider, role string, call func(context.Context) error) error {
	return g.invoke(ctx, provider, role, call)
}

func (g *ProviderGate) Follow(agents *config.LiveAgents) { g.follow(agents) }

func (g *ProviderGate) UsePauses(pauses *runner.PauseCoordinator) { g.pauses = pauses }

func (d *Delivery) Gate() *ProviderGate { return d.gate }

func (g *ProviderGate) Pauses() *runner.PauseCoordinator { return g.pauses }

func RunGatedCoder(ctx context.Context, gate *ProviderGate, inner runner.Coder, provider, role, prompt, dir string) (*runner.CoderResult, error) {
	return gatedCoder{gate: gate, inner: inner, provider: provider, role: role}.Run(ctx, prompt, dir)
}

func Implement(ctx context.Context, gate *ProviderGate, logger *slog.Logger, issue *github.Issue, prompt, dir string, coder runner.Coder, provider string) (*runner.CoderResult, error) {
	w := &issueWorker{gate: gate}
	return w.implement(ctx, logger, issue, prompt, dir, coder, provider, fakeImplementationSnapshot)
}
