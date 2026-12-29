package release

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
)

type fakeFeatureArchiveRunner struct {
	gh            *fakeFeatureArchiveGitHub
	assignments   []delivery.FeatureArchiveAssignment
	beforeLaunch  func()
	beforePublish func()
	err           error
	skipIntent    bool
	number        int
}

func (r *fakeFeatureArchiveRunner) run(ctx context.Context, a delivery.FeatureArchiveAssignment) (delivery.FeatureArchivePublication, error) {
	r.assignments = append(r.assignments, a)
	if r.beforeLaunch != nil {
		r.beforeLaunch()
	}
	if err := a.Authorize(ctx); err != nil {
		return delivery.FeatureArchivePublication{}, err
	}
	if r.err != nil {
		return delivery.FeatureArchivePublication{}, r.err
	}
	if r.beforePublish != nil {
		r.beforePublish()
	}
	if !r.skipIntent {
		if err := a.BeforePublish(ctx, archiveHead); err != nil {
			return delivery.FeatureArchivePublication{}, err
		}
	}
	number := r.number
	if number == 0 {
		number = 30
	}
	pr := archivePR(number, github.PRStateOpen, archiveHead)
	r.gh.head, r.gh.prs = archiveHead, append(r.gh.prs, pr)
	return delivery.FeatureArchivePublication{URL: pr.URL, Number: pr.Number, Head: archiveHead}, nil
}

func refusingRunner(t *testing.T) FeatureArchiveRunner {
	return func(context.Context, delivery.FeatureArchiveAssignment) (delivery.FeatureArchivePublication, error) {
		t.Fatal("the archive coder must not run")
		return delivery.FeatureArchivePublication{}, nil
	}
}

func TestFeatureArchiveDeliverPublishesOnceAndReusesTheVerifiedPR(t *testing.T) {
	records := NewFeatureArchiveRecords(t.TempDir())
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
	authority := gh.authority(f, records)
	runner := &fakeFeatureArchiveRunner{gh: gh}
	result, err := authority.Deliver(context.Background(), 7, []string{"beta", "alpha"}, runner.run)
	if err != nil {
		t.Fatal(err)
	}
	if result.Kind != FeatureArchivePublish || result.PRURL != "https://github.com/o/r/pull/30" || !slices.Equal(result.Changes, []string{"alpha", "beta"}) {
		t.Fatalf("result = %+v", result)
	}
	if len(runner.assignments) != 1 || runner.assignments[0].Feature != 7 || !slices.Equal(runner.assignments[0].Changes, []string{"alpha", "beta"}) {
		t.Fatalf("assignments = %+v", runner.assignments)
	}
	record, err := records.Load(7)
	if err != nil || record == nil || record.PRNumber != 30 || record.ExpectedHead != archiveHead || record.SourceCommit != "abc123" {
		t.Fatalf("record = %+v, err = %v", record, err)
	}

	reused, err := authority.Deliver(context.Background(), 7, nil, refusingRunner(t))
	if err != nil || reused.Kind != FeatureArchiveReuse || reused.PRURL != result.PRURL {
		t.Fatalf("reuse = %+v, err = %v", reused, err)
	}
	for _, call := range append(slices.Clone(gh.calls), f.calls...) {
		if strings.Contains(call, "create") {
			t.Errorf("unexpected publication call %q", call)
		}
	}
}

func TestFeatureArchiveDeliverRecoversAPushedHeadWithoutDuplicatePublication(t *testing.T) {
	for _, tc := range []struct {
		name      string
		createErr error
		exists    bool
		wantErr   bool
	}{
		{name: "creates the missing PR", exists: true},
		{name: "confirms an ambiguous creation", createErr: errors.New("timeout"), exists: true},
		{name: "reports a failed creation", createErr: errors.New("rejected"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PRIVATE")
			first, grant := preparedGrant(t, f, gh, NewFeatureArchiveRecords(dir))
			if _, err := first.RecordIntent(grant, archiveHead); err != nil {
				t.Fatal(err)
			}
			gh.head = archiveHead
			restarted := gh.authority(f, NewFeatureArchiveRecords(dir))
			var created []github.CreatePRRequest
			restarted.ops.createPR = func(_ context.Context, request github.CreatePRRequest) (string, error) {
				created = append(created, request)
				if tc.exists {
					gh.prs = []github.FeatureArchivePR{archivePR(31, github.PRStateOpen, archiveHead)}
				}
				return "", tc.createErr
			}
			result, err := restarted.Deliver(context.Background(), 7, nil, refusingRunner(t))
			if tc.wantErr {
				if err == nil || len(created) != 1 {
					t.Fatalf("result = %+v, err = %v, created = %d", result, err, len(created))
				}
				return
			}
			if err != nil || result.Kind != FeatureArchivePublish || result.PRURL != "https://github.com/o/r/pull/31" {
				t.Fatalf("result = %+v, err = %v", result, err)
			}
			if len(created) != 1 || created[0].Head != "spec/archive-feature-7" || created[0].Base != "main" || created[0].Milestone != "" || created[0].Repo != "o/r" {
				t.Fatalf("created = %+v", created)
			}
			again, err := restarted.Deliver(context.Background(), 7, nil, refusingRunner(t))
			if err != nil || again.Kind != FeatureArchiveReuse || len(created) != 1 {
				t.Fatalf("second run = %+v, err = %v, created = %d", again, err, len(created))
			}
		})
	}
}

func TestFeatureArchiveDeliverBindsAReusedPRAfterRestart(t *testing.T) {
	dir := t.TempDir()
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
	authority, grant := preparedGrant(t, f, gh, NewFeatureArchiveRecords(dir))
	if _, err := authority.RecordIntent(grant, archiveHead); err != nil {
		t.Fatal(err)
	}
	gh.head, gh.prs = archiveHead, []github.FeatureArchivePR{archivePR(21, github.PRStateOpen, archiveHead)}
	result, err := gh.authority(f, NewFeatureArchiveRecords(dir)).Deliver(context.Background(), 7, nil, refusingRunner(t))
	if err != nil || result.Kind != FeatureArchiveReuse || result.PRURL != "https://github.com/o/r/pull/21" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	record, err := NewFeatureArchiveRecords(dir).Load(7)
	if err != nil || record == nil || record.PRNumber != 21 {
		t.Fatalf("record = %+v, err = %v", record, err)
	}
}

func TestFeatureArchiveDeliverWithoutLaunch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*fakeFeatureEvidence, *fakeFeatureArchiveGitHub)
		explicit []string
		wantKind FeatureArchiveDecisionKind
		wantErr  error
	}{
		{name: "no work", change: func(f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) { f.existing = map[string]bool{} }, wantKind: FeatureArchiveNoWork},
		{name: "unknown PR provenance", wantKind: FeatureArchiveHandoff, wantErr: ErrFeatureArchiveHandoff,
			change: func(_ *fakeFeatureEvidence, g *fakeFeatureArchiveGitHub) {
				g.prs = []github.FeatureArchivePR{archivePR(40, github.PRStateOpen, otherHead)}
			}},
		{name: "missing explicit names", wantErr: ErrFeatureArchiveChanges},
		{name: "open child", explicit: []string{"alpha", "beta"}, wantErr: ErrFeatureIneligible,
			change: func(f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) {
				f.issues[1].State, f.native[0].State = "OPEN", "OPEN"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
			if tc.change != nil {
				tc.change(f, gh)
			}
			result, err := gh.authority(f, NewFeatureArchiveRecords(t.TempDir())).Deliver(context.Background(), 7, tc.explicit, refusingRunner(t))
			if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) || result.Kind != tc.wantKind {
				t.Fatalf("result = %+v, err = %v; want %q, %v", result, err, tc.wantKind, tc.wantErr)
			}
			if tc.wantKind == FeatureArchiveHandoff && result.PRURL != "https://github.com/o/r/pull/40" {
				t.Errorf("handoff URL = %q", result.PRURL)
			}
		})
	}
}

func TestFeatureArchiveDeliverRechecksBeforeLaunchAndPublication(t *testing.T) {
	quota := errors.New("quota")
	for _, tc := range []struct {
		name    string
		setup   func(*fakeFeatureArchiveRunner, *fakeFeatureEvidence, *fakeFeatureArchiveGitHub)
		wantErr error
	}{
		{name: "revoked before launch", wantErr: github.ErrFeatureArchiveAuthority,
			setup: func(r *fakeFeatureArchiveRunner, _ *fakeFeatureEvidence, g *fakeFeatureArchiveGitHub) {
				r.beforeLaunch = func() { g.accessErr = github.ErrFeatureArchiveAuthority }
			}},
		{name: "feature edited before publication", wantErr: ErrFeatureRequestChanged,
			setup: func(r *fakeFeatureArchiveRunner, f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) {
				r.beforePublish = func() { f.feature.Title = "Renamed" }
			}},
		{name: "child reopened before publication", wantErr: ErrFeatureIneligible,
			setup: func(r *fakeFeatureArchiveRunner, f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) {
				r.beforePublish = func() { f.issues[1].State, f.native[0].State = "OPEN", "OPEN" }
			}},
		{name: "quota", wantErr: quota,
			setup: func(r *fakeFeatureArchiveRunner, _ *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) { r.err = quota }},
		{name: "published without intent", wantErr: ErrFeatureArchiveUnconfirmed,
			setup: func(r *fakeFeatureArchiveRunner, _ *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) {
				r.skipIntent = true
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := NewFeatureArchiveRecords(t.TempDir())
			f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
			runner := &fakeFeatureArchiveRunner{gh: gh}
			tc.setup(runner, f, gh)
			result, err := gh.authority(f, records).Deliver(context.Background(), 7, []string{"alpha", "beta"}, runner.run)
			if !errors.Is(err, tc.wantErr) || result.Kind != FeatureArchiveLaunch || result.PRURL != "" {
				t.Fatalf("result = %+v, err = %v; want %v", result, err, tc.wantErr)
			}
			if record, err := records.Load(7); err != nil || record != nil {
				t.Errorf("record = %+v, err = %v; want none", record, err)
			}
		})
	}
}

func TestFeatureArchiveDeliverRequiresAConfirmedPR(t *testing.T) {
	records := NewFeatureArchiveRecords(t.TempDir())
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
	runner := &fakeFeatureArchiveRunner{gh: gh, number: 30}
	authority := gh.authority(f, records)
	wrapped := func(ctx context.Context, a delivery.FeatureArchiveAssignment) (delivery.FeatureArchivePublication, error) {
		pub, err := runner.run(ctx, a)
		pub.Number = 99
		return pub, err
	}
	if _, err := authority.Deliver(context.Background(), 7, []string{"alpha", "beta"}, wrapped); !errors.Is(err, ErrFeatureArchiveUnconfirmed) {
		t.Fatalf("err = %v", err)
	}
	record, err := records.Load(7)
	if err != nil || record == nil || record.PRNumber != 0 {
		t.Fatalf("record = %+v, err = %v; want the unconfirmed intent", record, err)
	}
	result, err := authority.Deliver(context.Background(), 7, nil, refusingRunner(t))
	if err != nil || result.Kind != FeatureArchiveReuse || result.PRURL != "https://github.com/o/r/pull/30" {
		t.Fatalf("recovery = %+v, err = %v", result, err)
	}
}
