package delivery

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
		repair: func(context.Context, runner.PRSnapshot, *prRepairState) (conflictAction, error) {
			t.Fatal("repair invoked for an ineligible PR")
			return conflictAction{}, nil
		},
		report: func(context.Context, runner.PRSnapshot, escalationReason, bool) bool {
			t.Fatal("ineligible PR was escalated")
			return true
		},
	}
	if res := c.onIdle(context.Background()); res.Changed || res.Failed {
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
		{"head missing", func(s *runner.PRSnapshot) { s.HeadSHA = "" }},
		{"head abbreviated", func(s *runner.PRSnapshot) { s.HeadSHA = "abcdef0" }},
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
		{"human hold on changed head", func(s *runner.PRSnapshot) {
			s.Labels = append(s.Labels, "Needs-Human-Review")
			s.HeadSHA = publishedSHA(1)
		}},
		{"operational stop", func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, automationStoppedLabel) }},
		{"labels absent", func(s *runner.PRSnapshot) { s.Labels = nil }},
		{"labels incomplete on changed head", func(s *runner.PRSnapshot) {
			s.LabelsComplete = false
			s.HeadSHA = publishedSHA(1)
		}},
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
		repair: func(context.Context, runner.PRSnapshot, *prRepairState) (conflictAction, error) {
			repairs++
			return conflictAction{head: publishedSHA(1)}, nil
		},
	}
	if res := c.onIdle(context.Background()); !res.Changed || res.Failed || repairs != 1 {
		t.Errorf("valid archive PR: result = %+v, repairs = %d", res, repairs)
	}
}

func TestConflictReconcilerRemembersExternalHeadAcrossPasses(t *testing.T) {
	for _, tc := range []struct {
		name, mergeable string
		rollback        bool
	}{
		{name: "conflicting", mergeable: "CONFLICTING"},
		{name: "unknown", mergeable: "UNKNOWN"},
		{name: "confirmed rollback", mergeable: "UNKNOWN", rollback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mergeable := tc.mergeable
			pr := trackedPR(9, publishedSHA(0))
			current := idleSnapshot(pr, mergeable)
			current.HeadSHA = publishedSHA(1)
			branchHead := current.HeadSHA
			var reports []escalationReason
			reads, waits, refReads := 0, 0, 0
			c := &conflictReconciler{
				repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
				listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
				snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) {
					reads++
					if reads == 1 && mergeable == "UNKNOWN" {
						return idleSnapshot(pr, "UNKNOWN"), nil
					}
					return current, nil
				},
				branchHead: func(_ context.Context, repo, branch string) (string, error) {
					if repo != "o/r" || branch != pr.HeadRef {
						t.Fatalf("unexpected branch lookup for %s %s", repo, branch)
					}
					refReads++
					return branchHead, nil
				},
				sleep: func(context.Context, time.Duration) error {
					waits++
					return nil
				},
				repair: func(context.Context, runner.PRSnapshot, *prRepairState) (conflictAction, error) {
					t.Fatal("repair invoked on an externally changed head")
					return conflictAction{}, nil
				},
				report: func(_ context.Context, _ runner.PRSnapshot, reason escalationReason, _ bool) bool {
					reports = append(reports, reason)
					return true
				},
			}
			wantReports, wantReads, wantWaits := 1, 1, 0
			if mergeable == "UNKNOWN" {
				wantReports, wantReads, wantWaits = 0, 2, 1
			}
			if res := c.onIdle(context.Background()); res.Changed || res.Failed != (wantReports == 1) ||
				len(reports) != wantReports || reads != wantReads || waits != wantWaits {
				t.Fatalf("first pass = %+v, reports = %v, reads = %d, waits = %d", res, reports, reads, waits)
			}

			wantRefReads := 0
			if mergeable == "UNKNOWN" {
				external := current
				current = idleSnapshot(pr, "CONFLICTING")
				if res := c.onIdle(context.Background()); res.Changed || res.Failed || len(reports) != 0 {
					t.Fatalf("stale factory head = %+v, reports = %v", res, reports)
				}
				wantRefReads++
				if tc.rollback {
					branchHead = pr.HeadSHA
					wantRefReads++
				} else {
					current = external
				}
			}

			// The listing and live snapshot now agree with the branch ref.
			pr.HeadSHA = current.HeadSHA
			current.Mergeable = "CONFLICTING"
			if res := c.onIdle(context.Background()); res.Changed || res.Failed != (wantReports == 0) {
				t.Fatalf("second pass = %+v, reports = %v", res, reports)
			}
			if res := c.onIdle(context.Background()); res.Changed || res.Failed ||
				len(reports) != 1 || reports[0] != conflictUnsafe || refReads != wantRefReads {
				t.Fatalf("third pass = %+v, reports = %v, ref reads = %d, want %d", res, reports, refReads, wantRefReads)
			}
		})
	}
}

func TestConflictReconcilerRemembersExternalHeadWhenLabelsChange(t *testing.T) {
	pr := trackedPR(9, publishedSHA(0))
	current := idleSnapshot(pr, "CONFLICTING")
	current.HeadSHA = publishedSHA(1)
	current.Labels = append(current.Labels, "bug")
	var reports []escalationReason
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) { return current, nil },
		repair: func(context.Context, runner.PRSnapshot, *prRepairState) (conflictAction, error) {
			t.Fatal("repair invoked on an externally changed head")
			return conflictAction{}, nil
		},
		report: func(_ context.Context, _ runner.PRSnapshot, reason escalationReason, _ bool) bool {
			reports = append(reports, reason)
			return true
		},
	}

	if res := c.onIdle(context.Background()); res.Changed || res.Failed || len(reports) != 0 {
		t.Fatalf("mismatched labels: result = %+v, reports = %v", res, reports)
	}

	// Once the listing catches up on both fields, the recorded external
	// head still blocks the repair and can be reported.
	pr.HeadSHA, pr.Labels = current.HeadSHA, current.Labels
	if res := c.onIdle(context.Background()); res.Changed || !res.Failed ||
		len(reports) != 1 || reports[0] != conflictUnsafe {
		t.Fatalf("matching new listing: result = %+v, reports = %v", res, reports)
	}
}

func TestConflictReconcilerRetainsFirstEligibleHeadBeforeConflict(t *testing.T) {
	for _, firstMergeability := range []string{"MERGEABLE", "UNKNOWN"} {
		t.Run(firstMergeability, func(t *testing.T) {
			pr := trackedPR(9, publishedSHA(0))
			mergeable := firstMergeability
			var reports []escalationReason
			c := &conflictReconciler{
				repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
				listOpen: func(context.Context) ([]github.PullRequest, error) {
					return []github.PullRequest{pr}, nil
				},
				snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) {
					return idleSnapshot(pr, mergeable), nil
				},
				sleep: func(context.Context, time.Duration) error { return nil },
				repair: func(context.Context, runner.PRSnapshot, *prRepairState) (conflictAction, error) {
					t.Fatal("repair invoked on an externally changed head")
					return conflictAction{}, nil
				},
				report: func(_ context.Context, _ runner.PRSnapshot, reason escalationReason, _ bool) bool {
					reports = append(reports, reason)
					return true
				},
			}

			if res := c.onIdle(context.Background()); res.Changed || res.Failed || len(reports) != 0 {
				t.Fatalf("first pass = %+v, reports = %v", res, reports)
			}

			// A human pushes between passes, so the listing and snapshot
			// agree on a different head the next time we read them.
			pr.HeadSHA, mergeable = publishedSHA(1), "CONFLICTING"
			if res := c.onIdle(context.Background()); res.Changed || !res.Failed ||
				len(reports) != 1 || reports[0] != conflictUnsafe {
				t.Fatalf("after external push = %+v, reports = %v", res, reports)
			}
		})
	}
}

func TestArchiveMonitorHonorsExternalHeadFromIdleReconciliation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		state       string
		canceled    bool
		want        monitorOutcome
		wantReports int
	}{
		{name: "open", want: monitorEscalated, wantReports: 1},
		{name: "merged", state: "MERGED", want: monitorMerged},
		{name: "closed", state: "CLOSED", want: monitorClosed},
		{name: "canceled", canceled: true, want: monitorCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := trackedPR(9, publishedSHA(0))
			pr.HeadRef = github.ArchiveBranchName(5)
			pr.MilestoneNumber = 5
			pushedHead := publishedSHA(1)
			external := idleSnapshot(pr, "UNKNOWN")
			external.HeadSHA = publishedSHA(2)
			registry := newPRRegistry()
			registry.acquire(pr.URL).recordPush(pr.HeadSHA, pushedHead)
			registry.release(pr.URL)
			c := &conflictReconciler{
				repo: "o/r", logger: discardLogger(), registry: registry,
				listOpen: func(context.Context) ([]github.PullRequest, error) {
					return []github.PullRequest{pr}, nil
				},
				snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) {
					return external, nil
				},
				repair: func(context.Context, runner.PRSnapshot, *prRepairState) (conflictAction, error) {
					t.Fatal("idle reconciliation invoked repair")
					return conflictAction{}, nil
				},
				report: func(context.Context, runner.PRSnapshot, escalationReason, bool) bool {
					t.Fatal("idle reconciliation escalated before mergeability was known")
					return true
				},
			}
			if res := c.onIdle(context.Background()); res.Changed || res.Failed {
				t.Fatalf("idle result = %+v, want deferral", res)
			}

			// The milestone monitor acquires the same registry entry.
			state := registry.acquire(pr.URL)
			if state == nil {
				t.Fatal("idle reconciliation did not release the archive PR")
			}
			defer registry.release(pr.URL)
			conflicting := external
			conflicting.Mergeable = "CONFLICTING"
			if tc.state != "" {
				conflicting.State = tc.state
			}
			script := &scriptedMonitor{snaps: []runner.PRSnapshot{conflicting}}
			if tc.want == monitorEscalated {
				stale := idleSnapshot(pr, "CONFLICTING")
				script.snaps = []runner.PRSnapshot{stale, conflicting}
			}
			monitor := script.monitor("")
			monitor.state, monitor.branch = state, pr.HeadRef
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.canceled {
				monitor.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) {
					cancel()
					return conflicting, nil
				}
			}
			monitor.sleep = func(context.Context, time.Duration) error {
				if script.reads >= len(script.snaps) {
					t.Fatal("monitor kept waiting after a terminal decision")
				}
				return nil
			}
			if got := monitor.run(ctx); got != tc.want || script.conflicts != 0 ||
				len(script.reports) != tc.wantReports || state.expectedHead != pushedHead || state.externalHead != external.HeadSHA ||
				(tc.want == monitorEscalated && script.reads != 2) {
				t.Fatalf("outcome = %v, reads = %d, repairs = %d, reports = %v, state = %+v",
					got, script.reads, script.conflicts, script.reports, state)
			}
			if tc.want == monitorEscalated {
				stopped := conflicting
				stopped.Labels = append(stopped.Labels, automationStoppedLabel)
				script.snaps = append(script.snaps, stopped)
				if got := monitor.run(ctx); got != monitorEscalated ||
					script.conflicts != 0 || len(script.reports) != 1 || script.reports[0] != conflictUnsafe {
					t.Fatalf("second monitor = %v, repairs = %d, reports = %v", got, script.conflicts, script.reports)
				}
				held := stopped
				held.Labels = append(held.Labels, needsHumanReviewLabel)
				closed := held
				closed.State = "CLOSED"
				script.snaps = append(script.snaps, held, closed)
				if got := monitor.run(ctx); got != monitorClosed || script.conflicts != 0 || len(script.reports) != 1 {
					t.Fatalf("monitor with human hold = %v, repairs = %d, reports = %v", got, script.conflicts, script.reports)
				}
			}
		})
	}
}

func TestArchiveMonitorDistinguishesStaleHeadsFromRollback(t *testing.T) {
	previous, expected, external := publishedSHA(0), publishedSHA(1), publishedSHA(2)
	pr := trackedPR(9, external)
	pr.HeadRef, pr.MilestoneNumber = github.ArchiveBranchName(5), 5
	unknown := idleSnapshot(pr, "UNKNOWN")
	clean := idleSnapshot(pr, "MERGEABLE")
	closed := clean
	closed.State = "CLOSED"
	stale := idleSnapshot(pr, "CONFLICTING")
	stale.HeadSHA = expected
	confirmed := clean
	confirmed.HeadSHA = expected
	held := confirmed
	held.Labels = append(held.Labels, needsHumanReviewLabel)
	unverified := confirmed
	unverified.URLVerified = false
	rollback := stale
	rollback.HeadSHA = previous
	for _, tc := range []struct {
		name        string
		snaps       []runner.PRSnapshot
		wantReports int
		want        monitorOutcome
	}{
		{"stale expected head", []runner.PRSnapshot{stale, clean, closed}, 0, monitorClosed},
		{"rollback after confirmation", []runner.PRSnapshot{confirmed, rollback}, 1, monitorEscalated},
		{"rollback after confirmation under hold", []runner.PRSnapshot{held, rollback}, 1, monitorEscalated},
		{"unverified confirmation", []runner.PRSnapshot{unverified, rollback, closed}, 0, monitorClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := &scriptedMonitor{snaps: append([]runner.PRSnapshot{unknown}, tc.snaps...)}
			monitor := script.monitor("")
			monitor.branch = pr.HeadRef
			monitor.state.recordPush(previous, expected)
			monitor.state.externalHead, monitor.state.externalHeadBranch = external, pr.HeadRef
			monitor.sleep = func(context.Context, time.Duration) error {
				if script.reads >= len(script.snaps) {
					t.Fatal("monitor kept waiting after the last snapshot")
				}
				return nil
			}
			if got := monitor.run(context.Background()); got != tc.want || script.reads != len(script.snaps) ||
				script.conflicts != 0 || len(script.reports) != tc.wantReports {
				t.Fatalf("outcome = %v, reads = %d, repairs = %d, reports = %v", got, script.reads, script.conflicts, script.reports)
			}
		})
	}
}

func TestArchiveMonitorWaitsWhenExternalHeadReportIsIneligible(t *testing.T) {
	pr := trackedPR(9, publishedSHA(1))
	pr.HeadRef = github.ArchiveBranchName(5)
	pr.MilestoneNumber = 5
	for _, tc := range []struct {
		name   string
		change func(*runner.PRSnapshot)
	}{
		{"URL unverified", func(s *runner.PRSnapshot) { s.URLVerified = false }},
		{"wrong PR", func(s *runner.PRSnapshot) { s.Number++ }},
		{"source repository changed", func(s *runner.PRSnapshot) { s.SameRepo = false }},
		{"source branch changed", func(s *runner.PRSnapshot) {
			s.HeadRefName, s.MilestoneNumber = github.ArchiveBranchName(6), 6
		}},
		{"base changed", func(s *runner.PRSnapshot) { s.BaseRefName = "release" }},
		{"head missing", func(s *runner.PRSnapshot) { s.HeadSHA = "" }},
		{"draft", func(s *runner.PRSnapshot) { s.IsDraft = true }},
		{"draft status unknown", func(s *runner.PRSnapshot) { s.DraftKnown = false }},
		{"milestone changed", func(s *runner.PRSnapshot) { s.MilestoneNumber++ }},
		{"labels incomplete", func(s *runner.PRSnapshot) { s.LabelsComplete = false }},
		{"attribution missing", func(s *runner.PRSnapshot) { s.Labels = []string{"bug"} }},
		{"hold added", func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }},
		{"stop before report", func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, automationStoppedLabel) }},
		{"mergeability unknown", func(s *runner.PRSnapshot) { s.Mergeable = "UNKNOWN" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conflicting := idleSnapshot(pr, "CONFLICTING")
			closed := conflicting
			closed.State = "CLOSED"
			tc.change(&conflicting)
			script := &scriptedMonitor{snaps: []runner.PRSnapshot{conflicting, closed}}
			monitor := script.monitor("")
			monitor.branch = pr.HeadRef
			monitor.state.externalHead, monitor.state.externalHeadBranch = pr.HeadSHA, pr.HeadRef
			if got := monitor.run(context.Background()); got != monitorClosed || script.conflicts != 0 ||
				len(script.reports) != 0 || monitor.state.externalHeadReported {
				t.Fatalf("monitor = %v, repairs = %d, reports = %v", got, script.conflicts, script.reports)
			}
		})
	}
}

func TestConflictReconcilerConfirmsPushedHeadDespiteChangedLabels(t *testing.T) {
	previous, expected := publishedSHA(0), publishedSHA(1)
	pr := trackedPR(9, previous)
	registry := newPRRegistry()
	state := registry.acquire(pr.URL)
	state.recordPush(previous, expected)
	registry.release(pr.URL)

	current := idleSnapshot(pr, "CONFLICTING")
	current.HeadSHA = expected
	current.Labels = append(current.Labels, "bug")
	var reports []escalationReason
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: registry,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) { return current, nil },
		sleep: func(context.Context, time.Duration) error {
			t.Fatal("confirmed push was treated as pending")
			return context.Canceled
		},
		repair: func(context.Context, runner.PRSnapshot, *prRepairState) (conflictAction, error) {
			t.Fatal("repair invoked on an ineligible head")
			return conflictAction{}, nil
		},
		report: func(_ context.Context, _ runner.PRSnapshot, reason escalationReason, _ bool) bool {
			reports = append(reports, reason)
			return true
		},
	}
	if res := c.onIdle(context.Background()); res.Changed || res.Failed || len(reports) != 0 {
		t.Fatalf("new head with changed labels = %+v, reports = %v", res, reports)
	}

	pr.Labels = current.Labels
	current.HeadSHA = previous
	if res := c.onIdle(context.Background()); res.Changed || !res.Failed ||
		len(reports) != 1 || reports[0] != conflictUnsafe {
		t.Fatalf("head reverted after confirmation = %+v, reports = %v", res, reports)
	}
}

func TestConflictReconcilerDistinguishesPushLagFromRevertedHead(t *testing.T) {
	previous, expected := publishedSHA(0), publishedSHA(1)
	pr := trackedPR(9, previous)
	registry := newPRRegistry()
	state := registry.acquire(pr.URL)
	state.recordPush(previous, expected)
	registry.release(pr.URL)

	freshHead := previous
	labelsChanged := false
	reads, waits, repairs := 0, 0, 0
	var reports []escalationReason
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: registry,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) {
			reads++
			s := idleSnapshot(pr, "CONFLICTING")
			s.HeadSHA = freshHead
			if labelsChanged {
				s.Labels = append(s.Labels, "bug")
			}
			return s, nil
		},
		sleep: func(context.Context, time.Duration) error {
			waits++
			return nil
		},
		repair: func(context.Context, runner.PRSnapshot, *prRepairState) (conflictAction, error) {
			repairs++
			return conflictAction{}, nil
		},
		report: func(_ context.Context, _ runner.PRSnapshot, reason escalationReason, _ bool) bool {
			reports = append(reports, reason)
			return true
		},
	}

	labelsChanged = true
	if res := c.onIdle(context.Background()); res.Changed || res.Failed || repairs != 0 || len(reports) != 0 ||
		reads != 1 || waits != 0 {
		t.Fatalf("pending head with changed labels = %+v, reads = %d, waits = %d, repairs = %d, reports = %v",
			res, reads, waits, repairs, reports)
	}
	labelsChanged, reads = false, 0

	if res := c.onIdle(context.Background()); res.Changed || res.Failed || repairs != 0 || len(reports) != 0 ||
		reads != len(previousHeadRetryDelays)+1 || waits != len(previousHeadRetryDelays) {
		t.Fatalf("pending head = %+v, reads = %d, waits = %d, repairs = %d, reports = %v", res, reads, waits, repairs, reports)
	}

	freshHead = expected
	for pass := 0; pass < 2; pass++ {
		// The listing can still lag after the snapshot confirms the push.
		if res := c.onIdle(context.Background()); res.Changed || res.Failed || repairs != 0 || len(reports) != 0 {
			t.Fatalf("listing lag = %+v, repairs = %d, reports = %v", res, repairs, reports)
		}
	}

	pr.HeadSHA = expected
	if res := c.onIdle(context.Background()); res.Changed || res.Failed || repairs != 1 || len(reports) != 0 {
		t.Fatalf("confirmed head = %+v, repairs = %d, reports = %v", res, repairs, reports)
	}

	pr.HeadSHA, freshHead = previous, previous
	if res := c.onIdle(context.Background()); res.Changed || !res.Failed || repairs != 1 ||
		len(reports) != 1 || reports[0] != conflictUnsafe || waits != len(previousHeadRetryDelays) {
		t.Errorf("reverted head = %+v, waits = %d, repairs = %d, reports = %v", res, waits, repairs, reports)
	}
}
