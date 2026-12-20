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
	pending := baseRecord(10)
	pending.Phase, pending.Verdict = ReviewPhaseFix, requestChanges()
	pending = mustSave(t, records, pending)
	pending.Phase, pending.FixSHA = ReviewPhasePush, testSHA2
	pending.PreservedFixRef = "refs/dumb-factory/preserved/resume-fix-" + pending.FixSHA
	pending.Effects = []ReviewEffect{resumeFixEffect(pending, ReviewEffectAbsent)}
	pending = mustSave(t, records, pending)
	pending.Effects[0].State = ReviewEffectPending
	pending = mustSave(t, records, pending)
	// #10 and #42 shared a stripe.
	other := mustSave(t, records, baseRecord(42))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stale := pending
	stale.Revision--
	if err := records.DispatchPreservedFix(ctx, stale, func() { t.Fatal("stale dispatch ran") }); !errors.Is(err, ErrReviewRecordStale) {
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
		push <- records.DispatchPreservedFix(ctx, pending, func() {
			close(entered)
			<-proceed
		})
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
		next := pending
		next.Effects = []ReviewEffect{resumeFixEffect(pending, ReviewEffectConfirmed)}
		_, err := records.Save(next)
		same <- err
	}()
	awaitWaiting(func() bool {
		records.prMu.Lock()
		defer records.prMu.Unlock()
		entry := records.prLocks[pending.PR]
		return entry != nil && entry.users == 2
	}, same, "same PR save")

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
		t.Fatalf("same PR save passed the dispatch guard: %v", err)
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
	await(same, "same PR save")
	await(released, "repository release")
	if n := len(records.prLocks); n != 0 {
		t.Fatalf("%d PR locks remain after all operations", n)
	}
	if _, err := records.Load(pending.PR); !errors.Is(err, ErrRepoNotOwned) {
		t.Fatalf("old store loaded a record after release: %v", err)
	}
	_, nextOwner := openRecords(t, root, "o", "r")
	if rec, err := nextOwner.Load(pending.PR); err != nil ||
		rec.Revision != pending.Revision+1 || len(rec.Effects) != 1 || rec.Effects[0].State != ReviewEffectConfirmed {
		t.Fatalf("next owner cannot read the confirmed record: %+v, %v", rec, err)
	}
}
