package factory

import (
	"context"
	"math"
	"testing"

	"dumb-factory/internal/github"
)

func TestPoolSlotBounds(t *testing.T) {
	for _, slots := range []int{65, math.MaxInt} {
		for _, once := range []bool{true, false} {
			p := &Pool{Slots: slots, Once: once, Logger: discardLogger()}
			p.FetchClaims = func(context.Context) ([]github.OpenPRClaim, error) {
				t.Fatal("invalid slot count reached discovery")
				return nil, nil
			}
			if res := p.Run(context.Background()); !res.Failed || res.Report != nil {
				t.Fatalf("slots %d, once %v: got %+v, want failure without a batch report", slots, once, res)
			}
		}
	}
}

func TestPoolSlotLimitsDuringDiscovery(t *testing.T) {
	for _, slots := range []int{-1, 0, 64} {
		p := newTestPool(&fakeGitHub{}, slots, true, nil)
		got := 0
		p.FetchIssues = func(_ context.Context, _ map[int]bool, limit int) ([]github.Issue, error) {
			got = limit
			return nil, nil
		}
		if res := p.Run(context.Background()); res.Failed || got != max(1, slots) {
			t.Fatalf("slots %d: discovery limit = %d, result = %+v", slots, got, res)
		}
	}
}
