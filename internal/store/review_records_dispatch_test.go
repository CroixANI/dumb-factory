package store

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestDispatchPreservedFixSerializesOnlyItsPR(t *testing.T) {
	root := t.TempDir()
	owner, records := openRecords(t, root, "o", "r")
	absent := baseRecord(10)
	absent.Phase, absent.Verdict = ReviewPhaseFix, requestChanges()
	absent = mustSave(t, records, absent)
	absent.Phase, absent.FixSHA = ReviewPhasePush, testSHA2
	absent.PreservedFixRef = "refs/dumb-factory/preserved/resume-fix-" + absent.FixSHA
	absent.Effects = []ReviewEffect{resumeFixEffect(absent, ReviewEffectAbsent)}
	absent = mustSave(t, records, absent)
	// #10 and #42 shared a stripe.
	other := mustSave(t, records, baseRecord(42))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	check := func() error { return nil }
	failure := errors.New("could not write pending push checkpoint")
	write := records.write
	records.write = func(string, []byte) error { return failure }
	_, err := records.DispatchPreservedFix(ctx, absent, check, func() { t.Error("push ran after the save failed") })
	records.write = write
	if !errors.Is(err, failure) {
		t.Fatalf("pending save returned %v", err)
	}
	if rec, err := records.Load(absent.PR); err != nil || rec.Revision != absent.Revision || rec.Effects[0].State != ReviewEffectAbsent {
		t.Fatalf("failed pending save changed the absent intent: %+v, %v", rec, err)
	}

	stale := absent
	stale.Revision--
	if _, err := records.DispatchPreservedFix(ctx, stale, func() error {
		t.Error("stale revision revalidated")
		return nil
	}, func() { t.Error("stale dispatch ran") }); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("stale dispatch returned %v", err)
	}
	if n := len(records.prLocks); n != 0 {
		t.Fatalf("%d PR locks remain after the stale dispatch", n)
	}

	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(proceed) }) }
	defer unblock()
	push := make(chan error, 1)
	go func() {
		_, err := records.DispatchPreservedFix(ctx, absent, func() error {
			if owner.mu.TryLock() {
				owner.mu.Unlock()
				t.Error("revalidation let go of repository ownership")
			}
			return nil
		}, func() {
			close(entered)
			<-proceed
		})
		push <- err
	}()
	select {
	case <-entered:
	case err := <-push:
		t.Fatalf("dispatch ended before entering the callback: %v", err)
	case <-ctx.Done():
		t.Fatal("dispatch did not enter the callback")
	}
	if owner.mu.TryLock() {
		owner.mu.Unlock()
		t.Fatal("dispatch let go of repository ownership")
	}

	await := func(done <-chan error, action string) {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", action, err)
			}
		case <-ctx.Done():
			t.Fatalf("%s stalled", action)
		}
	}
	awaitWaiting := func(waiting func() bool, done <-chan error, action string) {
		t.Helper()
		for !waiting() {
			select {
			case err := <-done:
				t.Fatalf("%s passed the dispatch guard: %v", action, err)
			case <-ctx.Done():
				t.Fatalf("%s never reached the dispatch guard", action)
			default:
				runtime.Gosched()
			}
		}
	}

	same := make(chan error, 1)
	go func() {
		_, err := records.DispatchPreservedFix(ctx, absent, func() error {
			t.Error("an already consumed revision revalidated")
			return nil
		}, func() { t.Error("duplicate dispatch ran") })
		if errors.Is(err, ErrReviewRecordStale) {
			err = nil
		} else if err == nil {
			err = errors.New("already consumed revision was accepted")
		}
		same <- err
	}()
	awaitWaiting(func() bool {
		records.prMu.Lock()
		defer records.prMu.Unlock()
		entry := records.prLocks[absent.PR]
		return entry != nil && entry.users == 2
	}, same, "same PR dispatch")

	colliding := make(chan error, 1)
	go func() {
		rec, err := records.Load(other.PR)
		if err == nil {
			_, err = records.Save(rec)
		}
		colliding <- err
	}()
	await(colliding, "colliding PR read and save")
	select {
	case err := <-same:
		t.Fatalf("same PR dispatch passed the dispatch guard: %v", err)
	default:
	}

	released := make(chan error, 1)
	go func() { released <- owner.Release() }()
	awaitWaiting(func() bool {
		if !owner.mu.TryRLock() {
			return true
		}
		owner.mu.RUnlock()
		return false
	}, released, "repository release")
	wantLocked(t, root, "o", "r")

	unblock()
	await(push, "dispatch")
	await(same, "same PR dispatch")
	await(released, "repository release")
	if n := len(records.prLocks); n != 0 {
		t.Fatalf("%d PR locks remain after all operations", n)
	}
	if _, err := records.Load(absent.PR); !errors.Is(err, ErrRepoNotOwned) {
		t.Fatalf("old store loaded a record after release: %v", err)
	}
	_, nextOwner := openRecords(t, root, "o", "r")
	if rec, err := nextOwner.Load(absent.PR); err != nil ||
		rec.Revision != absent.Revision+1 || len(rec.Effects) != 1 || rec.Effects[0].State != ReviewEffectPending {
		t.Fatalf("next owner cannot read the pending record: %+v, %v", rec, err)
	} else if _, err := nextOwner.DispatchPreservedFix(ctx, rec, func() error {
		t.Error("pending revision revalidated")
		return nil
	}, func() { t.Error("pending dispatch ran") }); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("pending dispatch = %v", err)
	}
}

func TestDispatchReviewCommentGuardsPendingSaveAndSend(t *testing.T) {
	for _, name := range []string{"send", "save failure", "cancel after save"} {
		t.Run(name, func(t *testing.T) {
			owner, records := openRecords(t, t.TempDir(), "o", "r")
			rec := baseRecord(10)
			rec.Phase, rec.Verdict, rec.Coverage = ReviewPhaseVerdict, requestChanges(), ReviewCoverageIntentsV1
			intent := ReviewEffect{Key: "review-key", Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: rec.Round, HeadSHA: rec.HeadSHA}
			rec.Effects = []ReviewEffect{intent}
			rec = mustSave(t, records, rec)
			assertLocked := func() {
				if owner.mu.TryLock() {
					owner.mu.Unlock()
					t.Fatal("repository ownership is not guarded")
				}
				records.prMu.Lock()
				guard := records.prLocks[rec.PR]
				records.prMu.Unlock()
				if guard == nil {
					t.Fatal("PR has no lock entry")
				}
				if guard.mu.TryLock() {
					guard.mu.Unlock()
					t.Fatal("same-PR store updates are not guarded")
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			failure := errors.New("could not write pending checkpoint")
			write := records.write
			records.write = func(path string, data []byte) error {
				assertLocked()
				if name == "save failure" {
					return failure
				}
				err := write(path, data)
				if name == "cancel after save" {
					cancel()
				}
				return err
			}
			sends := 0
			_, err := records.DispatchReviewComment(ctx, rec, intent.Key, func() error {
				assertLocked()
				return nil
			}, func() { assertLocked(); sends++ })
			wantErr, wantState, wantSends := error(nil), ReviewEffectPending, 0
			switch name {
			case "save failure":
				wantErr, wantState = failure, ReviewEffectAbsent
			case "cancel after save":
				wantErr = context.Canceled
			case "send":
				wantSends = 1
			}
			if !errors.Is(err, wantErr) || sends != wantSends {
				t.Fatalf("dispatch = %v, sends = %d, want %v and %d", err, sends, wantErr, wantSends)
			}
			current, err := records.Load(rec.PR)
			if err != nil || len(current.Effects) != 1 || current.Effects[0].State != wantState {
				t.Fatalf("stored intent = %+v, %v, want %s", current.Effects, err, wantState)
			}
			if wantState == ReviewEffectPending {
				_, err := records.DispatchReviewComment(context.Background(), current, intent.Key,
					func() error { t.Error("a pending intent revalidated for dispatch"); return nil }, func() { t.Error("duplicate send") })
				if !errors.Is(err, ErrReviewRecordStale) {
					t.Fatalf("pending dispatch = %v", err)
				}
			}
		})
	}
}
