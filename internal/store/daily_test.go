package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func openDailyWriter(t *testing.T, s *Store, now func() time.Time, warn func(error)) *Writer {
	t.Helper()
	rec, err := s.Recover(now())
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(s, rec, WriterOptions{Now: now, Warn: warn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeWriter(t, w) })
	return w
}

func mustReadDaily(t *testing.T, s *Store) DailyFile {
	t.Helper()
	file, err := ReadDaily(s.DailyPath())
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func TestDailyHeartbeatWritesAndRetries(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	at := h.clock.Advance(59 * time.Second)
	h.ticker.tick(t, at)
	h.waitState(t, 2, nil)
	h.be.set(func(f *fakeBackend) { f.failDaily = errors.New("daily disk full") })
	at = h.clock.Advance(time.Second)
	h.ticker.tick(t, at)
	h.waitState(t, 3, nil)
	if h.ws.matching("daily disk full") != 1 {
		t.Fatal("expected a warning about the failed daily write")
	}
	h.be.set(func(f *fakeBackend) { f.failDaily = nil })
	retry := h.clock.Advance(time.Second)
	h.w.Refresh()
	h.waitState(t, 4, nil)

	unchanged := h.clock.Advance(time.Minute)
	h.ticker.tick(t, unchanged)
	h.waitState(t, 5, nil)
	if h.ws.matching("daily.json writes recovered") != 1 {
		t.Fatal("expected a warning about recovery")
	}

	stopped := h.clock.Advance(time.Second)
	closeWriter(t, h.w)
	got := h.ops()
	want := []string{
		"daily:written", "state:running", "state:running", "daily:failed", "state:running",
		"daily:written", "state:running", "daily:written", "state:running", "ticker:stop", "daily:written", "state:stopped",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("operations = %v, want %v", got, want)
	}
	for i, at := range []time.Time{t0, retry, unchanged, stopped} {
		file := h.be.daily[i]
		if !file.WrittenAt.Equal(at) || file.SchemaVersion != DailySchemaVersion || len(file.Days) != 0 {
			t.Errorf("daily write #%d = %+v, want empty history written at %v", i, file, at)
		}
	}
	if last := h.states()[5]; !last.HeartbeatAt.Equal(h.be.daily[3].WrittenAt) || last.Status != ProcessStopped {
		t.Errorf("stop wrote state %+v after daily at %v", last, h.be.daily[3].WrittenAt)
	}
}

func TestDailyAgentUsageRebuiltFromRuns(t *testing.T) {
	s, _ := openTest(t)
	start := utcMidnight(t0).Add(-time.Hour)
	runAt := t0.Add(time.Hour)
	claude := Step{
		WorkerID: "coder", Role: "coding", Provider: "claude", Model: "opus", Status: "error",
		StartedAt: &start, FinishedAt: &t0, CostUSD: ptr(2.0), InputTokens: ptr(int64(40)), ExecutionID: "archive-step",
	}
	writeDailyRun(t, s, RunSummary{Kind: KindArchive, Status: StatusFailed, StartedAt: start, Steps: []Step{claude, claude}})

	w := openDailyWriter(t, s, func() time.Time { return runAt }, nil)
	active, err := w.Begin(RunSummary{Kind: KindIssue, StartedAt: start})
	if err != nil {
		t.Fatal(err)
	}
	codex := Step{WorkerID: "reviewer", Role: "review", Provider: "codex", Model: "gpt", FinishedAt: &t0}
	otherRole := claude
	otherRole.ExecutionID, otherRole.Role, otherRole.CostUSD = "repair-step", "fix", ptr(0.0)
	host := Step{WorkerID: WorkerHost, Role: "merge-wait", FinishedAt: &t0}
	active.Steps = []Step{host, codex, otherRole}
	active.ActiveStep = &Step{WorkerID: "coder", Provider: "codex", Role: "coding", StartedAt: &t0, InputTokens: ptr(int64(50))}
	if !w.Update(active, nil) {
		t.Fatal("running issue update dropped")
	}
	closeWriter(t, w)
	f := mustReadDaily(t, s)
	if len(f.Days) != 1 || f.Days[0].Day != t0.Format(DayLayout) || len(f.Days[0].AgentUsage) != 3 {
		t.Fatalf("daily records = %+v, want three groups on the UTC day the steps ended", f.Days)
	}
	agents := f.Days[0].AgentUsage
	if a := agents[0]; a.Provider != "claude" || a.Model != "opus" || a.Role != "coding" || a.Usage.Steps != 1 ||
		a.Usage.CostUSD.Total == nil || *a.Usage.CostUSD.Total != 2 || a.Usage.InputTokens.Total == nil || *a.Usage.InputTokens.Total != 40 {
		t.Errorf("archive usage = %+v", a)
	}
	if a := agents[1]; a.Provider != "claude" || a.Model != "opus" || a.Role != "fix" ||
		a.Usage.CostUSD.Total == nil || *a.Usage.CostUSD.Total != 0 {
		t.Errorf("repair usage = %+v", a)
	}
	if a := agents[2]; a.Provider != "codex" || a.Model != "gpt" || a.Role != "review" || a.Usage.Steps != 1 ||
		a.Usage.CostUSD.Total != nil || a.Usage.CostUSD.Eligible != 1 {
		t.Errorf("unfinished task review usage = %+v", a)
	}
}

func writeDailyRun(t *testing.T, s *Store, r RunSummary) {
	t.Helper()
	if _, err := s.StartRun(r, r.StartedAt); err != nil {
		t.Fatal(err)
	}
}

func TestDailyRetainsNewestDaysWithData(t *testing.T) {
	s, _ := openTest(t)
	days := 200
	for i := 0; i < days; i++ {
		at := t0.AddDate(0, 0, i*2)
		writeDailyRun(t, s, RunSummary{
			StartedAt: at, Status: StatusSucceeded,
			Steps: []Step{{Provider: "claude", FinishedAt: &at}},
		})
	}
	w := openDailyWriter(t, s, func() time.Time { return t0.AddDate(0, 0, days*2) }, nil)
	closeWriter(t, w)
	daily := mustReadDaily(t, s)
	if len(daily.Days) != 90 {
		t.Fatalf("days = %d, want 90", len(daily.Days))
	}
	for i, day := range daily.Days {
		want := t0.AddDate(0, 0, 2*(days-90+i)).Format(DayLayout)
		if day.Day != want || len(day.AgentUsage) != 1 || day.AgentUsage[0].Usage.Steps != 1 {
			t.Errorf("day %d = %+v, want %s with one agent step", i, day, want)
		}
	}
	if ids, err := s.RunIDs(); err != nil || len(ids) != days {
		t.Fatalf("run records = %d, %v, want %d", len(ids), err, days)
	}
}

func TestDailyIncompleteAfterRollback(t *testing.T) {
	tuesday := time.Date(2026, 12, 22, 23, 58, 0, 0, time.UTC)
	for _, tt := range []struct {
		name       string
		heartbeat  time.Time
		incomplete []string
	}{
		{"older version worked through Thursday", tuesday.AddDate(0, 0, 2), []string{"2026-12-22", "2026-12-23", "2026-12-24"}},
		{"exactly five minutes", tuesday.Add(5 * time.Minute), nil},
		{"more than five minutes", tuesday.Add(5*time.Minute + time.Nanosecond), []string{"2026-12-22", "2026-12-23"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openTest(t)
			w := openDailyWriter(t, s, func() time.Time { return tuesday }, nil)
			closeWriter(t, w)
			if err := s.WriteState(FactoryState{SchemaVersion: StateSchemaVersion, HeartbeatAt: tt.heartbeat, Status: ProcessStopped}); err != nil {
				t.Fatal(err)
			}
			writeDailyRun(t, s, RunSummary{
				StartedAt: tt.heartbeat, Status: StatusFailed,
				Steps: []Step{{Provider: "codex", FinishedAt: &tt.heartbeat, CostUSD: ptr(1.0)}},
			})
			friday := tuesday.AddDate(0, 0, 3)
			w = openDailyWriter(t, s, func() time.Time { return friday }, nil)
			closeWriter(t, w)

			var incomplete []string
			var rebuilt bool
			for _, day := range mustReadDaily(t, s).Days {
				if day.Incomplete {
					incomplete = append(incomplete, day.Day)
				}
				if day.Day == tt.heartbeat.Format(DayLayout) {
					rebuilt = len(day.AgentUsage) == 1 && day.AgentUsage[0].Usage.Steps == 1 && len(day.LimitUse) == 0
				}
			}
			if !slices.Equal(incomplete, tt.incomplete) || !rebuilt {
				t.Fatalf("incomplete days = %v, want %v, usage rebuilt = %v", incomplete, tt.incomplete, rebuilt)
			}
		})
	}
}

func TestDailyDamagedAndNewerFiles(t *testing.T) {
	for _, tt := range []struct {
		name     string
		contents string
		warning  string
	}{
		{"damaged", `{"schema_version":1,"days":[`, "decode daily records"},
		{"invalid fields", `{"schema_version":1,"days":[]}`, "invalid daily records"},
		{"newer", `{"schema_version":2,"days":{"different":"shape"}}`, "unsupported daily records schema version 2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openTest(t)
			if err := os.WriteFile(s.DailyPath(), []byte(tt.contents), FilePerm); err != nil {
				t.Fatal(err)
			}
			writeDailyRun(t, s, RunSummary{StartedAt: t0, Status: StatusSucceeded, Steps: []Step{{Provider: "claude", FinishedAt: &t0}}})
			limits := []ProviderLimits{observedLimits("claude", 1, usedLimits("", usedWindow(LimitWindowWeekly, 70)))}
			if err := s.WriteLimits(limits); err != nil {
				t.Fatal(err)
			}
			ws := &warnings{}
			w := openDailyWriter(t, s, clockAt(3), ws.add)
			recordLimits(t, w, "claude", 2, usedLimits("", usedWindow(LimitWindowWeekly, 75)))
			closeWriter(t, w)
			if ws.matching(tt.warning) != 1 {
				t.Fatalf("warnings = %v, want %q", ws.list, tt.warning)
			}
			if tt.name == "newer" {
				raw, err := os.ReadFile(s.DailyPath())
				if err != nil || string(raw) != tt.contents {
					t.Fatalf("newer file = %q, %v, want %q", raw, err, tt.contents)
				}
			} else {
				days := mustReadDaily(t, s).Days
				want := []DailyLimitUse{{LimitKey{"claude", "", LimitWindowWeekly}, 1, nil}}
				if len(days) != 1 || len(days[0].AgentUsage) != 1 || !reflect.DeepEqual(days[0].LimitUse, want) {
					t.Fatalf("replacement daily records = %+v, limits = %v", days, describeDailyLimits(days))
				}
			}
			if st, err := s.ReadState(); err != nil || st.Status != ProcessStopped {
				t.Fatalf("stopped state = %+v, %v", st, err)
			}
		})
	}
}

func TestDailySharedReadSizeAndSchema(t *testing.T) {
	s, _ := openTest(t)
	contents := fmt.Sprintf(`{"schema_version":%d,"written_at":%q,"days":[],"future_optional_field":true}`,
		DailySchemaVersion, t0.Format(time.RFC3339))
	raw := []byte(contents + strings.Repeat(" ", MaxDailyFileSize-len(contents)))
	if err := os.WriteFile(s.DailyPath(), raw, FilePerm); err != nil {
		t.Fatal(err)
	}
	if f := mustReadDaily(t, s); !f.WrittenAt.Equal(t0) {
		t.Fatalf("written at = %v, want %v", f.WrittenAt, t0)
	}
	if err := os.WriteFile(s.DailyPath(), append(raw, ' '), FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDaily(s.DailyPath()); err == nil || !strings.Contains(err.Error(), "file exceeds size limit") {
		t.Fatalf("reading oversized file = %v", err)
	}
}

func TestDailyConcurrentReader(t *testing.T) {
	s, _ := openTest(t)
	write := func(at time.Time) {
		t.Helper()
		if err := s.WriteDaily(DailyFile{SchemaVersion: DailySchemaVersion, WrittenAt: at, Days: []DailyRecord{}}); err != nil {
			t.Fatal(err)
		}
	}
	write(t0)
	old, err := openResumeFile(s.DailyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()

	second := t0.Add(time.Minute)
	write(second)
	if current := mustReadDaily(t, s); !current.WrittenAt.Equal(second) {
		t.Fatalf("reader sees %v, want replacement %v", current.WrittenAt, second)
	}
	raw, err := io.ReadAll(old)
	if err != nil {
		t.Fatal(err)
	}
	if file, err := decodeDaily(raw); err != nil || !file.WrittenAt.Equal(t0) {
		t.Fatalf("open reader sees %s, %v, want the original daily file", raw, err)
	}
}
