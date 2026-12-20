package store

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func savedLegacyPromotionApproval(t *testing.T, records *ReviewRecords) ReviewRecord {
	t.Helper()
	rec := mustSave(t, records, legacyFixRecord(116))
	rec.Phase, rec.FixSHA = ReviewPhasePush, testSHA2
	rec.PreservedFixRef = "refs/dumb-factory/preserved/resume-fix-" + testSHA2
	rec.Effects = []ReviewEffect{resumeFixEffect(rec, ReviewEffectAbsent)}
	rec = mustSave(t, records, rec)
	rec.Effects[0].State = ReviewEffectConfirmed
	rec = mustSave(t, records, rec)

	rec.HeadSHA, rec.Round, rec.Phase = testSHA2, 2, ReviewPhaseReview
	rec.FixSHA, rec.PreservedFixRef, rec.Verdict, rec.Effects = "", "", nil, nil
	rec.ResumeHandoff.LandedFix = &ReviewResumeLandedFix{ReviewedSHA: testSHA1, FixSHA: testSHA2, Preserved: true}
	rec = mustSave(t, records, rec)

	rec.Phase, rec.Verdict = ReviewPhaseVerdict, approval()
	effect := ReviewEffect{Key: "df:v1:review:" + strings.Repeat("a", 64),
		Kind: ReviewEffectComment, HeadSHA: testSHA2, Round: 2, State: ReviewEffectAbsent}
	rec.Effects = []ReviewEffect{effect}
	rec = mustSave(t, records, rec)
	pending, err := records.DispatchReviewComment(context.Background(), rec, effect.Key, func() error { return nil }, func() {})
	if err != nil {
		t.Fatal(err)
	}
	pending.Effects[0].State, pending.Effects[0].CommentID = ReviewEffectConfirmed, "IC_3"
	return mustSave(t, records, pending)
}

func mustDispatchLegacyPromotion(t *testing.T, records *ReviewRecords, rec ReviewRecord) ReviewRecord {
	t.Helper()
	var observed ReviewRecord
	got, err := records.DispatchLegacyPromotion(context.Background(), rec, func() error { return nil }, func() {
		// Read the file while the dispatch owns the same-PR lock.
		var err error
		observed, err = records.load(rec.PR)
		if err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != rec.Revision+1 || !reflect.DeepEqual(observed, got) {
		t.Fatalf("dispatch saw %+v, returned %+v", observed, got)
	}
	return got
}

func TestLegacyPromotionJournalSurvivesBackwardClockCorrections(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	owner, records := openRecords(t, root, "o", "r")
	approval := savedLegacyPromotionApproval(t, records)

	// Each intent samples the clock, then the store samples it again for
	// UpdatedAt. A rollback between samples must preserve both real readings.
	clock := time.Date(2026, 12, 20, 12, 0, 0, 750_000_000, time.UTC)
	records.now = func() time.Time {
		at := clock
		clock = clock.Add(-time.Second)
		return at
	}
	removeAt := clock
	pending := mustDispatchLegacyPromotion(t, records, approval)
	if p := pending.LegacyPromotion; p == nil || !p.RemoveAt.Equal(removeAt) || p.RemovalEventID != "" || p.ReadyAt != nil ||
		!pending.UpdatedAt.Equal(removeAt.Add(-time.Second)) {
		t.Fatalf("removal checkpoint = %+v, updated at %s", p, pending.UpdatedAt)
	}
	if err := records.RetireLegacyPromotion(ctx, pending); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("retire before removal confirmation = %v", err)
	}
	expectUnsent := func(rec ReviewRecord) {
		t.Helper()
		_, err := records.DispatchLegacyPromotion(ctx, rec,
			func() error { t.Error("stale or pending journal revalidated"); return nil }, func() { t.Error("duplicate dispatch") })
		if !errors.Is(err, ErrReviewRecordStale) {
			t.Fatalf("dispatch = %v, want stale", err)
		}
	}
	expectUnsent(approval)
	expectUnsent(pending)

	// A correction between effects may make the actual Ready time earlier
	// than the removal time. Confirmation and revision still order the writes.
	clock = removeAt.Add(-time.Minute)
	removed := cloneReviewRecord(pending)
	removed.LegacyPromotion.RemovalEventID = "LE_removed"
	removed = mustSave(t, records, removed)
	readyAt := clock
	ready := mustDispatchLegacyPromotion(t, records, removed)
	if p := ready.LegacyPromotion; p == nil || !p.RemoveAt.Equal(removeAt) || p.RemovalEventID != "LE_removed" ||
		p.ReadyAt == nil || !p.ReadyAt.Equal(readyAt) || !ready.UpdatedAt.Equal(readyAt.Add(-time.Second)) {
		t.Fatalf("Ready checkpoint = %+v, updated at %s", p, ready.UpdatedAt)
	}
	if err := owner.Release(); err != nil {
		t.Fatal(err)
	}
	_, records = openRecords(t, root, "o", "r")
	got, err := records.Load(ready.PR)
	if err != nil || !reflect.DeepEqual(got, ready) {
		t.Fatalf("restart loaded %+v, %v, want %+v", got, err, ready)
	}
	expectUnsent(ready)
	if err := records.RetireLegacyPromotion(ctx, removed); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("retire stale revision = %v", err)
	}
	changed := cloneReviewRecord(ready)
	changed.LegacyPromotion.RemovalEventID = "LE_other"
	if err := records.RetireLegacyPromotion(ctx, changed); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("retire changed evidence = %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := records.RetireLegacyPromotion(cancelled, ready); !errors.Is(err, context.Canceled) {
		t.Fatalf("retire canceled = %v", err)
	}
	if err := records.RetireLegacyPromotion(ctx, ready); err != nil {
		t.Fatal(err)
	}
	if _, err := records.Load(ready.PR); !errors.Is(err, ErrReviewRecordMissing) {
		t.Fatalf("record after retirement = %v", err)
	}
}

func TestLegacyPromotionJournalRejectsInvalidTransitions(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	approval := savedLegacyPromotionApproval(t, records)
	now := time.Now().UTC()
	invalid := func(before, candidate ReviewRecord) {
		t.Helper()
		if _, err := records.Save(candidate); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("Save with journal %+v = %v, want invalid record", candidate.LegacyPromotion, err)
		}
		if got, err := records.Load(before.PR); err != nil || !reflect.DeepEqual(got, before) {
			t.Fatalf("invalid save changed record: %+v, %v", got, err)
		}
	}
	for _, forged := range []ReviewLegacyPromotion{
		{},
		{RemoveAt: now, RemovalEventID: "LE_removed"},
		{RemoveAt: now, ReadyAt: &now},
		{RemoveAt: now, RemovalEventID: "LE_removed", ReadyAt: &now},
	} {
		next := cloneReviewRecord(approval)
		next.LegacyPromotion = &forged
		invalid(approval, next)
	}

	pending := mustDispatchLegacyPromotion(t, records, approval)
	for _, change := range []func(*ReviewRecord){
		func(r *ReviewRecord) { r.LegacyPromotion = nil },
		func(r *ReviewRecord) { r.LegacyPromotion.RemoveAt = r.LegacyPromotion.RemoveAt.Add(time.Nanosecond) },
		func(r *ReviewRecord) { r.LegacyPromotion.RemovalEventID = "LE_1" },
		func(r *ReviewRecord) { r.LegacyPromotion.RemovalEventID = "IC_3" },
		func(r *ReviewRecord) { r.LegacyPromotion.RemovalEventID = "bad id" },
		func(r *ReviewRecord) {
			r.LegacyPromotion.RemovalEventID, r.LegacyPromotion.ReadyAt = "LE_removed", &now
		},
	} {
		next := cloneReviewRecord(pending)
		change(&next)
		invalid(pending, next)
	}
	removed := cloneReviewRecord(pending)
	removed.LegacyPromotion.RemovalEventID = "LE_removed"
	removed = mustSave(t, records, removed)
	next := cloneReviewRecord(removed)
	next.LegacyPromotion.ReadyAt = &time.Time{}
	invalid(removed, next)
	ready := mustDispatchLegacyPromotion(t, records, removed)
	for _, change := range []func(*ReviewRecord){
		func(r *ReviewRecord) { r.LegacyPromotion.ReadyAt = nil },
		func(r *ReviewRecord) { *r.LegacyPromotion.ReadyAt = r.LegacyPromotion.ReadyAt.Add(time.Nanosecond) },
		func(r *ReviewRecord) { r.LegacyPromotion.RemovalEventID = "LE_other" },
	} {
		next := cloneReviewRecord(ready)
		change(&next)
		invalid(ready, next)
	}

	corrupt := []byte("{")
	if err := os.WriteFile(records.path(ready.PR), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := records.DispatchLegacyPromotion(context.Background(), ready,
		func() error { t.Error("corrupt journal revalidated"); return nil }, func() { t.Error("corrupt journal dispatched") })
	if !errors.Is(err, ErrReviewRecordCorrupt) {
		t.Fatalf("dispatch corrupt record: %v", err)
	}
	if err := records.RetireLegacyPromotion(context.Background(), ready); !errors.Is(err, ErrReviewRecordCorrupt) {
		t.Fatalf("retire corrupt record: %v", err)
	}
	if got, err := os.ReadFile(records.path(ready.PR)); err != nil || string(got) != string(corrupt) {
		t.Fatalf("corrupt evidence changed: %q, %v", got, err)
	}
}

func TestLegacyPromotionDispatchCancellationAndSaveFailure(t *testing.T) {
	for _, phase := range []string{"removal", "Ready"} {
		for _, mode := range []string{"already canceled", "canceled during guard", "canceled after save", "write error"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				_, records := openRecords(t, t.TempDir(), "o", "r")
				rec := savedLegacyPromotionApproval(t, records)
				if phase == "Ready" {
					rec = mustDispatchLegacyPromotion(t, records, rec)
					rec.LegacyPromotion.RemovalEventID = "LE_removed"
					rec = mustSave(t, records, rec)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if mode == "already canceled" {
					cancel()
				}
				wantErr := context.Canceled
				switch mode {
				case "write error":
					wantErr = errors.New("checkpoint write failed")
					records.write = func(string, []byte) error { return wantErr }
				case "canceled after save":
					write := records.write
					records.write = func(path string, data []byte) error {
						err := write(path, data)
						cancel()
						return err
					}
				}
				_, err := records.DispatchLegacyPromotion(ctx, rec, func() error {
					if mode == "already canceled" {
						t.Error("canceled dispatch revalidated")
					}
					if mode == "canceled during guard" {
						cancel()
					}
					return nil
				}, func() { t.Error("unexpected dispatch") })
				if !errors.Is(err, wantErr) {
					t.Fatalf("dispatch = %v, want %v", err, wantErr)
				}
				got, err := records.Load(rec.PR)
				if err != nil {
					t.Fatal(err)
				}
				if mode != "canceled after save" {
					if !reflect.DeepEqual(got, rec) {
						t.Fatalf("refused dispatch changed the record: %+v", got)
					}
					return
				}
				if got.Revision != rec.Revision+1 || got.LegacyPromotion == nil ||
					(got.LegacyPromotion.ReadyAt != nil) != (phase == "Ready") {
					t.Fatalf("cancellation lost the pending intent: %+v", got)
				}
				_, err = records.DispatchLegacyPromotion(context.Background(), got,
					func() error { t.Error("pending journal revalidated"); return nil }, func() { t.Error("duplicate dispatch") })
				if !errors.Is(err, ErrReviewRecordStale) {
					t.Fatalf("pending dispatch = %v, want stale", err)
				}
			})
		}
	}
}
