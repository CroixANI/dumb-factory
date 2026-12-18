package delivery

import (
	"context"
	"log/slog"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// Bridges for the external integration tests in package delivery_test. They
// exist only in test builds, so the production API stays narrow.

// Harness roles reported to the pause coordinator.
const (
	RoleImplementation = roleImplementation
	RoleFix            = roleFix
	RoleArchive        = roleArchive
)

// ErrProviderPaused is the error of a harness call skipped by the gate.
var ErrProviderPaused = errProviderPaused

// ProviderGate is the quota gate shared by all delivery scenarios.
type ProviderGate = providerGate

// NewProviderGate returns a gate over an injected pause coordinator and clock.
func NewProviderGate(pauses *runner.PauseCoordinator, clock runner.Clock, once bool, coderProvider string, logger *slog.Logger) *ProviderGate {
	return newProviderGate(pauses, clock, once, coderProvider, logger)
}

// NewConfiguredProviderGate binds a gate to the configured coder.
func NewConfiguredProviderGate(coder config.AgentConfig, once bool, logger *slog.Logger) *ProviderGate {
	return newConfiguredProviderGate(coder, once, logger, nil)
}

// Invoke runs call under the gate without ever waiting.
func (g *ProviderGate) Invoke(ctx context.Context, provider, role string, call func(context.Context) error) error {
	return g.invoke(ctx, provider, role, call)
}

// Pauses returns the pause coordinator of a continuous-mode gate.
func (g *ProviderGate) Pauses() *runner.PauseCoordinator { return g.pauses }

// RunGatedCoder runs inner under the gate for role.
func RunGatedCoder(ctx context.Context, gate *ProviderGate, inner runner.Coder, provider, role, prompt, dir string) (*runner.CoderResult, error) {
	return gatedCoder{gate: gate, inner: inner, provider: provider, role: role}.Run(ctx, prompt, dir)
}

// Implement runs the implementation coder of an issue worker that has only a
// gate.
func Implement(ctx context.Context, gate *ProviderGate, logger *slog.Logger, issue *github.Issue, prompt, dir string, coder runner.Coder, provider string) (*runner.CoderResult, error) {
	w := &issueWorker{gate: gate}
	return w.implement(ctx, logger, issue, prompt, dir, coder, provider)
}
