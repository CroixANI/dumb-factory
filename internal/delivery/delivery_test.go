package delivery

import (
	"context"
	"testing"

	"dumb-factory/internal/config"
)

// TestNewDefaultsAndSharesDependencies checks that New works without a
// logger, worktree manager or telemetry and hands one PR registry and one
// provider gate to every scenario.
func TestNewDefaultsAndSharesDependencies(t *testing.T) {
	d := New(Options{Config: &config.Config{Repo: "o/r"}, Owner: "o", Repo: "r"})
	if d.logger == nil || d.worker.logger == nil || d.archive.logger == nil || d.reconciler.logger == nil {
		t.Fatal("a scenario has no logger although none was injected")
	}
	if d.worker.registry != d.registry || d.archive.registry != d.registry || d.reconciler.registry != d.registry {
		t.Error("scenarios do not share one PR registry")
	}
	if d.worker.gate != d.gate || d.archive.gate != d.gate {
		t.Error("scenarios do not share one provider gate")
	}
	if ready, changed, next := d.DispatchReady(); !ready || changed != nil || !next.IsZero() {
		t.Errorf("DispatchReady = %v, %v, %v; want ready without a pause", ready, changed, next)
	}
	if got := d.ExhaustedProviders(); len(got) != 0 {
		t.Errorf("ExhaustedProviders = %v, want none", got)
	}
	// Without telemetry an idle pass over no PRs and a canceled run are
	// harmless.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := d.ReconcileIdle(ctx); got != (IdleResult{}) {
		t.Errorf("ReconcileIdle on a canceled context = %+v, want nothing", got)
	}
}

func TestResultString(t *testing.T) {
	for r, want := range map[Result]string{
		ResultMerged: "merged", ResultHandoff: "handoff", ResultEscalated: "escalated",
		ResultFailed: "failed", ResultCanceled: "canceled", Result(99): "unknown",
	} {
		if got := r.String(); got != want {
			t.Errorf("Result(%d).String() = %q, want %q", int(r), got, want)
		}
	}
}
