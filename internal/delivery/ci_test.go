package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func TestCIBudgetAcrossPushesAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	e := newRepairEnv(publishedSHA(0))
	for n := 1; n <= 5; n++ {
		r := e.repairer(testPRURL)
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
	client := github.NewClient(func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") != "api --method POST repos/o/r/actions/runs/5/rerun-failed-jobs" {
			t.Fatalf("unexpected %q", args)
		}
		calls++
		return "", nil
	})
	for _, n := range []int{1, 1, 2, 2, 3, 3, 4} {
		a, err := e.repairer(testPRURL).runCI(context.Background(), s, &github.CIFailure{RunID: 5, Attempt: n, Infrastructure: true}, path, false, nil, nil, client)
		if err != nil || a.stop != (n == 4) {
			t.Fatal(n, a, err)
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
	r := e.repairer(testPRURL)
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
	r := e.repairer(testPRURL)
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
