package store

import (
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"dumb-factory/internal/atomicfile"
)

const repeatSessionID = "5d1e2f3a-4b5c-4d6e-8f70-81a2b3c4d5e6"

var repeatRecordedAt = time.Date(2027, 1, 3, 12, 0, 0, 0, time.UTC)

func repeatUsage(input, output int64) []SessionUsage {
	return []SessionUsage{
		{Day: "2027-01-03", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(input, output, 0, 0), CostUSD: sessionCost(float64(input+output) / 100)},
	}
}

func repeatReading(category string, input, output int64, at time.Duration) SessionReading {
	return SessionReading{
		Category:   category,
		RecordedAt: repeatRecordedAt.Add(at),
		Usage:      repeatUsage(input, output),
	}
}

func mustRecordSession(t *testing.T, l *SessionLock, reading SessionReading) SessionRecordResult {
	t.Helper()
	result, err := l.Record(reading)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if got := mustReadSessionRecord(t, l.RecordPath()); !reflect.DeepEqual(got, result.Record) {
		t.Fatalf("stored record = %#v, want the returned %#v", got, result.Record)
	}
	return result
}

func recordedSessionBytes(t *testing.T, l *SessionLock) []byte {
	t.Helper()
	data, err := os.ReadFile(l.RecordPath())
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func seedRepeatSession(t *testing.T) *SessionLock {
	t.Helper()
	l := mustAcquireSession(t, t.TempDir(), SessionProviderClaude, repeatSessionID)
	first := repeatReading("coding", 100, 40, 0)
	first.SetTasks = true
	first.Tasks = []string{"https://github.com/example/project/pull/7"}
	first.Repository = "example/project"
	mustRecordSession(t, l, first)
	return l
}

func TestSessionRecordFirstRecordingNeedsCategory(t *testing.T) {
	l := mustAcquireSession(t, t.TempDir(), SessionProviderClaude, repeatSessionID)
	if _, err := l.Record(repeatReading("", 100, 40, 0)); !errors.Is(err, ErrSessionCategoryRequired) {
		t.Fatalf("Record without a category = %v, want ErrSessionCategoryRequired", err)
	}
	if _, err := os.Stat(l.RecordPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record after a refused first recording: %v", err)
	}
	reading := repeatReading("planning", 100, 40, 0)
	reading.SetTasks = true
	reading.Tasks = []string{"release 0.0.13", "https://github.com/example/project/pull/7", "release 0.0.13"}
	got := mustRecordSession(t, l, reading).Record
	want := SessionRecord{
		Version:    SessionRecordVersion,
		Provider:   SessionProviderClaude,
		SessionID:  repeatSessionID,
		Category:   "planning",
		Tasks:      []string{"https://github.com/example/project/pull/7", "release 0.0.13"},
		RecordedAt: repeatRecordedAt,
		Usage:      repeatUsage(100, 40),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("first record = %#v, want %#v", got, want)
	}
}

func TestSessionRecordRepeatedCategories(t *testing.T) {
	l := seedRepeatSession(t)
	kept := mustRecordSession(t, l, repeatReading("", 150, 50, time.Hour))
	if kept.Record.Category != "coding" || kept.KeptEarlierUsage {
		t.Fatalf("repeat without a category = %q, kept earlier usage %v, want coding with new usage", kept.Record.Category, kept.KeptEarlierUsage)
	}
	if !reflect.DeepEqual(kept.Record.Usage, repeatUsage(150, 50)) {
		t.Fatalf("usage after a larger reading = %#v", kept.Record.Usage)
	}
	changed := mustRecordSession(t, l, repeatReading("review", 150, 50, 2*time.Hour))
	if changed.Record.Category != "review" || changed.Record.Partial {
		t.Fatalf("repeat with a category = %q, partial %v, want review and complete", changed.Record.Category, changed.Record.Partial)
	}
	if !reflect.DeepEqual(changed.Record.Tasks, []string{"https://github.com/example/project/pull/7"}) {
		t.Fatalf("tasks after a repeat without labels = %v", changed.Record.Tasks)
	}
}

func TestSessionRecordSmallerReadingKeepsEarlierUsage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		category     string
		setTasks     bool
		tasks        []string
		wantCategory string
		wantTasks    []string
	}{
		{name: "same metadata", wantCategory: "coding", wantTasks: []string{"https://github.com/example/project/pull/7"}},
		{name: "new metadata", category: "review", setTasks: true, tasks: []string{"release 0.0.13", "https://github.com/example/project/pull/9"}, wantCategory: "review", wantTasks: []string{"https://github.com/example/project/pull/9", "release 0.0.13"}},
		{name: "cleared labels", category: "other", setTasks: true, tasks: []string{}, wantCategory: "other", wantTasks: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := seedRepeatSession(t)
			reading := repeatReading(tc.category, 70, 30, time.Hour)
			reading.SetTasks = tc.setTasks
			reading.Tasks = tc.tasks
			result := mustRecordSession(t, l, reading)
			if !result.KeptEarlierUsage {
				t.Fatal("smaller reading did not report the kept earlier usage")
			}
			want := SessionRecord{
				Version:    SessionRecordVersion,
				Provider:   SessionProviderClaude,
				SessionID:  repeatSessionID,
				Category:   tc.wantCategory,
				Tasks:      tc.wantTasks,
				Repository: "example/project",
				RecordedAt: repeatRecordedAt.Add(time.Hour),
				Partial:    true,
				Usage:      repeatUsage(100, 40),
			}
			if !reflect.DeepEqual(result.Record, want) {
				t.Fatalf("record after a smaller reading = %#v, want %#v", result.Record, want)
			}
		})
	}
}

func TestSessionRecordEqualReadingReplacesUsage(t *testing.T) {
	l := seedRepeatSession(t)
	reading := repeatReading("", 90, 50, time.Hour)
	reading.ApproximateDays = true
	result := mustRecordSession(t, l, reading)
	if result.KeptEarlierUsage || result.Record.Partial || !result.Record.ApproximateDays {
		t.Fatalf("equal reading = kept %v, partial %v, approximate %v", result.KeptEarlierUsage, result.Record.Partial, result.Record.ApproximateDays)
	}
	if !reflect.DeepEqual(result.Record.Usage, repeatUsage(90, 50)) {
		t.Fatalf("usage after an equal reading = %#v", result.Record.Usage)
	}
}

func TestSessionRecordWithoutReadableUsageLeavesRecordUnchanged(t *testing.T) {
	l := seedRepeatSession(t)
	before := recordedSessionBytes(t, l)
	for _, usage := range [][]SessionUsage{nil, {}} {
		reading := repeatReading("review", 0, 0, time.Hour)
		reading.SetTasks = true
		reading.Tasks = []string{"release 0.0.13"}
		reading.Repository = "example/other"
		reading.Usage = usage
		if _, err := l.Record(reading); !errors.Is(err, ErrNoSessionUsage) {
			t.Fatalf("Record without usage = %v, want ErrNoSessionUsage", err)
		}
	}
	publishFailure := errors.New("synthetic publish failure")
	l.write = func(path string, data []byte) error {
		return atomicfile.Write(path, data, func(string, string) error { return publishFailure })
	}
	if _, err := l.Record(repeatReading("review", 70, 30, time.Hour)); !errors.Is(err, publishFailure) {
		t.Fatalf("Record with a failed replacement = %v, want the publish failure", err)
	}
	if after := recordedSessionBytes(t, l); string(after) != string(before) {
		t.Fatalf("record changed:\n%s\nwant\n%s", after, before)
	}

	fresh := mustAcquireSession(t, t.TempDir(), SessionProviderCodex, repeatSessionID)
	if _, err := fresh.Record(SessionReading{Category: "coding", RecordedAt: repeatRecordedAt}); !errors.Is(err, ErrNoSessionUsage) {
		t.Fatalf("first Record without usage = %v, want ErrNoSessionUsage", err)
	}
	if _, err := os.Stat(fresh.RecordPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record after a first recording without usage: %v", err)
	}
}

func TestSessionRecordInvalidSmallerReadingLeavesRecordUnchanged(t *testing.T) {
	unmeasured := SessionUsage{Day: "2027-01-03", Model: "claude-opus-5-5"}
	for _, tc := range []struct {
		name  string
		usage []SessionUsage
	}{
		{name: "entirely unmeasured", usage: []SessionUsage{unmeasured}},
		{name: "unmeasured row beside a measured one", usage: append(repeatUsage(70, 30), SessionUsage{Day: "2027-01-04", Model: "claude-opus-5-5"})},
		{name: "unsorted rows", usage: append([]SessionUsage{{Day: "2027-01-04", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 5, 0, 0)}}, repeatUsage(20, 10)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := seedRepeatSession(t)
			before := recordedSessionBytes(t, l)
			reading := repeatReading("review", 0, 0, time.Hour)
			reading.SetTasks = true
			reading.Tasks = []string{"release 0.0.13"}
			reading.Repository = "example/other"
			reading.Partial = true
			reading.Usage = tc.usage
			if _, err := l.Record(reading); !errors.Is(err, ErrInvalidSessionRecord) {
				t.Fatalf("Record with invalid usage = %v, want ErrInvalidSessionRecord", err)
			}
			if after := recordedSessionBytes(t, l); string(after) != string(before) {
				t.Fatalf("record changed:\n%s\nwant\n%s", after, before)
			}
		})
	}
}

func TestSessionRecordRecoversOnLaterCompleteReading(t *testing.T) {
	l := seedRepeatSession(t)
	partial := repeatReading("", 70, 30, time.Hour)
	partial.Partial = true
	if !mustRecordSession(t, l, partial).Record.Partial {
		t.Fatal("smaller partial reading did not mark the record")
	}
	still := mustRecordSession(t, l, repeatReading("", 80, 30, 2*time.Hour))
	if !still.KeptEarlierUsage || !still.Record.Partial {
		t.Fatalf("second smaller reading = kept %v, partial %v, want both", still.KeptEarlierUsage, still.Record.Partial)
	}
	complete := mustRecordSession(t, l, repeatReading("", 120, 60, 3*time.Hour))
	if complete.KeptEarlierUsage || complete.Record.Partial {
		t.Fatalf("complete reading = kept %v, partial %v, want new usage and no mark", complete.KeptEarlierUsage, complete.Record.Partial)
	}
	if !reflect.DeepEqual(complete.Record.Usage, repeatUsage(120, 60)) {
		t.Fatalf("usage after recovery = %#v", complete.Record.Usage)
	}
}

func TestSessionRecordDeletedWorktreeRepository(t *testing.T) {
	l := seedRepeatSession(t)
	if got := mustRecordSession(t, l, repeatReading("", 120, 60, time.Hour)).Record.Repository; got != "example/project" {
		t.Fatalf("repository after a deleted worktree = %q, want the earlier one", got)
	}
	moved := repeatReading("", 130, 60, 2*time.Hour)
	moved.Repository = "example/renamed"
	if got := mustRecordSession(t, l, moved).Record.Repository; got != "example/renamed" {
		t.Fatalf("repository after a readable remote = %q, want example/renamed", got)
	}

	fresh := mustAcquireSession(t, t.TempDir(), SessionProviderClaude, repeatSessionID)
	if got := mustRecordSession(t, fresh, repeatReading("coding", 100, 40, 0)).Record.Repository; got != "" {
		t.Fatalf("first record from a deleted worktree has repository %q", got)
	}
}
