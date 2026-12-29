package release

import (
	"context"
	"errors"
	"slices"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func TestFeatureArchiveDeliverRecordsOneFeatureCycle(t *testing.T) {
	tele, runs := startTelemetry(t)
	records := NewFeatureArchiveRecords(t.TempDir())
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
	authority := gh.authority(f, records)
	authority.tele = tele
	runner := &fakeFeatureArchiveRunner{gh: gh}

	published, err := authority.Deliver(context.Background(), 7, []string{"beta", "alpha"}, runner.run)
	if err != nil || published.Head != archiveHead {
		t.Fatalf("publication = %+v, err = %v", published, err)
	}
	reused, err := authority.Deliver(context.Background(), 7, nil, refusingRunner(t))
	if err != nil || reused.Kind != FeatureArchiveReuse || reused.Head != archiveHead {
		t.Fatalf("reuse = %+v, err = %v", reused, err)
	}

	got := runs()
	if len(got) != 2 {
		t.Fatalf("runs = %+v, want the publication and the reuse", got)
	}
	for _, r := range got {
		if r.FeatureNumber != 7 || r.MilestoneNumber != 0 || r.Kind != store.KindArchive || r.Branch != "spec/archive-feature-7" ||
			r.PRURL != published.PRURL || r.Status != store.StatusSucceeded || r.Summary != store.SummaryReady {
			t.Errorf("run = %+v, want a ready Feature #7 archive run", r)
		}
		if !slices.Equal(r.ArchiveChanges, []string{"alpha", "beta"}) {
			t.Errorf("changes = %v", r.ArchiveChanges)
		}
	}
	if got[0].CycleID == "" || got[0].CycleID != got[1].CycleID {
		t.Errorf("cycles = %q and %q, want one Feature archive cycle", got[0].CycleID, got[1].CycleID)
	}
}

func TestFeatureArchiveDeliverRecordsNoRunWithoutAnArchiveAttempt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fakeFeatureEvidence, *fakeFeatureArchiveGitHub)
		want   error
	}{
		{name: "no work", change: func(f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) { f.existing = map[string]bool{} }},
		{name: "handoff", want: ErrFeatureArchiveHandoff, change: func(_ *fakeFeatureEvidence, g *fakeFeatureArchiveGitHub) {
			g.prs = []github.FeatureArchivePR{archivePR(40, github.PRStateOpen, otherHead)}
		}},
		{name: "ineligible", want: ErrFeatureIneligible, change: func(f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) {
			f.issues[1].State, f.native[0].State = "OPEN", "OPEN"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tele, runs := startTelemetry(t)
			f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PRIVATE")
			tc.change(f, gh)
			authority := gh.authority(f, NewFeatureArchiveRecords(t.TempDir()))
			authority.tele = tele
			_, err := authority.Deliver(context.Background(), 7, nil, refusingRunner(t))
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := runs(); len(got) != 0 {
				t.Errorf("runs = %+v, want none", got)
			}
		})
	}
}

func TestFeatureArchiveDeliverRecordsAFailedLaunch(t *testing.T) {
	tele, runs := startTelemetry(t)
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PRIVATE")
	authority := gh.authority(f, NewFeatureArchiveRecords(t.TempDir()))
	authority.tele = tele
	runner := &fakeFeatureArchiveRunner{gh: gh, err: errors.New("coder failed")}
	if _, err := authority.Deliver(context.Background(), 7, nil, runner.run); err == nil {
		t.Fatal("a failed launch reported success")
	}
	got := runs()
	if len(got) != 1 || got[0].Status != store.StatusFailed || got[0].FeatureNumber != 7 || got[0].PRURL != "" {
		t.Fatalf("runs = %+v, want one failed Feature archive run", got)
	}
}
