package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func unheldApprovalRecord() ReviewRecord {
	r := interimRecord(7, ReviewCoverageIntentsV1)
	r.Phase, r.Verdict = ReviewPhaseVerdict, approval()
	r.Effects = []ReviewEffect{{
		Key:  "df:v1:review:" + strings.Repeat("a", 64),
		Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: r.Round, HeadSHA: r.HeadSHA,
	}}
	return r
}

func dispatchUnheldApprovalComment(t *testing.T, records *ReviewRecords, rec ReviewRecord) ReviewRecord {
	t.Helper()
	pending, err := records.DispatchReviewComment(context.Background(), rec, rec.Effects[0].Key, func() error { return nil }, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if !pending.ResumedApproval || pending.Effects[0].State != ReviewEffectPending || pending.HasConfirmedUnheldApproval() {
		t.Fatalf("dispatched comment record = %+v", pending)
	}
	return pending
}

func confirmUnheldApprovalComment(t *testing.T, records *ReviewRecords, pending ReviewRecord) ReviewRecord {
	t.Helper()
	next := cloneReviewRecord(pending)
	next.Effects[0].State, next.Effects[0].CommentID = ReviewEffectConfirmed, "IC_1"
	got := mustSave(t, records, next)
	if !got.HasConfirmedUnheldApproval() {
		t.Fatalf("confirmation lost approval provenance: %+v", got)
	}
	return got
}

func TestUnheldPromotionStoreRejectsForgedApprovalProvenance(t *testing.T) {
	ctx := context.Background()
	_, records := openRecords(t, t.TempDir(), "o", "r")
	now := time.Now().UTC()
	for name, change := range map[string]func(*ReviewRecord){
		"absent with provenance": func(r *ReviewRecord) { r.ResumedApproval = true },
		"pending with provenance": func(r *ReviewRecord) {
			r.ResumedApproval, r.Effects[0].State = true, ReviewEffectPending
		},
		"confirmed with provenance": func(r *ReviewRecord) {
			r.ResumedApproval = true
			r.Effects[0].State, r.Effects[0].CommentID = ReviewEffectConfirmed, "IC_1"
		},
		"pending Ready with provenance": func(r *ReviewRecord) {
			r.ResumedApproval, r.UnheldReadyAt = true, &now
			r.Effects[0].State, r.Effects[0].CommentID = ReviewEffectConfirmed, "IC_1"
		},
		"pending Ready without provenance": func(r *ReviewRecord) {
			r.UnheldReadyAt = &now
			r.Effects[0].State, r.Effects[0].CommentID = ReviewEffectConfirmed, "IC_1"
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := unheldApprovalRecord()
			change(&r)
			if _, err := records.Save(r); !errors.Is(err, ErrReviewRecordInvalid) {
				t.Fatalf("invalid record creation = %v", err)
			}
			if _, err := records.Load(r.PR); !errors.Is(err, ErrReviewRecordMissing) {
				t.Fatalf("invalid creation left a record: %v", err)
			}
		})
	}

	absent := mustSave(t, records, unheldApprovalRecord())
	next := cloneReviewRecord(absent)
	next.Effects[0].State, next.ResumedApproval = ReviewEffectPending, true
	if _, err := records.Save(next); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("unguarded comment dispatch created provenance: %v", err)
	}
	next.ResumedApproval = false
	pending := mustSave(t, records, next)
	revalidate := func() error { t.Error("an inherited comment entered the guard"); return nil }
	dispatch := func() { t.Error("inherited approval dispatched") }
	if _, err := records.DispatchReviewComment(ctx, pending, pending.Effects[0].Key, revalidate, dispatch); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("dispatch of an inherited pending comment = %v", err)
	}
	next = cloneReviewRecord(pending)
	next.Effects[0].State, next.Effects[0].CommentID = ReviewEffectConfirmed, "IC_1"
	inherited := mustSave(t, records, next)
	if inherited.HasConfirmedUnheldApproval() {
		t.Fatal("inherited comment confirmation conferred provenance")
	}
	if _, err := records.DispatchUnheldReady(ctx, inherited, revalidate, dispatch); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("Ready dispatch of an inherited approval = %v", err)
	}
}

func TestUnheldPromotionStoreRejectsInvalidTransitions(t *testing.T) {
	ctx := context.Background()
	_, records := openRecords(t, t.TempDir(), "o", "r")
	pending := dispatchUnheldApprovalComment(t, records, mustSave(t, records, unheldApprovalRecord()))
	now := time.Now().UTC()
	reject := func(before ReviewRecord, change func(*ReviewRecord)) {
		t.Helper()
		next := cloneReviewRecord(before)
		change(&next)
		if _, err := records.Save(next); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("invalid transition = %v for %+v", err, next)
		}
		if got, err := records.Load(before.PR); err != nil || !reflect.DeepEqual(got, before) {
			t.Fatalf("invalid transition changed the record: %+v, %v", got, err)
		}
	}
	reject(pending, func(r *ReviewRecord) { r.ResumedApproval = false })
	reject(pending, func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectAbsent })
	reject(pending, func(r *ReviewRecord) {
		r.Effects[0].State, r.Effects[0].CommentID = ReviewEffectConfirmed, "IC_1"
		r.Verdict.Summary = "different verdict"
	})
	confirmed := confirmUnheldApprovalComment(t, records, pending)
	reject(confirmed, func(r *ReviewRecord) { r.UnheldReadyAt = &now })
	if err := records.RetireUnheldReady(ctx, confirmed, func() error {
		t.Error("approval without a Ready intent entered retirement")
		return nil
	}); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("retire before dispatch = %v", err)
	}
	ready, err := records.DispatchUnheldReady(ctx, confirmed, func() error { return nil }, func() {})
	if err != nil || ready.UnheldReadyAt == nil || ready.Revision != confirmed.Revision+1 {
		t.Fatalf("journaled Ready = %+v, %v", ready, err)
	}
	reject(ready, func(r *ReviewRecord) { r.UnheldReadyAt = nil })
	reject(ready, func(r *ReviewRecord) { *r.UnheldReadyAt = r.UnheldReadyAt.Add(time.Nanosecond) })
	reject(ready, func(r *ReviewRecord) { r.Verdict.Summary = "different verdict" })
	reject(ready, func(r *ReviewRecord) { r.Effects[0].CommentID = "IC_replacement" })
}

func TestUnheldPromotionStoreRejectsReleasedOwner(t *testing.T) {
	for _, retire := range []bool{false, true} {
		name := "dispatch"
		if retire {
			name = "retire"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			owner, records := openRecords(t, root, "o", "r")
			rec := confirmUnheldApprovalComment(t, records,
				dispatchUnheldApprovalComment(t, records, mustSave(t, records, unheldApprovalRecord())))
			if retire {
				var err error
				rec, err = records.DispatchUnheldReady(ctx, rec, func() error { return nil }, func() {})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := owner.Release(); err != nil {
				t.Fatal(err)
			}
			_, current := openRecords(t, root, "o", "r")
			revalidate := func() error { t.Error("released owner entered the guard"); return nil }
			var err error
			if retire {
				err = records.RetireUnheldReady(ctx, rec, revalidate)
			} else {
				_, err = records.DispatchUnheldReady(ctx, rec, revalidate, func() { t.Error("released owner dispatched") })
			}
			if !errors.Is(err, ErrRepoNotOwned) {
				t.Fatalf("released owner's %s = %v", name, err)
			}
			if loaded, err := current.Load(rec.PR); err != nil || !reflect.DeepEqual(loaded, rec) {
				t.Fatalf("released owner changed successor's record: %+v, %v", loaded, err)
			}
		})
	}
}
