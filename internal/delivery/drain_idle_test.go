package delivery

import (
	"context"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
)

func TestIdleConflictRepairStopsOnFirstSignal(t *testing.T) {
	c := shutdown.New(context.Background())
	defer c.Force()
	listed, read := 0, 0
	first, second := trackedPR(1, publishedSHA(0)), trackedPR(2, publishedSHA(1))
	r := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
		listOpen: func(context.Context) ([]github.PullRequest, error) {
			listed++
			return []github.PullRequest{first, second}, nil
		},
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
			read++
			c.Stop()
			return github.PRSnapshot{}, nil
		},
		repair: func(context.Context, github.PRSnapshot, *prRepairState) (conflictAction, error) {
			t.Fatal("repair started after the first signal")
			return conflictAction{}, nil
		},
	}
	if res := r.onIdle(c.Execution()); res.Changed || res.Failed {
		t.Fatalf("idle result = %+v, want no change and no failure", res)
	}
	if listed != 1 || read != 1 {
		t.Fatalf("listed %d times and read %d PRs, want the second PR skipped", listed, read)
	}
	if res := r.onIdle(c.Execution()); res.Changed || res.Failed || listed != 1 {
		t.Fatalf("idle after the first signal = %+v with %d listings, want no new listing", res, listed)
	}
}
