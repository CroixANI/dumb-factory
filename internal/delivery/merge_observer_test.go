package delivery

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/testcmd"
)

func readyObserverFixture() *readyPRObserver {
	pr := publishedPR{repo: "o/r", url: testPRURL, branch: "feat/issue-7-x"}
	return newReadyPRObserver(pr, &prRepairState{expectedHead: publishedSHA(0)}, 25*time.Second, github.NewClient(nil))
}

func failedRunStatus(read func(context.Context, string, github.PRSnapshot) (*github.FailedRunAttempt, error)) func(context.Context, string, github.PRSnapshot) (github.CIStatus, error) {
	return func(ctx context.Context, repo string, s github.PRSnapshot) (github.CIStatus, error) {
		failed, err := read(ctx, repo, s)
		if failed == nil {
			return github.CIStatus{}, err
		}
		return github.CIStatus{Conclusion: github.CIFailed, Failed: failed}, err
	}
}

func TestIssueMonitorPollFloor(t *testing.T) {
	for _, tc := range []struct {
		name                string
		minimum, poll, want time.Duration
	}{
		{"default", 0, time.Second, 10 * time.Second},
		{"shorter minimum", time.Second, time.Second, time.Second},
		{"longer poll", time.Second, 30 * time.Second, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := New(Options{Config: &config.Config{Repo: "o/r"}, Poll: tc.poll, MinPRPoll: tc.minimum})
			monitor := d.worker.newMonitor(&github.Issue{Number: 7}, taskPrompts{}, "", "", testPRURL, &conflictRepairer{}, d.logger)
			ready := d.worker.readyObserver(publishedPR{repo: "o/r", url: testPRURL}, &prRepairState{}, github.NewClient(nil), 7)
			p := PreparedResume{d: d, auth: &ResumeEvidenceAuthorizer{bound: &resumeBinding{url: testPRURL}}, state: &prRepairState{}}
			resumed := p.mergeMonitor(ResumeResult{}, d.logger, prWrites{})
			archive := d.archiveMonitor(testArchivePR(testPRURL, 2), &prRepairState{}, true)
			for name, observer := range map[string]*mergeObserver{
				"in slot": &monitor.mergeObserver,
				"ready":   &ready.mergeObserver,
				"resumed": &resumed.mergeObserver,
				"archive": &archive.mergeObserver,
			} {
				if got := observer.delay(false); got != tc.want {
					t.Errorf("%s poll = %v, want %v", name, got, tc.want)
				}
			}
		})
	}
}

func TestReadyObservationRetryTimeline(t *testing.T) {
	ready := snap("MERGEABLE", "OPEN", publishedSHA(0))
	old := snap("CONFLICTING", "OPEN", publishedSHA(1))
	unknown := snap("UNKNOWN", "OPEN", ready.HeadSHA)
	unverified := snap("", "MERGED", ready.HeadSHA)
	unverified.URLVerified = false
	transient := errors.New("incomplete GitHub response")
	m := readyObserverFixture()
	m.state.previousHead = old.HeadSHA
	start := time.Unix(0, 0)
	now := start
	for _, step := range []struct {
		at                int
		snapshot          github.PRSnapshot
		readErr, checkErr error
		check             bool
		terminal          PROutcome
	}{
		{0, old, nil, nil, false, ""},
		{1, old, nil, nil, false, ""},
		{3, old, nil, nil, false, ""},
		{7, old, nil, nil, false, ""},
		{17, unverified, transient, nil, false, ""},
		{37, unverified, nil, nil, false, ""},
		{62, unknown, nil, nil, false, ""},
		{87, ready, nil, nil, true, ""},
		{112, ready, nil, transient, true, ""},
		{122, ready, nil, transient, true, ""},
		{142, snap("", "CLOSED", old.HeadSHA), nil, nil, false, PRClosed},
	} {
		if now.Sub(start) != time.Duration(step.at)*time.Second {
			t.Fatalf("poll at %v, want %ds", now.Sub(start), step.at)
		}
		reads, checks := 0, 0
		m.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
			reads++
			return step.snapshot, step.readErr
		}
		m.ciStatus = failedRunStatus(func(context.Context, string, github.PRSnapshot) (*github.FailedRunAttempt, error) {
			checks++
			return nil, step.checkErr
		})
		got := m.observe(context.Background())
		if reads != 1 || checks > 1 || (checks == 1) != step.check || got.terminal != step.terminal || got.failed != nil || got.conflict {
			t.Fatalf("at %ds: %+v, reads=%d checks=%d", step.at, got, reads, checks)
		}
		if step.at == 7 && !errors.Is(got.err, errPreviousPRHead) || step.checkErr != nil && !errors.Is(got.err, step.checkErr) {
			t.Fatalf("at %ds: %v", step.at, got.err)
		}
		if step.at < 62 && m.state.previousHead != old.HeadSHA || step.at >= 62 && m.state.previousHead != "" || m.state.expectedHead != ready.HeadSHA {
			t.Fatalf("at %ds: heads %+v", step.at, m.state)
		}
		now = now.Add(got.after)
	}
}

func TestReadyObservationConfirmsConflictOnEligibleHead(t *testing.T) {
	conflict := snap("CONFLICTING", "OPEN", publishedSHA(0))
	for _, tc := range []struct {
		name   string
		change func(*github.PRSnapshot)
	}{
		{"new head", func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(1) }},
		{"retargeted", func(s *github.PRSnapshot) { s.BaseRefName = "release" }},
		{"fork", func(s *github.PRSnapshot) { s.SameRepo = false }},
		{"different PR", func(s *github.PRSnapshot) { s.Number++ }},
		{"held", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }},
		{"incomplete labels", func(s *github.PRSnapshot) { s.LabelsComplete = false }},
		{"draft", func(s *github.PRSnapshot) { s.IsDraft = true }},
		{"unknown mergeability", func(s *github.PRSnapshot) { s.Mergeable = "UNKNOWN" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := readyObserverFixture()
			interruption := conflict
			tc.change(&interruption)
			evidence := &github.FailedRunAttempt{RunID: 73, Attempt: 2}
			m.ciStatus = failedRunStatus(func(_ context.Context, repo string, s github.PRSnapshot) (*github.FailedRunAttempt, error) {
				if repo != "o/r" || s.Number != 9 || s.HeadSHA != conflict.HeadSHA {
					t.Fatalf("unexpected CI read for %s %+v", repo, s)
				}
				return evidence, nil
			})
			for i, current := range []github.PRSnapshot{conflict, interruption, conflict, conflict} {
				m.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return current, nil }
				got := m.observe(context.Background())
				if got.terminal != "" || got.conflict != (i == 3) || (got.failed == evidence) != (i != 1) {
					t.Fatalf("poll %d: %+v", i, got)
				}
			}
		})
	}
}

func TestReadyObservationShutdown(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		want        PROutcome
	}{
		{"before read", "", PRCanceled},
		{"during open read", "OPEN", PRCanceled},
		{"during CI read", "OPEN", PRCanceled},
		{"verified merge", "MERGED", PRMerged},
		{"verified closure", "CLOSED", PRClosed},
		{"unverified closure", "CLOSED", PRCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.name == "before read" {
				cancel()
			}
			m := readyObserverFixture()
			m.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				if ctx.Err() != nil {
					t.Fatal("started a read after cancellation")
				}
				if tc.name != "during CI read" {
					cancel()
				}
				s := snap("MERGEABLE", tc.state, m.state.expectedHead)
				s.URLVerified = tc.name != "unverified closure"
				return s, nil
			}
			m.ciStatus = failedRunStatus(func(context.Context, string, github.PRSnapshot) (*github.FailedRunAttempt, error) {
				if tc.name != "during CI read" {
					t.Fatal("unexpected CI read")
				}
				cancel()
				return &github.FailedRunAttempt{RunID: 1, Attempt: 1}, nil
			})
			got := m.observe(ctx)
			if got.terminal != tc.want || got.failed != nil || got.conflict || got.after != 0 {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestReadyObservationReadsOnlyPRAndWorkflowRuns(t *testing.T) {
	requireProcessTier(t)
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "gh"), "ready-observation-gh")
	t.Setenv("PATH", dir)
	p := &PendingReadyPR{observer: readyObserverFixture()}
	got := p.Observe(context.Background())
	if got.Err != nil || got.Terminal != "" || got.Repair.Head != publishedSHA(0) ||
		got.Repair.Conflict || got.Repair.Failed == nil || got.Repair.Failed.RunID != 7 || got.Repair.Failed.Attempt != 2 {
		t.Fatalf("observation = %+v, repair = %+v", got, got.Repair)
	}
	calls := strings.Split(strings.TrimSpace(testcmd.Read(filepath.Join(dir, "calls"))), "\n")
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "pr view 9 --repo o/r --json ") ||
		calls[1] != "api repos/o/r/actions/runs?event=pull_request&head_sha="+publishedSHA(0)+"&per_page=100" {
		t.Fatalf("gh calls = %q", calls)
	}
}

func TestPendingRepairPrefersConflictAndDropsPreviousHeadCI(t *testing.T) {
	observer := readyObserverFixture()
	head := observer.state.expectedHead
	current := snap("CONFLICTING", "OPEN", head)
	observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return current, nil }
	oldRun := &github.FailedRunAttempt{RunID: 7, Attempt: 2}
	checks := 0
	observer.ciStatus = failedRunStatus(func(_ context.Context, _ string, s github.PRSnapshot) (*github.FailedRunAttempt, error) {
		checks++
		if s.HeadSHA == head {
			return oldRun, nil
		}
		return nil, nil
	})
	p := &PendingReadyPR{observer: observer, repair: func(_ context.Context, slot int, p *PendingReadyPR, request readypr.Repair) readypr.Outcome {
		if slot != 2 || request.Head != head || !request.Conflict || request.Failed != nil {
			t.Fatalf("repair in slot %d with %+v", slot, request)
		}
		p.observer.state.recordPush(head, publishedSHA(1))
		return ""
	}}
	ctx := context.Background()
	if o := p.Observe(ctx); o.Repair.Head != "" || o.After <= 0 {
		t.Fatalf("CI admitted before conflict confirmation: %+v", o)
	}
	confirmed := p.Observe(ctx)
	if !confirmed.Repair.Conflict || confirmed.Repair.Failed != nil {
		t.Fatalf("overlapping signals = %+v", confirmed)
	}
	if outcome := p.Repair(ctx, 2, confirmed.Repair); outcome != "" {
		t.Fatalf("repair ended run: %s", outcome)
	}
	if o := p.Observe(ctx); o.Repair.Head != "" || o.After <= 0 || checks != 2 {
		t.Fatalf("previous head triggered repair: %+v, %d CI reads", o, checks)
	}
	current = snap("MERGEABLE", "OPEN", publishedSHA(1))
	if o := p.Observe(ctx); o.Repair.Head != "" || checks != 3 {
		t.Fatalf("old evidence survived push: %+v", o)
	}
}

func TestFreeSlotWatchUsesExistingSnapshots(t *testing.T) {
	ready := snap("UNKNOWN", "OPEN", publishedSHA(0))
	draft := ready
	draft.IsDraft = true
	unread := ready
	unread.DraftKnown = false
	var states []readypr.WatchState
	ctx := readypr.WithWatch(context.Background(), func(state readypr.WatchState) { states = append(states, state) })
	s := &scriptedMonitor{
		snaps: []github.PRSnapshot{unread, ready, {}, draft, snap("", "CLOSED", ready.HeadSHA)},
		errs:  []error{nil, nil, github.ErrIncomplete},
	}
	s.monitor(ready.HeadSHA).run(ctx)
	want := []readypr.WatchState{readypr.WatchUnknown, readypr.WatchUnknown, readypr.WatchReady, readypr.WatchDraft, readypr.Unwatched, readypr.Unwatched}
	if !slices.Equal(states, want) || s.reads != 5 {
		t.Fatalf("in-slot states %v, reads %d", states, s.reads)
	}
	states = nil
	s.reads = 0
	m := readyObserverFixture()
	m.snapshot = s.monitor(ready.HeadSHA).snapshot
	p := PendingReadyPR{observer: m}
	for range s.snaps[:4] {
		p.Observe(ctx)
	}
	if !slices.Equal(states, want[1:4]) || s.reads != 4 {
		t.Fatalf("released states %v, reads %d", states, s.reads)
	}
}
