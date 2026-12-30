package launch

import (
	"context"
	"errors"
	"testing"
)

func TestFailureBeforeStart(t *testing.T) {
	cause := errors.New("skill missing")
	for _, tc := range []struct {
		name  string
		steps func(context.Context)
		want  error
	}{
		{"no report", func(context.Context) {}, nil},
		{"failed before start", func(ctx context.Context) { Failed(ctx, cause) }, cause},
		{"failed after start", func(ctx context.Context) { Started(ctx); Failed(ctx, cause) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, attempt := Track(context.Background(), nil)
			tc.steps(ctx)
			if got := attempt.FailureBeforeStart(); !errors.Is(got, tc.want) {
				t.Fatalf("failure = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStartReachesEnclosingObserverOnly(t *testing.T) {
	starts := 0
	parent, outer := Track(context.Background(), func() { starts++ })
	first, _ := Track(parent, nil)
	second, sibling := Track(parent, nil)
	cause := errors.New("worktree")
	Failed(second, cause)
	Started(first)
	if starts != 1 || !errors.Is(sibling.FailureBeforeStart(), cause) || outer.FailureBeforeStart() != nil {
		t.Fatalf("starts = %d, sibling failure = %v, outer failure = %v", starts, sibling.FailureBeforeStart(), outer.FailureBeforeStart())
	}
}

func TestUntrackedContextIsIgnored(*testing.T) {
	Started(context.Background())
	Failed(context.Background(), errors.New("ignored"))
}
