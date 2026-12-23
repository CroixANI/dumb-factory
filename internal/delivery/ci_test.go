package delivery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func ciTestRepairer(e *repairEnv) *conflictRepairer {
	r := e.repairer(testPRURL)
	r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := e.snapshot(ctx, repo, url)
		s.Mergeable = "MERGEABLE"
		return s, err
	}
	return r
}

func TestCIBudgetAcrossPushesAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	e := newRepairEnv(publishedSHA(0))
	for n := 1; n <= 5; n++ {
		r := ciTestRepairer(e)
		r.newCICoder = r.newCoder
		s := snap("MERGEABLE", "OPEN", e.head)
		a, err := r.runCI(context.Background(), s, &github.CIFailure{RunID: int64(n), Attempt: 1, Evidence: "TestBroken"}, path, false, nil, nil, nil)
		if err != nil || a.stop != (n >= 4) || (n == 4) != (a.escalate == ciExhausted) {
			t.Fatalf("round %d: %+v %v", n, a, err)
		}
		if n <= 3 && a.head != publishedSHA(n) {
			t.Fatalf("head=%s", a.head)
		}
	}
	if len(e.pushes) != 3 || len(e.coderPrompts) != 3 || !strings.Contains(e.coderPrompts[0], "TestBroken") {
		t.Fatal(e.actions)
	}
	b, err := loadCI(path, testPRURL)
	if err != nil || b.Attempts != 3 || b.Handoff != ciExhausted {
		t.Fatal(b, err)
	}
}

func TestCIRerunIsBoundedAndDeduplicated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	e := newRepairEnv(publishedSHA(0))
	s := snap("MERGEABLE", "OPEN", e.head)
	calls := 0
	run := int64(7)
	attempt := 1
	client := github.NewClient(func(_ context.Context, args ...string) (string, error) {
		if strings.HasPrefix(strings.Join(args, " "), "api repos/o/r/actions/runs?") {
			return strings.NewReplacer(`"id": 7`, fmt.Sprintf(`"id": %d`, run), `"run_attempt": 2`, `"run_attempt": `+strconv.Itoa(attempt)).Replace(observedRunsJSON), nil
		}
		if strings.Join(args, " ") != fmt.Sprintf("api --method POST repos/o/r/actions/runs/%d/rerun-failed-jobs", run) {
			t.Fatalf("unexpected %q", args)
		}
		b, err := loadCI(path, testPRURL)
		if err != nil || b.Attempts != calls+1 || b.rerunReservation(run, attempt) == nil {
			t.Fatalf("rerun sent before reservation: %+v, %v", b, err)
		}
		calls++
		return "", nil
	})
	for _, id := range []github.FailedRunAttempt{{RunID: 7, Attempt: 1}, {RunID: 8, Attempt: 1}, {RunID: 7, Attempt: 1}, {RunID: 7, Attempt: 2}, {RunID: 8, Attempt: 1}, {RunID: 7, Attempt: 3}} {
		run, attempt = id.RunID, id.Attempt
		a, err := ciTestRepairer(e).runCI(context.Background(), s, &github.CIFailure{RunID: run, Attempt: attempt, Infrastructure: true}, path, false, nil, nil, client)
		if err != nil || a.stop != (attempt == 3) {
			t.Fatal(id, a, err)
		}
	}
	if calls != 3 || len(e.pushes) != 0 {
		t.Fatal(calls, e.pushes)
	}
}
func TestCIRequiresReviewForNewCommit(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	e := newRepairEnv(publishedSHA(0))
	r := ciTestRepairer(e)
	r.newCICoder = r.newCoder
	r.push = gh.push
	a, err := r.runCI(context.Background(), snap("MERGEABLE", "OPEN", e.head), &github.CIFailure{RunID: 5, Attempt: 1}, filepath.Join(t.TempDir(), "state"), true, func(context.Context, string, string) error { e.draft = true; return nil }, func() *reviewLoop { return l }, nil)
	if err != nil || a.stop || a.head != publishedSHA(1) || rev.calls != 1 || gh.readies != 1 || len(gh.pushes) != 1 {
		t.Fatal(a, err, e.actions)
	}
}
func TestCIFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	e := newRepairEnv(publishedSHA(0))
	s := snap("MERGEABLE", "OPEN", e.head)
	r := ciTestRepairer(e)
	f := &github.CIFailure{RunID: 5, Attempt: 1, Blocked: true}
	a, err := r.runCI(context.Background(), s, f, path, false, nil, nil, nil)
	if err != nil || a.escalate != ciBlocked {
		t.Fatal(a, err)
	}
	if err = os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadCI(path, testPRURL); err == nil {
		t.Fatal("corrupt state accepted")
	}
}
func TestMonitorChecksOnlyOwnedReadyCI(t *testing.T) {
	head := publishedSHA(0)
	ready := snap("MERGEABLE", "OPEN", head)
	held := ready
	held.Labels = []string{automationStoppedLabel}
	mcase := &scriptedMonitor{snaps: []github.PRSnapshot{draftSnapshot(head), held, ready, snap("", "MERGED", head)}}
	m := mcase.monitor(head)
	calls := 0
	m.onCI = func(context.Context, github.PRSnapshot, *prRepairState) (conflictAction, error) {
		calls++
		return conflictAction{}, nil
	}
	if m.run(context.Background()) != monitorMerged || calls != 1 {
		t.Fatal(calls)
	}
}

func TestCIRequiresDurableReservationBeforeCoder(t *testing.T) {
	e := newRepairEnv(publishedSHA(0))
	r := ciTestRepairer(e)
	r.newCICoder = r.newCoder
	path := filepath.Join(t.TempDir(), "missing", "ci.json")
	s := snap("MERGEABLE", "OPEN", e.head)
	if _, err := r.runCI(context.Background(), s, &github.CIFailure{RunID: 7, Attempt: 1}, path, false, nil, nil, nil); err == nil || len(e.coderPrompts) != 0 || len(e.pushes) != 0 {
		t.Fatalf("reservation error %v, coder calls %d, pushes %v", err, len(e.coderPrompts), e.pushes)
	}
}

func TestCIBudgetRetainsLegacyRerunAcrossCoderPush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ci.json")
	e := newRepairEnv(publishedSHA(0))
	legacy := ciBudget{PR: testPRURL, Head: e.head, Attempts: 2, Run: 7, Attempt: 2, Rerun: true, Reserved: time.Now().UTC()}
	if err := legacy.save(path); err != nil {
		t.Fatal(err)
	}
	run := func(id int64, attempt int) (conflictAction, error) {
		r := ciTestRepairer(e)
		r.repairs = maxConflictRepairs
		r.newCICoder = r.newCoder
		return r.runCI(context.Background(), snap("MERGEABLE", "OPEN", e.head), &github.CIFailure{RunID: id, Attempt: attempt}, path, false, nil, nil, nil)
	}
	if a, err := run(7, 2); err != nil || a.stop || len(e.coderPrompts) != 0 {
		t.Fatal("retried reserved run", a, err)
	}
	e.onCoder = func(context.Context) {
		b, err := loadCI(path, testPRURL)
		if err != nil || b.Attempts != 3 || b.rerunReservation(7, 2) == nil {
			t.Fatalf("coder ran without its reservation or rerun history: %+v %v", b, err)
		}
	}
	if a, err := run(8, 1); err != nil || a.stop || a.head != publishedSHA(1) {
		t.Fatal(a, err)
	}
	if a, err := run(9, 1); err != nil || a.escalate != ciExhausted || len(e.pushes) != 1 || len(e.coderPrompts) != 1 {
		t.Fatal(a, err)
	}
}

func TestCIEndsBeforeReservation(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  monitorOutcome
	}{{"MERGED", monitorMerged}, {"CLOSED", monitorClosed}} {
		t.Run(tc.state, func(t *testing.T) {
			e := newRepairEnv(publishedSHA(0))
			r := ciTestRepairer(e)
			r.newCICoder = r.newCoder
			snapshot := r.snapshot
			r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				s, err := snapshot(ctx, repo, url)
				s.State = tc.state
				return s, err
			}
			path := filepath.Join(t.TempDir(), "state")
			a, err := r.runCI(context.Background(), snap("MERGEABLE", "OPEN", e.head), &github.CIFailure{RunID: 7, Attempt: 2}, path, false, nil, nil, nil)
			if err != nil || !a.stop || a.outcome != tc.want || a.escalate != "" || len(e.coderPrompts) != 0 || len(e.pushes) != 0 {
				t.Fatalf("action %+v, error %v, calls %v", a, err, e.actions)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("unexpected CI reservation: %v", err)
			}
		})
	}
}
