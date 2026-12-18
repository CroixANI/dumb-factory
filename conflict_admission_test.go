package main

import (
	"context"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func idleSnapshot(pr github.PullRequest, mergeable string) runner.PRSnapshot {
	return runner.PRSnapshot{
		URL: pr.URL, URLVerified: true, Number: pr.Number, State: "OPEN", DraftKnown: true,
		IsDraft: pr.Draft, SameRepo: true, BaseRefName: pr.BaseRef, HeadRefName: pr.HeadRef,
		HeadSHA: pr.HeadSHA, Mergeable: mergeable, Labels: pr.Labels, LabelsComplete: true,
		MilestoneNumber: pr.MilestoneNumber,
	}
}

func assertIdleRepairDeferred(t *testing.T, pr github.PullRequest, sleeps int, snapshots ...runner.PRSnapshot) {
	t.Helper()
	reads, waits := 0, 0
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: func(_ context.Context, repo, url string) (runner.PRSnapshot, error) {
			if reads >= len(snapshots) || repo != "o/r" || url != pr.URL {
				t.Fatalf("unexpected snapshot read %d for %s %s", reads+1, repo, url)
			}
			s := snapshots[reads]
			reads++
			return s, nil
		},
		sleep: func(context.Context, time.Duration) error {
			waits++
			return nil
		},
		repair: func(context.Context, runner.PRSnapshot) (conflictAction, error) {
			t.Fatal("repair invoked for an ineligible PR")
			return conflictAction{}, nil
		},
		report: func(context.Context, string, escalationReason) {
			t.Fatal("ineligible PR was escalated")
		},
	}
	if res := c.onIdle(context.Background()); res.changed || res.failed {
		t.Errorf("idle result = %+v, want deferral", res)
	}
	if reads != len(snapshots) || waits != sleeps {
		t.Errorf("reads = %d, sleeps = %d, want %d reads and %d sleeps", reads, waits, len(snapshots), sleeps)
	}
	if len(c.attempted) != 0 || c.registry.watched(pr.URL) {
		t.Errorf("attempted = %v, watched = %v", c.attempted, c.registry.watched(pr.URL))
	}
}

func TestConflictReconcilerRejectsIncompleteListings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*github.PullRequest)
	}{
		{"missing draft status", func(p *github.PullRequest) { p.DraftKnown = false }},
		{"missing URL", func(p *github.PullRequest) { p.URL = "" }},
		{"wrong URL repository", func(p *github.PullRequest) { p.URL = "https://github.com/x/r/pull/9" }},
		{"URL and number disagree", func(p *github.PullRequest) { p.Number = 10 }},
		{"missing head", func(p *github.PullRequest) { p.HeadSHA = "" }},
		{"abbreviated head", func(p *github.PullRequest) { p.HeadSHA = "abcdef0" }},
		{"missing head repository", func(p *github.PullRequest) { p.HeadRepo = "" }},
		{"missing labels", func(p *github.PullRequest) { p.Labels = nil }},
		{"unnamed label", func(p *github.PullRequest) { p.Labels = append(p.Labels, "") }},
		{"missing provider", func(p *github.PullRequest) { p.Labels = []string{"agent:"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := trackedPR(9, publishedSHA(0))
			tc.change(&pr)
			assertIdleRepairDeferred(t, pr, 0)
		})
	}
}

func TestConflictReconcilerRevalidatesOwnershipAfterEachRead(t *testing.T) {
	pr := trackedPR(9, publishedSHA(0), "bug")
	for _, tc := range []struct {
		name   string
		change func(*runner.PRSnapshot)
	}{
		{"head changed", func(s *runner.PRSnapshot) { s.HeadSHA = publishedSHA(1) }},
		{"head missing", func(s *runner.PRSnapshot) { s.HeadSHA = "" }},
		{"branch changed", func(s *runner.PRSnapshot) { s.HeadRefName = "fix/issue-9-other" }},
		{"number changed", func(s *runner.PRSnapshot) { s.Number++ }},
		{"URL changed", func(s *runner.PRSnapshot) { s.URL = "https://github.com/o/r/pull/10" }},
		{"URL unverified", func(s *runner.PRSnapshot) { s.URLVerified = false }},
		{"fork or deleted repository", func(s *runner.PRSnapshot) { s.SameRepo = false }},
		{"base changed", func(s *runner.PRSnapshot) { s.BaseRefName = "develop" }},
		{"Draft", func(s *runner.PRSnapshot) { s.IsDraft = true }},
		{"Draft status missing", func(s *runner.PRSnapshot) { s.DraftKnown = false }},
		{"state missing", func(s *runner.PRSnapshot) { s.State = "" }},
		{"closed", func(s *runner.PRSnapshot) { s.State = "CLOSED" }},
		{"merged", func(s *runner.PRSnapshot) { s.Merged = true }},
		{"attribution removed", func(s *runner.PRSnapshot) { s.Labels = []string{"bug"} }},
		{"attribution replaced", func(s *runner.PRSnapshot) { s.Labels = []string{"agent:claude", "bug"} }},
		{"label set changed", func(s *runner.PRSnapshot) { s.Labels = []string{"agent:codex", "other"} }},
		{"human hold", func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, "Needs-Human-Review") }},
		{"operational stop", func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, automationStoppedLabel) }},
		{"labels absent", func(s *runner.PRSnapshot) { s.Labels = nil }},
		{"labels incomplete", func(s *runner.PRSnapshot) { s.LabelsComplete = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("before repair", func(t *testing.T) {
				current := idleSnapshot(pr, "CONFLICTING")
				tc.change(&current)
				assertIdleRepairDeferred(t, pr, 0, current)
			})
			t.Run("during mergeability backoff", func(t *testing.T) {
				initial := idleSnapshot(pr, "UNKNOWN")
				current := idleSnapshot(pr, "UNKNOWN")
				tc.change(&current)
				assertIdleRepairDeferred(t, pr, 1, initial, current)
				current.Mergeable = "CONFLICTING"
				assertIdleRepairDeferred(t, pr, 1, initial, current)
			})
		})
	}
}

func TestConflictReconcilerValidatesArchiveMilestone(t *testing.T) {
	pr := trackedPR(9, publishedSHA(0), "archive")
	pr.HeadRef = github.ArchiveBranchName(5)
	pr.MilestoneNumber = 5

	for _, n := range []int{0, 6} {
		listed := pr
		listed.MilestoneNumber = n
		assertIdleRepairDeferred(t, listed, 0)
		current := idleSnapshot(pr, "CONFLICTING")
		current.MilestoneNumber = n
		assertIdleRepairDeferred(t, pr, 0, current)
	}
	malformed := pr
	malformed.HeadRef += "-extra"
	assertIdleRepairDeferred(t, malformed, 0)

	current := idleSnapshot(pr, "CONFLICTING")
	current.URL = "https://github.com/O/R/pull/9"
	current.Labels = []string{"Archive", "Agent:Codex"}
	repairs := 0
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) { return current, nil },
		repair: func(context.Context, runner.PRSnapshot) (conflictAction, error) {
			repairs++
			return conflictAction{head: publishedSHA(1)}, nil
		},
	}
	if res := c.onIdle(context.Background()); !res.changed || res.failed || repairs != 1 {
		t.Errorf("valid archive PR: result = %+v, repairs = %d", res, repairs)
	}
}
