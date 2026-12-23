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

func TestArchiveLaunchScope(t *testing.T) {
	for _, once := range []bool{false, true} {
		g := newConfiguredProviderGate(config.AgentConfig{}, once, nil, nil)
		ms := github.MilestoneInfo{Number: 7, Title: "release/0.0.8", Description: "scope", State: "open", ClosedIssues: 9}
		denied := errors.New("denied")
		calls, checks := 0, 0
		g.authorize = func(_ context.Context, issue github.Issue) error {
			if issue.Number == 99 {
				return nil
			}
			return denied
		}
		call := func(context.Context) error { calls++; return nil }
		ctx := context.WithValue(context.Background(), launchArchiveKey{}, ms)
		unrelated := context.WithValue(ctx, launchIssueKey{}, github.Issue{Number: 99})
		if g.invoke(unrelated, "codex", roleArchive, call) == nil {
			t.Fatal("disabled archive inherited issue approval")
		}
		g.authorizeArchive = func(_ context.Context, got github.MilestoneInfo) error {
			checks++
			if got != ms || checks > 1 {
				return denied
			}
			return nil
		}
		if g.invoke(context.Background(), "codex", roleArchive, call) == nil {
			t.Fatal("missing milestone accepted")
		}
		if err := g.invoke(ctx, "codex", roleArchive, call); err != nil {
			t.Fatal(err)
		}
		for _, role := range []string{roleArchive, roleConflict, roleReview, roleImplementation, roleFix} {
			if err := g.invoke(ctx, "codex", role, call); !errors.Is(err, denied) {
				t.Fatalf("role=%s err=%v", role, err)
			}
		}
		if calls != 1 || checks != 2 {
			t.Fatalf("calls=%d checks=%d", calls, checks)
		}
	}
}
