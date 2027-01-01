package delivery

import (
	"context"
	"errors"

	"dumb-factory/internal/config"
	"dumb-factory/internal/launch"
)

var (
	errReviewerChanged = errors.New("reviewer settings changed before launch")
	errCoderChanged    = errors.New("coder settings changed before launch")
)

func settingsChanged(err error) bool {
	return errors.Is(err, errReviewerChanged) || errors.Is(err, errCoderChanged)
}

type agentTurn struct {
	role    config.AgentRole
	startup config.AgentConfig
	live    *config.LiveAgents
	agent   config.AgentConfig
}

func newReviewerTurn(startup *config.ReviewerConfig, live *config.LiveAgents) *agentTurn {
	return newAgentTurn(config.AgentReviewer, startup.ResolvedReviewer(), live)
}

func newAgentTurn(role config.AgentRole, startup config.AgentConfig, live *config.LiveAgents) *agentTurn {
	t := &agentTurn{role: role, startup: startup, live: live}
	t.agent = t.current()
	return t
}

func (t *agentTurn) current() config.AgentConfig {
	if t.live != nil {
		return t.settingsIn(t.live.Snapshot())
	}
	return t.startup
}

func (t *agentTurn) settingsIn(snapshot config.AgentSnapshot) config.AgentConfig {
	role := snapshot.Coder
	if t.role == config.AgentReviewer {
		role = snapshot.Reviewer
	}
	if role.Enabled {
		return role.Settings.AgentConfig()
	}
	return t.startup
}

func (t *agentTurn) changedError() error {
	if t.role == config.AgentReviewer {
		return errReviewerChanged
	}
	return errCoderChanged
}

func (t *agentTurn) refresh() bool {
	if t == nil {
		return false
	}
	agent := t.current()
	changed := agent != t.agent
	t.agent = agent
	return changed
}

func (t *agentTurn) verifyLaunch() error {
	if t != nil && t.current() != t.agent {
		return t.changedError()
	}
	return nil
}

func (t *agentTurn) guardStart(start func() error) error {
	if t.live == nil {
		return start()
	}
	return t.live.Hold(func(snapshot config.AgentSnapshot) error {
		if t.settingsIn(snapshot) != t.agent {
			return t.changedError()
		}
		return start()
	})
}

func (t *agentTurn) leftProvider(provider string) (bool, <-chan struct{}) {
	if t == nil || t.live == nil {
		return false, nil
	}
	changes := t.live.Changes()
	return canonicalProvider(t.current().Provider) != provider, changes
}

func (t *agentTurn) provider(otherwise string) string {
	if t == nil {
		return otherwise
	}
	return canonicalProvider(t.agent.Provider)
}

func (t *agentTurn) usesACP() bool {
	return t != nil && t.agent.EffectiveTransport() == "acp"
}

type agentTurnKey struct{}

func (t *agentTurn) enter(ctx context.Context) context.Context {
	if t == nil {
		return ctx
	}
	return launch.Guard(context.WithValue(ctx, agentTurnKey{}, t), t.guardStart)
}

func agentTurnFrom(ctx context.Context) *agentTurn {
	t, _ := ctx.Value(agentTurnKey{}).(*agentTurn)
	return t
}

type pinnedCoderKey struct{}

func withPinnedCoder(ctx context.Context, coder *config.AgentConfig) context.Context {
	if coder == nil {
		return ctx
	}
	return context.WithValue(ctx, pinnedCoderKey{}, coder)
}

func pinnedCoder(ctx context.Context) *config.AgentConfig {
	coder, _ := ctx.Value(pinnedCoderKey{}).(*config.AgentConfig)
	return coder
}

func newCoderTurn(ctx context.Context, live *config.LiveAgents) *agentTurn {
	if live == nil {
		return nil
	}
	if pinned := pinnedCoder(ctx); pinned != nil {
		return newAgentTurn(config.AgentCoder, *pinned, nil)
	}
	return newAgentTurn(config.AgentCoder, config.AgentConfig{}, live)
}

func (g *providerGate) coderTurn(ctx context.Context) *agentTurn {
	if g == nil || g.once {
		return nil
	}
	return newCoderTurn(ctx, g.agents)
}
