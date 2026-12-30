package runner

import (
	"log/slog"

	"dumb-factory/internal/config"
)

type SubprocessOptions struct {
	LogDir         string
	RunLabel       string
	Logger         *slog.Logger
	SuppressStderr bool
	CheckPrograms  []string
}

func NewSubprocessCoder(agent config.AgentConfig, opts SubprocessOptions) *SubprocessCoder {
	agent = agent.ResolvedCoder()
	return &SubprocessCoder{
		Provider:       agent.Provider,
		Binary:         agent.Binary,
		CheckPrograms:  opts.CheckPrograms,
		Model:          agent.Model,
		Effort:         agent.Effort,
		LogDir:         opts.LogDir,
		RunLabel:       opts.RunLabel,
		Logger:         opts.Logger,
		SuppressStderr: opts.SuppressStderr,
	}
}

func NewSubprocessReviewer(agent config.AgentConfig, opts SubprocessOptions) *SubprocessReviewer {
	settings := agent.ResolvedReviewer()
	return &SubprocessReviewer{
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
