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

const headlessTransport = "headless"

func settingsChanged(err error) bool {
	return errors.Is(err, errReviewerChanged) || errors.Is(err, errCoderChanged)
}

func refusedBeforeCall(err error) bool {
	return settingsChanged(err) || errors.Is(err, errProviderPaused)
}

type agentSelection struct {
	agent      config.AgentConfig
	generation uint64
}

type agentTurn struct {
	agentSelection
	role    config.AgentRole
	startup config.AgentConfig
	live    *config.LiveAgents

	headless bool
}

func newReviewerTurn(startup *config.ReviewerConfig, live *config.LiveAgents) *agentTurn {
	return newAgentTurn(config.AgentReviewer, startup.ResolvedReviewer(), live)
}

func newAgentTurn(role config.AgentRole, startup config.AgentConfig, live *config.LiveAgents) *agentTurn {
	t := &agentTurn{role: role, startup: startup, live: live}
	t.agentSelection = t.current()
	return t
}

func (t *agentTurn) current() agentSelection {
	if t.live != nil {
		return t.selectionIn(t.live.Snapshot())
	}
	return agentSelection{agent: t.startup}
}

func (t *agentTurn) selectionIn(snapshot config.AgentSnapshot) agentSelection {
	role := snapshot.Coder
	if t.role == config.AgentReviewer {
		role = snapshot.Reviewer
	}
	if role.Enabled {
		return agentSelection{agent: role.Settings.AgentConfig(), generation: snapshot.Generation(t.role)}
	}
	return agentSelection{agent: t.startup}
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
	selection := t.current()
	changed := selection != t.agentSelection
	t.agentSelection = selection
	return changed
}

func (t *agentTurn) verifyLaunch() error {
	if t != nil && t.current() != t.agentSelection {
		return t.changedError()
	}
	return nil
}

func (t *agentTurn) guardStart(start func() error) error {
	if t.live == nil {
		return start()
	}
	return t.live.Hold(func(snapshot config.AgentSnapshot) error {
		if t.selectionIn(snapshot) != t.agentSelection {
			return t.changedError()
		}
		return start()
	})
}

func (t *agentTurn) watch() (agentSelection, <-chan struct{}) {
	if t == nil {
		return agentSelection{}, nil
	}
	var changes <-chan struct{}
	if t.live != nil {
		changes = t.live.Changes()
	}
	return t.current(), changes
}

func (t *agentTurn) provider(otherwise string) string {
	if t == nil {
		return otherwise
	}
	return canonicalProvider(t.agent.Provider)
}

func (t *agentTurn) withSessions(open sessionOpener) *agentTurn {
	if t != nil {
		t.headless = open == nil
	}
	return t
}

func (t *agentTurn) transport(agent config.AgentConfig) string {
	if t.headless {
		return headlessTransport
	}
	return agent.EffectiveTransport()
}

func (t *agentTurn) usesACP() bool {
	return t != nil && t.transport(t.agent) == "acp"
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

func (g *providerGate) headlessCoderTurn(ctx context.Context) *agentTurn {
	return g.coderTurn(ctx).withSessions(nil)
}
