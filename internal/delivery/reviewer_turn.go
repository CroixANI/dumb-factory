package delivery

import (
	"context"
	"errors"

	"dumb-factory/internal/config"
	"dumb-factory/internal/launch"
)

var errReviewerChanged = errors.New("reviewer settings changed before launch")

type reviewerTurn struct {
	startup *config.ReviewerConfig
	live    *config.LiveAgents
	agent   config.AgentConfig
}

func newReviewerTurn(startup *config.ReviewerConfig, live *config.LiveAgents) *reviewerTurn {
	t := &reviewerTurn{startup: startup, live: live}
	t.agent = t.current()
	return t
}

func (t *reviewerTurn) current() config.AgentConfig {
	if t.live != nil {
		return t.settingsIn(t.live.Snapshot())
	}
	return t.startup.ResolvedReviewer()
}

func (t *reviewerTurn) settingsIn(snapshot config.AgentSnapshot) config.AgentConfig {
	if role := snapshot.Reviewer; role.Enabled {
		return role.Settings.AgentConfig()
	}
	return t.startup.ResolvedReviewer()
}

func (t *reviewerTurn) refresh() bool {
	agent := t.current()
	changed := agent != t.agent
	t.agent = agent
	return changed
}

func (t *reviewerTurn) verifyLaunch() error {
	if t != nil && t.current() != t.agent {
		return errReviewerChanged
	}
	return nil
}

func (t *reviewerTurn) guardStart(start func() error) error {
	if t.live == nil {
		return start()
	}
	return t.live.Hold(func(snapshot config.AgentSnapshot) error {
		if t.settingsIn(snapshot) != t.agent {
			return errReviewerChanged
		}
		return start()
	})
}

func (t *reviewerTurn) leftProvider(provider string) (bool, <-chan struct{}) {
	if t == nil || t.live == nil {
		return false, nil
	}
	changes := t.live.Changes()
	return canonicalProvider(t.current().Provider) != provider, changes
}

type reviewerTurnKey struct{}

func withReviewerTurn(ctx context.Context, t *reviewerTurn) context.Context {
	return launch.Guard(context.WithValue(ctx, reviewerTurnKey{}, t), t.guardStart)
}

func reviewerTurnFrom(ctx context.Context) *reviewerTurn {
	t, _ := ctx.Value(reviewerTurnKey{}).(*reviewerTurn)
	return t
}
