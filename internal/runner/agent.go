package runner

import (
	"log/slog"

	"dumb-factory/internal/config"
)

// SubprocessOptions configures logging for one agent invocation.
type SubprocessOptions struct {
	LogDir         string
	RunLabel       string
	Logger         *slog.Logger
	SuppressStderr bool
}

// NewSubprocessCoder builds a write-capable subprocess with the configured settings.
func NewSubprocessCoder(agent config.AgentConfig, opts SubprocessOptions) *SubprocessCoder {
	agent = agent.ResolvedCoder()
	return &SubprocessCoder{
		Provider:       agent.Provider,
		Binary:         agent.Binary,
		Model:          agent.Model,
		Effort:         agent.Effort,
		LogDir:         opts.LogDir,
		RunLabel:       opts.RunLabel,
		Logger:         opts.Logger,
		SuppressStderr: opts.SuppressStderr,
	}
}

// NewSubprocessReviewer builds a read-only subprocess with the configured settings.
func NewSubprocessReviewer(agent config.AgentConfig, opts SubprocessOptions) *SubprocessReviewer {
	settings := agent.ResolvedReviewer()
	return &SubprocessReviewer{
		// Keep unknown inferred names implicit so the adapter can reject
		// them without applying explicit-provider normalization.
		Provider:       agent.EffectiveProvider(),
		Binary:         settings.Binary,
		Model:          settings.Model,
		Effort:         settings.Effort,
		LogDir:         opts.LogDir,
		RunLabel:       opts.RunLabel,
		Logger:         opts.Logger,
		SuppressStderr: opts.SuppressStderr,
	}
}
