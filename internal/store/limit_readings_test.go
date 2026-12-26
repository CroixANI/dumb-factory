package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func clockAt(minute int) func() time.Time { return func() time.Time { return limitTime(minute) } }

func limitTime(minute int) time.Time { return t0.Add(time.Duration(minute) * time.Minute) }

func usedWindow(kind string, used float64) LimitWindow {
	w := LimitWindow{Kind: kind, UsedPercent: &used, DurationSeconds: LimitWindow5hSeconds, ResetsAt: ptr(limitTime(120))}
	if kind == LimitWindowWeekly {
		w.DurationSeconds = LimitWindowWeeklySeconds
	}
	return w
}

func usedLimits(group string, windows ...LimitWindow) ProviderLimits {
	return ProviderLimits{Group: group, Source: "test", Windows: windows}
}

func observedLimits(provider string, minute int, l ProviderLimits) ProviderLimits {
	l.Provider, l.ObservedAt = provider, limitTime(minute)
	return l
}

func recordLimits(t *testing.T, w *Writer, provider string, minute int, entries ...ProviderLimits) {
	t.Helper()
	if !w.RecordLimits(provider, limitTime(minute), entries) {
		t.Fatalf("limits of %s at minute %d were not accepted", provider, minute)
	}
}

func requireLimits(t *testing.T, stage string, got []ProviderLimits, want ...ProviderLimits) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: limits = %+v, want %+v", stage, got, want)
	}
}

func TestWriterReplacesAndRestoresLimits(t *testing.T) {
	s, _ := openTest(t)
	open := func() *Writer {
		ws := &warnings{}
		w, err := NewWriter(s, Recovery{}, WriterOptions{Now: clockAt(60), Warn: ws.add})
		if err != nil {
			t.Fatal(err)
		}
		if len(ws.list) != 0 {
			t.Errorf("warnings = %v", ws.list)
		}
		return w
	}
	w := open()
	if got := w.Snapshot().ProviderLimits; got == nil || len(got) != 0 {
		t.Fatalf("limits without a file = %#v, want an empty list", got)
	}
	hours, week := usedWindow(LimitWindow5h, 15), usedWindow(LimitWindowWeekly, 7)
	recordLimits(t, w, "claude", 1, usedLimits("", hours, week))
	recordLimits(t, w, "antigravity", 2, usedLimits("gemini", hours), usedLimits("claude-gpt", week))
	recordLimits(t, w, "antigravity", 3, usedLimits("gemini", week))
	recordLimits(t, w, "claude", 5, usedLimits("", usedWindow(LimitWindowWeekly, 8)))
	recordLimits(t, w, "claude", 4, usedLimits("", hours, week))
	closeWriter(t, w)
	want := []ProviderLimits{
		observedLimits("antigravity", 3, usedLimits("gemini", week)),
		observedLimits("claude", 5, usedLimits("", usedWindow(LimitWindowWeekly, 8))),
	}
	requireLimits(t, "last snapshot", w.Snapshot().ProviderLimits, want...)

	restored := open()
	requireLimits(t, "restart", restored.Snapshot().ProviderLimits, want...)
	recordLimits(t, restored, "claude", 4, usedLimits("", hours))
	recordLimits(t, restored, "codex", 1, usedLimits("", hours))
	closeWriter(t, restored)
	requireLimits(t, "older reading after a restart", restored.Snapshot().ProviderLimits,
		append(want, observedLimits("codex", 1, usedLimits("", hours)))...)
}

func TestFutureLimitsDoNotBlockNewReadings(t *testing.T) {
	hours := func(used float64) ProviderLimits { return usedLimits("", usedWindow(LimitWindow5h, used)) }
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			s, _ := openTest(t)
			var minute atomic.Int64
			minute.Store(60)
			open := func() *Writer {
				w, err := NewWriter(s, Recovery{}, WriterOptions{Now: func() time.Time { return limitTime(int(minute.Load())) }})
				if err != nil {
					t.Fatal(err)
				}
				return w
			}
			w := open()
			recordLimits(t, w, "claude", 60, hours(10))
			recordLimits(t, w, "codex", 60, hours(20))
			if restart {
				closeWriter(t, w)
				minute.Store(10)
				w = open()
				requireLimits(t, "restart with a corrected clock", w.Snapshot().ProviderLimits,
					observedLimits("claude", 60, hours(10)), observedLimits("codex", 60, hours(20)))
			} else {
				waitFor(t, w, "readings of the fast clock", func(s *Snapshot) bool { return len(s.ProviderLimits) == 2 })
				minute.Store(10)
			}
			recordLimits(t, w, "claude", 9, hours(11))
			recordLimits(t, w, "claude", 8, hours(12))
			closeWriter(t, w)
			requireLimits(t, "corrected clock", w.Snapshot().ProviderLimits,
				observedLimits("claude", 9, hours(11)), observedLimits("codex", 60, hours(20)))
		})
	}
}

func blockedLimitsWriter(t *testing.T, be *fakeBackend, now func() time.Time) (*Writer, func()) {
	t.Helper()
	gate, entered := make(chan struct{}), make(chan struct{}, 1)
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 2, Now: now, OnSnapshot: func(*Snapshot) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}})
	t.Cleanup(release)
	<-entered
	return w, release
}

func TestLimitBurstKeepsOtherUpdates(t *testing.T) {
	be := newFakeBackend()
	w, release := blockedLimitsWriter(t, be, clockAt(200))
	for minute := 1; minute <= 100; minute++ {
		recordLimits(t, w, "claude", minute, usedLimits("", usedWindow(LimitWindow5h, float64(minute))))
		recordLimits(t, w, "codex", minute, usedLimits("", usedWindow(LimitWindowWeekly, float64(minute)/2)))
	}
	recordLimits(t, w, "claude", 50, usedLimits("", usedWindow(LimitWindow5h, 1)))
	r, err := w.Begin(RunSummary{Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	if !w.RecordProvider(ProviderEvent{Provider: "claude"}) {
		t.Error("the provider event was dropped")
	}
	release()
	closeWriter(t, w)

	s := w.Snapshot()
	want := []ProviderLimits{
		observedLimits("claude", 100, usedLimits("", usedWindow(LimitWindow5h, 100))),
		observedLimits("codex", 100, usedLimits("", usedWindow(LimitWindowWeekly, 50))),
	}
	requireLimits(t, "after the burst", s.ProviderLimits, want...)
	if s.Health.DroppedUpdates != 0 || len(s.Active) != 1 || s.Active[0].RunID != r.RunID || len(s.Providers) != 1 {
		t.Errorf("dropped %d, active %+v, providers %+v", s.Health.DroppedUpdates, s.Active, s.Providers)
	}
	if len(be.limits) != 1 {
		t.Fatalf("the burst wrote the limits %d times, want once", len(be.limits))
	}
	requireLimits(t, "stored after the burst", be.limits[0], want...)
}

func TestPendingLimitsSurviveClose(t *testing.T) {
	be := newFakeBackend()
	w, release := blockedLimitsWriter(t, be, clockAt(60))
	hours := usedLimits("", usedWindow(LimitWindow5h, 15))
	recordLimits(t, w, "claude", 1, hours)
	recordLimits(t, w, "codex", 2, hours)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close with a blocked snapshot = %v", err)
	}
	if w.RecordLimits("claude", limitTime(3), []ProviderLimits{hours}) {
		t.Error("a closed writer accepted a reading")
	}
	release()
	closeWriter(t, w)
	want := []ProviderLimits{observedLimits("claude", 1, hours), observedLimits("codex", 2, hours)}
	requireLimits(t, "last snapshot", w.Snapshot().ProviderLimits, want...)
	if len(be.limits) != 1 {
		t.Fatalf("limits were written %d times, want once", len(be.limits))
	}
	requireLimits(t, "stored", be.limits[0], want...)
}

func TestPendingFutureLimitsDoNotBlockNewReadings(t *testing.T) {
	var minute atomic.Int64
	minute.Store(60)
	w, release := blockedLimitsWriter(t, newFakeBackend(), func() time.Time { return limitTime(int(minute.Load())) })
	recordLimits(t, w, "claude", 60, usedLimits("", usedWindow(LimitWindow5h, 10)))
	minute.Store(10)
	recordLimits(t, w, "claude", 9, usedLimits("", usedWindow(LimitWindow5h, 11)))
	recordLimits(t, w, "claude", 8, usedLimits("", usedWindow(LimitWindow5h, 12)))
	release()
	closeWriter(t, w)
	requireLimits(t, "corrected clock", w.Snapshot().ProviderLimits,
		observedLimits("claude", 9, usedLimits("", usedWindow(LimitWindow5h, 11))))
}

func TestLimitsWithoutShareAndResetKeepTheStoredReading(t *testing.T) {
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{Now: clockAt(60)})
	unknown := func(kind string, used *float64, resets *time.Time) LimitWindow {
		return LimitWindow{Kind: kind, UsedPercent: used, ResetsAt: resets}
	}
	good := usedLimits("", usedWindow(LimitWindow5h, 15), usedWindow(LimitWindowWeekly, 7))
	recordLimits(t, w, "claude", 1, good)
	for name, used := range map[string]*float64{
		"missing": nil, "NaN": ptr(math.NaN()), "infinite": ptr(math.Inf(1)), "negative": ptr(-1.0),
	} {
		empty := usedLimits("", unknown(LimitWindow5h, used, nil), unknown(LimitWindowWeekly, used, nil))
		if w.RecordLimits("claude", limitTime(2), []ProviderLimits{empty}) {
			t.Errorf("%s share without a reset was accepted", name)
		}
	}
	waitFor(t, w, "first reading", func(s *Snapshot) bool { return len(s.ProviderLimits) == 1 })
	requireLimits(t, "after readings without data", w.Snapshot().ProviderLimits, observedLimits("claude", 1, good))

	reset := ptr(limitTime(120))
	recordLimits(t, w, "claude", 3, usedLimits("", unknown(LimitWindow5h, ptr(math.NaN()), reset), unknown(LimitWindowWeekly, ptr(-1.0), nil)))
	recordLimits(t, w, "codex", 3, usedLimits("", unknown(LimitWindow5h, ptr(-1.0), nil), usedWindow(LimitWindow5h, 20)))
	closeWriter(t, w)
	resetOnly := unknown(LimitWindow5h, nil, reset)
	resetOnly.DurationSeconds = LimitWindow5hSeconds
	requireLimits(t, "known reset", w.Snapshot().ProviderLimits,
		observedLimits("claude", 3, usedLimits("", resetOnly)),
		observedLimits("codex", 3, usedLimits("", usedWindow(LimitWindow5h, 20))))
}

func TestWriterIgnoresLimitsWithoutKnownWindows(t *testing.T) {
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{})
	for name, entries := range map[string][]ProviderLimits{
		"no entries":     nil,
		"no windows":     {usedLimits("")},
		"unknown window": {usedLimits("", usedWindow("daily", 5))},
	} {
		if w.RecordLimits("claude", limitTime(1), entries) {
			t.Errorf("%s was accepted", name)
		}
	}
	if w.RecordLimits("", limitTime(1), []ProviderLimits{usedLimits("", usedWindow(LimitWindow5h, 5))}) {
		t.Error("a reading without a provider was accepted")
	}
	if got := w.Snapshot().ProviderLimits; len(got) != 0 {
		t.Errorf("limits = %+v", got)
	}
}

func TestUnchangedLimitsKeepLastDataChange(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	observed := func(minute int) *Snapshot {
		return waitFor(t, w, "limit reading", func(s *Snapshot) bool {
			return len(s.ProviderLimits) == 1 && s.ProviderLimits[0].ObservedAt.Equal(limitTime(minute))
		})
	}
	initial := w.Snapshot()
	recordLimits(t, w, "claude", 1, usedLimits("", usedWindow(LimitWindow5h, 0)))
	first := observed(1)
	if !first.UpdatedAt.After(initial.UpdatedAt) {
		t.Error("the first reading did not move the last data change")
	}
	recordLimits(t, w, "claude", 2, usedLimits("", usedWindow(LimitWindow5h, 0)))
	second := observed(2)
	if !second.UpdatedAt.Equal(first.UpdatedAt) {
		t.Errorf("an unchanged reading moved the last data change from %v to %v", first.UpdatedAt, second.UpdatedAt)
	}
	unknown := usedWindow(LimitWindow5h, 0)
	unknown.UsedPercent = nil
	recordLimits(t, w, "claude", 3, usedLimits("", unknown))
	if third := observed(3); !third.UpdatedAt.After(second.UpdatedAt) || third.ProviderLimits[0].Windows[0].UsedPercent != nil {
		t.Errorf("a share that became unknown = %+v, last data change %v", third.ProviderLimits, third.UpdatedAt)
	}
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.limits) != 3 || !be.limits[1][0].ObservedAt.Equal(limitTime(2)) {
		t.Errorf("stored readings = %+v, want every observation time", be.limits)
	}
}

func TestLimitsAreCopied(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	entries := []ProviderLimits{usedLimits("", usedWindow(LimitWindow5h, 15))}
	recordLimits(t, w, "claude", 1, entries...)
	*entries[0].Windows[0].UsedPercent = 99
	ready := func(s *Snapshot) bool { return len(s.ProviderLimits) == 1 }
	first := waitFor(t, w, "limits", ready)
	want := observedLimits("claude", 1, usedLimits("", usedWindow(LimitWindow5h, 15)))
	requireLimits(t, "after the caller changed its value", first.ProviderLimits, want)

	*first.ProviderLimits[0].Windows[0].UsedPercent = 98
	be.set(func(f *fakeBackend) { *f.limits[0][0].Windows[0].UsedPercent = 97 })
	recordLimits(t, w, "codex", 1, usedLimits("", usedWindow(LimitWindow5h, 1)))
	second := waitFor(t, w, "second provider", func(s *Snapshot) bool { return len(s.ProviderLimits) == 2 })
	requireLimits(t, "after a reader changed its copy", second.ProviderLimits[:1], want)

	recordLimits(t, w, "claude", 2, usedLimits("", usedWindow(LimitWindow5h, 20)))
	waitFor(t, w, "newer reading", func(s *Snapshot) bool { return *s.ProviderLimits[0].Windows[0].UsedPercent == 20 })
	requireLimits(t, "an earlier snapshot", second.ProviderLimits[:1], want)
}

func TestWriterStartsWithoutUsableLimitsFile(t *testing.T) {
	for name, tc := range map[string]struct{ data, warning string }{
		"damaged":            {`{"schema_version":1,"provider_limits":[`, "decode provider limits"},
		"other type":         {`{"schema_version":1,"provider_limits":{}}`, "decode provider limits"},
		"newer":              {`{"schema_version":2,"provider_limits":{"claude":{}}}`, "unsupported schema version 2"},
		"empty list":         {`{"schema_version":1,"provider_limits":[]}`, ""},
		"incomplete entries": {`{"schema_version":1,"provider_limits":[{"provider":"claude"},{"observed_at":"2026-12-18T02:00:00Z"}]}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openTest(t)
			if err := os.WriteFile(s.LimitsPath(), []byte(tc.data), FilePerm); err != nil {
				t.Fatal(err)
			}
			ws := &warnings{}
			w, err := NewWriter(s, Recovery{}, WriterOptions{Now: fixedClock(), Warn: ws.add})
			if err != nil {
				t.Fatal(err)
			}
			if got := w.Snapshot().ProviderLimits; got == nil || len(got) != 0 {
				t.Errorf("limits = %#v, want an empty list", got)
			}
			wantWarnings := 0
			if tc.warning != "" {
				wantWarnings = 1
			}
			if len(ws.list) != wantWarnings || ws.matching(tc.warning) != wantWarnings {
				t.Errorf("warnings = %v, want %q", ws.list, tc.warning)
			}
			recordLimits(t, w, "claude", 1, usedLimits("", usedWindow(LimitWindow5h, 15)))
			closeWriter(t, w)
			got, err := s.ReadLimits()
			if err != nil {
				t.Fatal(err)
			}
			requireLimits(t, "file after a new reading", got, observedLimits("claude", 1, usedLimits("", usedWindow(LimitWindow5h, 15))))
		})
	}
}

func TestLimitsFileFormat(t *testing.T) {
	s, _ := openTest(t)
	if err := s.WriteLimits([]ProviderLimits{observedLimits("claude", 1, usedLimits("", usedWindow(LimitWindow5h, 0)))}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(s.LimitsPath())
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		SchemaVersion  int               `json:"schema_version"`
		ProviderLimits []json.RawMessage `json:"provider_limits"`
	}
	if err := json.Unmarshal(data, &file); err != nil || file.SchemaVersion != 1 || len(file.ProviderLimits) != 1 {
		t.Fatalf("file = %s, %v", data, err)
	}
	if !strings.Contains(string(data), `"used_percent": 0,`) {
		t.Errorf("a measured zero is not stored: %s", data)
	}
}

func TestLimitsSurviveStorageFailure(t *testing.T) {
	be := newFakeBackend()
	be.failLimits = errors.New("disk full")
	w, ws := newFakeWriter(t, be, WriterOptions{})
	recordLimits(t, w, "claude", 1, usedLimits("", usedWindow(LimitWindow5h, 15)))
	waitFor(t, w, "storage error", func(s *Snapshot) bool { return s.Health.StorageErrors == 1 && len(s.ProviderLimits) == 1 })
	if ws.matching("disk full") != 1 {
		t.Errorf("warnings = %v", ws.list)
	}
}
