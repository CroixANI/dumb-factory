package delivery

import (
	"context"
	"errors"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
)

func TestApprovalRecheckedBeforeHarness(t *testing.T) {
	for _, once := range []bool{false, true} {
		g := newConfiguredProviderGate(config.AgentConfig{}, once, nil, nil)
		denied := errors.New("revoked")
		checks, calls := 0, 0
		g.authorize = func(_ context.Context, issue github.Issue) error {
			checks++
			if issue.Number != 7 || checks > 1 {
				return denied
			}
			return nil
		}
		ctx := context.WithValue(context.Background(), launchIssueKey{}, github.Issue{Number: 7})
		for n, role := range []string{roleImplementation, roleReview, roleFix, roleConflict} {
			err := g.invoke(ctx, "claude", role, func(context.Context) error { calls++; return nil })
			if (n == 0 && err != nil) || (n > 0 && !errors.Is(err, denied)) || calls != 1 {
				t.Fatalf("once=%t role=%s calls=%d err=%v", once, role, calls, err)
			}
		}
	}
}
