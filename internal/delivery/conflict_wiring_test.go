package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
)

// TestIssueWorkerRepairerResumesAfterPause checks that the worker's repairer
// waits for the shared pause in continuous mode, revalidates the issue before
// publication, and never waits under --once.
func TestIssueWorkerRepairerResumesAfterPause(t *testing.T) {
	issue := &github.Issue{Number: 7, Title: "Do X"}
	var revalidated []int
	stale := fmt.Errorf("%w: issue #7 is closed", errImplementationStale)

	w := &issueWorker{
		cfg:    &config.Config{Repo: "o/r"},
		logger: discardLogger(),
		gate:   newProviderGate(nil, nil, false, "claude", discardLogger()),
		revalidate: func(_ context.Context, n int) error {
			revalidated = append(revalidated, n)
			return stale
		},
	}
	r := w.newRepairer(issue, "prompt", t.TempDir(), "feat/issue-7-x", discardLogger())
	if r.waitProvider == nil || r.provider != "claude" || r.revalidate == nil {
		t.Fatalf("continuous worker repairer does not resume after a pause: %+v", r)
	}
	if err := r.revalidate(context.Background()); !errors.Is(err, errImplementationStale) || len(revalidated) != 1 || revalidated[0] != 7 {
		t.Fatalf("revalidate err=%v issues=%v", err, revalidated)
	}
	if r.verifyRepair == nil || r.snapshot == nil {
		t.Fatal("host verification of the retained repair is not wired")
	}

	w.gate = newProviderGate(nil, nil, true, "claude", discardLogger())
	if once := w.newRepairer(issue, "prompt", t.TempDir(), "feat/issue-7-x", discardLogger()); once.waitProvider != nil {
		t.Fatal("--once repairer waits for a provider pause")
	}

	w.gate, w.revalidate = nil, nil
	if bare := w.newRepairer(issue, "prompt", t.TempDir(), "feat/issue-7-x", discardLogger()); bare.waitProvider != nil || bare.revalidate != nil {
		t.Fatal("a worker without a gate waits for a provider pause")
	}
}

// TestPublishedRepairerResumesAfterPause checks the idle and archive repairer
// built by newPublishedRepair: it waits for the shared pause and revalidates
// the PR itself, never an issue.
func TestPublishedRepairerResumesAfterPause(t *testing.T) {
	cfg := &config.Config{Repo: "o/r"}
	build := func(once bool) *conflictRepairer {
		gate := newProviderGate(nil, nil, once, "claude", discardLogger())
		p := newPublishedRepair(cfg, "o", "r", t.TempDir(), t.TempDir(), 1, nil, discardLogger(), gate)
		return p.newRepairer(t.TempDir(), "spec/archive-milestone-5", "https://github.com/o/r/pull/5", "archive", "", discardLogger())
	}
	if r := build(false); r.waitProvider == nil || r.provider != "claude" || r.revalidate != nil || r.snapshot == nil {
		t.Fatalf("continuous published repairer: %+v", r)
	}
	if r := build(true); r.waitProvider != nil {
		t.Fatal("--once published repairer waits for a provider pause")
	}
}
