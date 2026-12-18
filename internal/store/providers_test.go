package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProviderEventsRoundTripAndTornTail(t *testing.T) {
	s, _ := openTest(t)
	next := t0.Add(5 * time.Minute)
	for i, kind := range []string{"paused", "probe", "recovered"} {
		e := ProviderEvent{Time: t0.Add(time.Duration(i) * time.Minute), Kind: kind, Provider: "claude", Role: "fix", Slots: []int{1, 2}}
		if kind == "paused" {
			e.NextAttempt = &next
		}
		if err := s.AppendProviderEvent(e); err != nil {
			t.Fatalf("append %s: %v", kind, err)
		}
	}
	path := filepath.Join(s.Dir(), ProviderEventsFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Permission bits are only meaningful where the platform supports them.
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		t.Errorf("provider events mode = %v, want private", info.Mode().Perm())
	}
	// A crash mid-append leaves a torn tail; a later append stays readable.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"ts":"2026-12-18T02:`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	events, skipped, err := s.ReadProviderEvents(0)
	if err != nil || len(events) != 3 || skipped != 1 {
		t.Fatalf("read = %d events, %d skipped, %v; want 3, 1, nil", len(events), skipped, err)
	}
	if events[0].NextAttempt == nil || !events[0].NextAttempt.Equal(next) {
		t.Errorf("next attempt lost: %+v", events[0])
	}
	if err := s.AppendProviderEvent(ProviderEvent{Time: t0.Add(time.Hour), Kind: "paused", Provider: "codex"}); err != nil {
		t.Fatal(err)
	}
	events, skipped, err = s.ReadProviderEvents(2)
	if err != nil || len(events) != 2 || skipped != 1 || events[1].Provider != "codex" || events[0].Kind != "recovered" {
		t.Fatalf("limited read = %+v, skipped %d, err %v", events, skipped, err)
	}
}

func TestReadProviderEventsMissingAndMalformed(t *testing.T) {
	s, _ := openTest(t)
	if events, skipped, err := s.ReadProviderEvents(10); err != nil || len(events) != 0 || skipped != 0 {
		t.Fatalf("missing file = %v, %d, %v", events, skipped, err)
	}
	valid := `{"ts":"2026-12-18T02:07:02Z","kind":"paused","provider":"claude"}` + "\n"
	noProvider := `{"ts":"2026-12-18T02:07:02Z","kind":"paused"}` + "\n"
	body := "not json\n" + noProvider + strings.Repeat("x", MaxProviderEventLineBytes+10) + "\n" + valid
	if err := os.WriteFile(filepath.Join(s.Dir(), ProviderEventsFileName), []byte(body), FilePerm); err != nil {
		t.Fatal(err)
	}
	events, skipped, err := s.ReadProviderEvents(10)
	if err != nil || len(events) != 1 || skipped != 3 {
		t.Fatalf("read = %d events, %d skipped, %v; want 1, 3, nil", len(events), skipped, err)
	}
}

func TestWriterRecordsProviderHistory(t *testing.T) {
	be := newFakeBackend()
	w, ws := newFakeWriter(t, be, WriterOptions{
		ProviderHistoryLimit: 2,
		ProviderHistory:      []ProviderEvent{{Time: t0, Kind: "paused", Provider: "old"}},
	})
	if got := w.Snapshot().Providers; len(got) != 1 || got[0].Provider != "old" {
		t.Fatalf("seeded history = %+v", got)
	}
	for _, k := range []string{"paused", "recovered"} {
		if !w.RecordProvider(ProviderEvent{Kind: k, Provider: "claude", Slots: []int{1, 2}}) {
			t.Fatalf("record %s dropped", k)
		}
	}
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap := w.Snapshot()
	if len(snap.Providers) != 2 || snap.Providers[0].Kind != "paused" || snap.Providers[1].Kind != "recovered" {
		t.Fatalf("history = %+v, want the two newest transitions", snap.Providers)
	}
	be.mu.Lock()
	stored := len(be.provider)
	be.mu.Unlock()
	if stored != 2 {
		t.Errorf("stored %d provider events, want 2", stored)
	}
	if ws.matching("storage") != 0 {
		t.Errorf("unexpected warnings: %v", ws.list)
	}
	if w.RecordProvider(ProviderEvent{Kind: "paused", Provider: "claude"}) {
		t.Error("RecordProvider after Close should drop")
	}
}

func TestWriterProviderStorageFailureKeepsHistory(t *testing.T) {
	be := newFakeBackend()
	be.set(func(f *fakeBackend) { f.failProv = errors.New("disk full") })
	w, ws := newFakeWriter(t, be, WriterOptions{})
	w.RecordProvider(ProviderEvent{Kind: "paused", Provider: "claude"})
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap := w.Snapshot()
	if len(snap.Providers) != 1 || snap.Health.StorageErrors == 0 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if ws.matching("continuing without it") == 0 {
		t.Errorf("no storage warning: %v", ws.list)
	}
}

func TestNewWriterLoadsStoredProviderHistoryWithoutActivePause(t *testing.T) {
	s, _ := openTest(t)
	if err := s.AppendProviderEvent(ProviderEvent{Time: t0, Kind: "paused", Provider: "claude", Role: "review"}); err != nil {
		t.Fatal(err)
	}
	rec, err := s.Recover(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(s, rec, WriterOptions{Now: fixedClock()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close(context.Background()) }()
	snap := w.Snapshot()
	if len(snap.Providers) != 1 || snap.Providers[0].Kind != "paused" {
		t.Fatalf("history after restart = %+v", snap.Providers)
	}
	if len(snap.Active) != 0 {
		t.Errorf("a stored pause must not create active work: %+v", snap.Active)
	}
}

func TestHostStepsDoNotAffectMetricCoverage(t *testing.T) {
	runs := []RunSummary{{
		RunID: "r1", Status: StatusSucceeded, StartedAt: t0,
		Steps: []Step{
			{Role: "coding", WorkerID: "coder", Provider: "claude", DurationMS: 1000, CostUSD: ptr(1.5)},
			{Role: "waiting_merge", WorkerID: WorkerHost, DurationMS: 9000},
		},
	}}
	agg := Aggregate(runs)
	checkMetric(t, "cost", agg.Usage.CostUSD, ptr(1.5), 1, 1)
	if agg.Usage.Steps != 2 || agg.Usage.DurationMS != 10000 {
		t.Errorf("usage = %+v, want both steps counted for duration", agg.Usage)
	}
	if u := findKey(t, agg.ByRole, "waiting_merge"); u.AvgDurationMS != 9000 || u.CostUSD.Eligible != 0 {
		t.Errorf("waiting_merge usage = %+v", u)
	}
}
