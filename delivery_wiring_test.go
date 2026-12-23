package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/store"
)

func TestWorkResultMapsEveryDeliveryResult(t *testing.T) {
	for _, tc := range []struct {
		in   delivery.Result
		want factory.WorkResult
	}{
		{delivery.ResultMerged, factory.WorkMerged},
		{delivery.ResultTransferred, factory.WorkTransferred},
		{delivery.ResultHandoff, factory.WorkHandoff},
		{delivery.ResultEscalated, factory.WorkEscalated},
		{delivery.ResultFailed, factory.WorkFailed},
		{delivery.ResultCanceled, factory.WorkCanceled},
		{delivery.Result(-1), factory.WorkFailed},
		{delivery.Result(99), factory.WorkFailed},
	} {
		if got := workResult(tc.in); got != tc.want {
			t.Errorf("workResult(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestIdleResultMapsBothFlags(t *testing.T) {
	for _, in := range []delivery.IdleResult{
		{}, {Changed: true}, {Failed: true}, {Changed: true, Failed: true},
	} {
		if got, want := idleResult(in), (factory.IdleResult{Changed: in.Changed, Failed: in.Failed}); got != want {
			t.Errorf("idleResult(%+v) = %+v, want %+v", in, got, want)
		}
	}
}

func openTestLock(t *testing.T) *store.RepoLock {
	t.Helper()
	lock, err := store.AcquireRepoLock(t.TempDir(), "Owner", "Repo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	return lock
}

func TestOpenReviewRecordsUsesTheHeldLock(t *testing.T) {
	var logs bytes.Buffer
	lock := openTestLock(t)
	records := openReviewRecords(slog.New(slog.NewTextHandler(&logs, nil)), lock)
	if records == nil || records.Repository() != "owner/repo" {
		t.Fatalf("records = %v, want the store of owner/repo", records)
	}
	if logs.Len() != 0 {
		t.Errorf("unexpected log output: %s", logs.String())
	}
	if again, err := lock.ReviewRecords(); err != nil || again != records {
		t.Errorf("ReviewRecords = %p, %v; want the handle that was passed to delivery (%p)", again, err, records)
	}
}

func TestOpenReviewRecordsWarnsAndDisablesWhenUnavailable(t *testing.T) {
	released := openTestLock(t)
	if err := released.Release(); err != nil {
		t.Fatal(err)
	}
	blocked := openTestLock(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(blocked.Path()), store.ReviewRecordsDirName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, lock := range map[string]*store.RepoLock{"released lock": released, "unusable directory": blocked, "no lock": nil} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			if got := openReviewRecords(slog.New(slog.NewTextHandler(&logs, nil)), lock); got != nil {
				t.Fatalf("records = %v, want nil so reviews run without checkpoints", got)
			}
			if n := strings.Count(logs.String(), "review checkpointing unavailable"); n != 1 {
				t.Fatalf("warnings = %d, want 1:\n%s", n, logs.String())
			}
		})
	}
}
