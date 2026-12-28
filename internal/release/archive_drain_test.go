package release

import (
	"context"
	"reflect"
	"testing"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

func TestArchiveFinishedDuringShutdownIsMonitoredOnNextStart(t *testing.T) {
	const archiveURL = "https://github.com/o/r/pull/50"
	c := shutdown.New(context.Background())
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
		outcome:    delivery.PRMerged,
	}
	f.onArchive = func(context.Context, delivery.ArchiveResumeFunc) (github.ArchivePR, error) {
		c.Stop()
		f.openArchivePR = archiveURL
		return testArchivePR(archiveURL, 2), nil
	}
	drained := f.manager(t, false, true, true)
	tele, storedRuns := startTelemetry(t)
	drained.tele = tele
	if got := drained.Reconcile(c.Execution()); got != (IdleResult{}) {
		t.Fatalf("drained reconcile = %+v", got)
	}
	if !c.Stopping() || c.Execution().Err() != nil {
		t.Fatal("the archive did not finish in a drain")
	}
	if f.archiveRuns != 1 || len(f.waited) != 0 || len(f.closedMilestones) != 0 || len(drained.cooldowns) != 0 {
		t.Fatalf("archive runs %d, waits %v, closed %v, cooldowns %v", f.archiveRuns, f.waited, f.closedMilestones, drained.cooldowns)
	}
	runs := storedRuns()
	if len(runs) != 1 || runs[0].Kind != store.KindArchive || runs[0].PRURL != archiveURL {
		t.Fatalf("runs = %+v, want one archive run with its published PR", runs)
	}

	restarted := f.manager(t, false, true, true)
	if got := restarted.Reconcile(context.Background()); !got.Changed || got.Failed {
		t.Fatalf("restarted reconcile = %+v", got)
	}
	if f.archiveRuns != 1 || !reflect.DeepEqual(f.waited, []string{archiveURL}) || !reflect.DeepEqual(f.closedMilestones, []int{2}) {
		t.Fatalf("archive runs %d, waits %v, closed %v; want the open archive PR monitored without a second one",
			f.archiveRuns, f.waited, f.closedMilestones)
	}
}

func TestArchiveRefusedDuringShutdownPublishesNothing(t *testing.T) {
	c := shutdown.New(context.Background())
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
		onArchive: func(ctx context.Context, _ delivery.ArchiveResumeFunc) (github.ArchivePR, error) {
			c.Stop()
			return github.ArchivePR{}, shutdown.Admit(ctx)
		},
	}
	m := f.manager(t, false, true, true)
	if got := m.Reconcile(c.Execution()); got != (IdleResult{}) {
		t.Fatalf("reconcile = %+v", got)
	}
	if f.archiveRuns != 1 || len(f.waited) != 0 || len(f.closedMilestones) != 0 || len(m.cooldowns) != 0 {
		t.Fatalf("archive runs %d, waits %v, closed %v, cooldowns %v", f.archiveRuns, f.waited, f.closedMilestones, m.cooldowns)
	}
	if got := m.Reconcile(c.Execution()); got != (IdleResult{}) || f.archiveRuns != 1 {
		t.Fatalf("reconcile after the first signal = %+v with %d archive runs, want no new archive", got, f.archiveRuns)
	}
}
