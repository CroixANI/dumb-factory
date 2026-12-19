package github

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// ownerGH is a fake gh runner serving one owner's data only. Any request for
// another owner means a client leaked into this one.
type ownerGH struct {
	owner string
	id    int

	mu    sync.Mutex
	calls [][]string
}

func (g *ownerGH) run(_ context.Context, args ...string) (string, error) {
	g.mu.Lock()
	g.calls = append(g.calls, append([]string(nil), args...))
	g.mu.Unlock()

	joined := strings.Join(args, " ")
	if !strings.Contains(joined, g.owner+"/") && !strings.Contains(joined, "owner="+g.owner) {
		return "", fmt.Errorf("gh %s: request for another owner than %s", joined, g.owner)
	}
	switch {
	case args[0] == "api" && strings.HasPrefix(args[1], "repos/"+g.owner+"/r/issues?"):
		return fmt.Sprintf(`[{"number": %d, "title": "issue of %s", "state": "open"}]`, g.id, g.owner), nil
	case args[0] == "api" && strings.HasPrefix(args[1], "repos/"+g.owner+"/r/milestones/"):
		return fmt.Sprintf(`{"number": 3, "title": "release/%s", "state": "open"}`, g.owner), nil
	case args[0] == "issue" && args[1] == "view":
		return fmt.Sprintf(`{"number": 7, "title": "issue of %s", "state": "OPEN"}`, g.owner), nil
	}
	return "", fmt.Errorf("unexpected gh call: %s", joined)
}

// TestClientsAreIndependentUnderConcurrency checks that Clients built with
// different fake runners never see each other's commands or results while
// they run concurrently.
func TestClientsAreIndependentUnderConcurrency(t *testing.T) {
	const clients, rounds = 8, 20
	fakes := make([]*ownerGH, clients)
	var wg sync.WaitGroup
	errs := make(chan error, clients*rounds*3)
	for i := range fakes {
		fakes[i] = &ownerGH{owner: fmt.Sprintf("owner%d", i), id: 100 + i}
		wg.Add(1)
		go func(g *ownerGH) {
			defer wg.Done()
			c := NewClient(g.run)
			ctx := context.Background()
			for r := 0; r < rounds; r++ {
				issues, err := c.OpenIssues(ctx, g.owner, "r")
				if err != nil || len(issues) != 1 || issues[0].Number != g.id || issues[0].Title != "issue of "+g.owner {
					errs <- fmt.Errorf("%s: OpenIssues = %+v, %w", g.owner, issues, err)
				}
				ms, err := c.GetMilestone(ctx, g.owner, "r", 3)
				if err != nil || ms.Title != "release/"+g.owner {
					errs <- fmt.Errorf("%s: GetMilestone = %+v, %w", g.owner, ms, err)
				}
				iss, err := c.GetIssue(ctx, g.owner, "r", 7)
				if err != nil || iss.Title != "issue of "+g.owner {
					errs <- fmt.Errorf("%s: GetIssue = %+v, %w", g.owner, iss, err)
				}
			}
		}(fakes[i])
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for _, g := range fakes {
		if got, want := len(g.calls), rounds*3; got != want {
			t.Errorf("%s: %d gh calls, want %d", g.owner, got, want)
		}
	}
}

// TestClientsFailIndependently checks that a failing fake runner affects only
// its own Client.
func TestClientsFailIndependently(t *testing.T) {
	good := &ownerGH{owner: "good", id: 1}
	bad := &ownerGH{owner: "bad", id: 2}
	goodClient := NewClient(good.run)
	badClient := NewClient(bad.run)

	var wg sync.WaitGroup
	var goodErr, badErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, goodErr = goodClient.OpenIssues(context.Background(), "good", "r")
	}()
	go func() {
		defer wg.Done()
		// bad's fake serves only the owner "bad".
		_, badErr = badClient.OpenIssues(context.Background(), "good", "r")
	}()
	wg.Wait()
	if goodErr != nil {
		t.Errorf("good client: %v", goodErr)
	}
	if badErr == nil {
		t.Error("bad client: expected error for a foreign owner")
	}
	if len(good.calls) != 1 || len(bad.calls) != 1 {
		t.Errorf("calls: good %d, bad %d; want 1 each", len(good.calls), len(bad.calls))
	}
}
