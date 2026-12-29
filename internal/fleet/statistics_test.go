package fleet

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func (d *stateDir) writeJSON(path string, value any) {
	d.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		d.t.Fatal(err)
	}
	d.write(path, string(data))
}

func (d *stateDir) writeDaily(name string, at time.Time, confirmed bool) {
	d.t.Helper()
	d.writeJSON(name+"/"+store.DailyFileName, store.DailyFile{
		SchemaVersion: store.DailySchemaVersion, WrittenAt: at, TasksWritten: confirmed,
		Days: []store.DailyRecord{{Day: today}},
	})
}

func (d *stateDir) writeTasks(name, id string) {
	d.t.Helper()
	d.writeJSON(name+"/"+store.TasksFileName, store.TasksFile{
		SchemaVersion: store.TasksSchemaVersion,
		Tasks:         []store.TaskRecord{{CycleID: id, Status: store.TaskSucceeded, EndedAt: now}},
	})
}

func (d *stateDir) writeStatistics(name string) {
	d.t.Helper()
	d.writeState(name, runningState(name))
	d.writeTasks(name, "first")
	d.writeDaily(name, now, true)
}

func blockStatisticsFile(t *testing.T, path string) func() {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func scanStatistics(t *testing.T, r *StatisticsReader) []RepositoryStatistics {
	t.Helper()
	got, err := r.Scan()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func expectStatistics(t *testing.T, r *StatisticsReader, reason StatisticsExclusion, file string) RepositoryStatistics {
	t.Helper()
	got := scanStatistics(t, r)
	if len(got) != 1 || got[0].Name != "o/r" || got[0].Excluded != reason || got[0].File != file {
		t.Fatalf("statistics = %+v, want exclusion %q for %q", got, reason, file)
	}
	row := got[0]
	if reason == "" {
		if len(row.Daily.Days) != 1 || len(row.Tasks.Tasks) != 1 || !row.RecordedUntil.IsZero() {
			t.Fatalf("incomplete pair: %+v", row)
		}
	} else if !reflect.DeepEqual(row.Daily, store.DailyFile{}) || !reflect.DeepEqual(row.Tasks, store.TasksFile{}) {
		t.Fatalf("excluded repository has data: %+v", row)
	}
	return row
}

func TestStatisticsCoverage(t *testing.T) {
	d := newStateDir(t)
	r := NewStatisticsReader(d.root, Options{})
	if got := scanStatistics(t, r); len(got) != 0 {
		t.Fatalf("empty root: %+v", got)
	}
	d.writeStatistics("z/second")
	d.writeStatistics("a/first")
	d.writeState("a/first", runningState("A/First"))
	d.writeState("a/old", runningState("a/old"))
	d.writeState("backup/r", runningState("a/first"))
	d.write("backup/newer/state.json", `{"repository":"o/r","schema_version":99}`)
	d.write("o/locked/factory.lock", "1")
	got := scanStatistics(t, r)
	if len(got) != 3 || got[0].Name != "a/first" || got[1].Name != "a/old" || got[2].Name != "z/second" || got[1].Excluded != StatisticsNoData {
		t.Fatalf("repositories = %+v", got)
	}
	counted := 0
	for _, row := range got {
		if row.Excluded == "" {
			counted++
		}
	}
	if counted != 2 {
		t.Fatalf("counted %d of %d", counted, len(got))
	}
	if err := os.RemoveAll(d.path("z")); err != nil {
		t.Fatal(err)
	}
	if rows := scanStatistics(t, r); !reflect.DeepEqual(rows, got[:2]) {
		t.Fatalf("after removal: %+v", rows)
	}
}

func TestStatisticsForeignDirectoryWithUnreadableState(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	d.writeState("o/r", runningState("other/repo"))
	r := NewStatisticsReader(d.root, Options{})
	expectHidden := func() {
		t.Helper()
		if got := scanStatistics(t, r); len(got) != 0 {
			t.Fatalf("included foreign directory: %+v", got)
		}
	}
	expectHidden()
	path := d.path("o", "r", store.StateFileName)
	if err := os.Truncate(path, store.MaxSharedFileSize+1); err != nil {
		t.Fatal(err)
	}
	expectHidden()
	unblock := blockStatisticsFile(t, path)
	expectHidden()
	unblock()
	d.writeState("o/r", runningState("o/r"))
	expectStatistics(t, r, "", "")
}

func TestStatisticsRollbackAndStop(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	written := now.In(time.FixedZone("west", -2*3600))
	d.writeDaily("o/r", written, true)
	st := runningState("o/r")
	st.HeartbeatAt = now.Add(5 * time.Minute)
	d.writeState("o/r", st)
	r := NewStatisticsReader(d.root, Options{Now: func() time.Time { return now.AddDate(5, 0, 0) }})
	expectStatistics(t, r, "", "")
	st.HeartbeatAt = st.HeartbeatAt.Add(time.Nanosecond)
	d.writeState("o/r", st)
	row := expectStatistics(t, r, StatisticsOutdated, "")
	if row.RecordedUntil != now {
		t.Fatalf("recorded until %v, want %v UTC", row.RecordedUntil, now)
	}
	st.HeartbeatAt = now.AddDate(0, 0, 2)
	st.Status = store.ProcessStopped
	d.writeState("o/r", st)
	expectStatistics(t, r, StatisticsOutdated, "")
	d.writeJSON("o/r/daily.json", store.DailyFile{
		SchemaVersion: store.DailySchemaVersion, WrittenAt: st.HeartbeatAt, TasksWritten: true,
		Days: []store.DailyRecord{{Day: today, Incomplete: true}},
	})
	if !expectStatistics(t, r, "", "").Daily.Days[0].Incomplete {
		t.Fatal("lost incomplete day after restart")
	}
	d.writeDaily("o/r", st.HeartbeatAt, false)
	expectStatistics(t, r, StatisticsTasksFailed, "")
	d.writeDaily("o/r", st.HeartbeatAt, true)
	expectStatistics(t, r, "", "")
}

func TestStatisticsUnusableFiles(t *testing.T) {
	for _, test := range []struct {
		name, file string
		reason     StatisticsExclusion
		size       int64
	}{
		{"missing daily", store.DailyFileName, StatisticsMissing, 0},
		{"missing tasks", store.TasksFileName, StatisticsMissing, 0},
		{"missing state", store.StateFileName, StatisticsMissing, 0},
		{"large daily", store.DailyFileName, StatisticsTooLarge, store.MaxDailyFileSize + 1},
		{"large tasks", store.TasksFileName, StatisticsTooLarge, store.MaxTasksFileSize + 1},
		{"large state", store.StateFileName, StatisticsTooLarge, store.MaxSharedFileSize + 1},
		{"damaged daily", store.DailyFileName, StatisticsDamaged, 0},
		{"damaged tasks", store.TasksFileName, StatisticsDamaged, 0},
		{"damaged state", store.StateFileName, StatisticsDamaged, 0},
		{"newer daily", store.DailyFileName, StatisticsUnsupported, 0},
		{"newer tasks", store.TasksFileName, StatisticsUnsupported, 0},
		{"newer state", store.StateFileName, StatisticsUnsupported, 0},
		{"blocked daily", store.DailyFileName, StatisticsUnreadable, 0},
		{"blocked tasks", store.TasksFileName, StatisticsUnreadable, 0},
		{"blocked state", store.StateFileName, StatisticsUnreadable, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := newStateDir(t)
			d.writeStatistics("o/r")
			overview := d.reader()
			r := NewStatisticsReader(d.root, Options{})
			before := expectStatistics(t, r, "", "")
			d.expect(overview, map[string]State{"o/r": StateActive})
			path := d.path("o", "r", test.file)
			switch test.reason {
			case StatisticsTooLarge:
				if err := os.Truncate(path, test.size); err != nil {
					t.Fatal(err)
				}
			case StatisticsDamaged:
				d.write("o/r/"+test.file, "{")
			case StatisticsUnsupported:
				d.write("o/r/"+test.file, `{"schema_version":99}`)
			default:
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if test.reason == StatisticsUnreadable {
					if err := os.Mkdir(path, store.DirPerm); err != nil {
						t.Fatal(err)
					}
				}
			}
			if test.file == store.DailyFileName {
				d.writeTasks("o/r", "changed")
			} else {
				d.writeDaily("o/r", now.Add(time.Nanosecond), true)
			}
			if got := expectStatistics(t, r, "", ""); !reflect.DeepEqual(got, before) {
				t.Fatalf("did not keep the previous pair: %+v", got)
			}
			for i := 0; i < 2; i++ {
				if test.file != store.StateFileName {
					st := runningState("o/r")
					st.HeartbeatAt = now.Add(-time.Duration(i) * time.Nanosecond)
					st.Folder = "updated"
					d.writeState("o/r", st)
					got := d.expect(overview, map[string]State{"o/r": StateActive})
					if got.Repositories[0].HeartbeatAt != st.HeartbeatAt {
						t.Fatalf("overview stopped updating: %+v", got)
					}
				}
				expectStatistics(t, r, test.reason, test.file)
			}
			if test.reason == StatisticsUnreadable {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			d.writeStatistics("o/r")
			expectStatistics(t, r, "", "")
		})
	}
}

func TestStatisticsNeedHeartbeat(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	st := runningState("o/r")
	st.HeartbeatAt = time.Time{}
	d.writeState("o/r", st)
	expectStatistics(t, NewStatisticsReader(d.root, Options{}), StatisticsDamaged, store.StateFileName)
}

func TestStatisticsReuseUnchangedFiles(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	r := NewStatisticsReader(d.root, Options{})
	setTimes := func(at time.Time) {
		t.Helper()
		for _, file := range []string{store.DailyFileName, store.TasksFileName} {
			if err := os.Chtimes(d.path("o", "r", file), at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	setTimes(now)
	before := expectStatistics(t, r, "", "")
	d.writeDaily("o/r", now.Add(time.Minute), true)
	d.writeTasks("o/r", "other")
	setTimes(now)
	if got := expectStatistics(t, r, "", ""); !reflect.DeepEqual(got, before) {
		t.Fatal("read files with unchanged size and modification time")
	}
	setTimes(now.Add(time.Minute))
	after := expectStatistics(t, r, "", "")
	if after.Tasks.Tasks[0].CycleID != "other" || !after.Daily.WrittenAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("missed changed files: %+v", after)
	}
	if before.Tasks.Tasks[0].CycleID != "first" || before.Daily.WrittenAt != now {
		t.Fatal("published data changed")
	}
}

func TestStatisticsConcurrentReplacement(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	dir := d.path("o", "r")
	rec := readStatistics(dir, "o/r", nil)
	d.writeTasks("o/r", "replacement")
	d.writeDaily("o/r", now.Add(time.Nanosecond), true)
	rec.tasks.read(d.path("o", "r", store.TasksFileName), store.MaxTasksFileSize, store.DecodeTasks)
	rec.checkPair(dir)
	if rec.result.Tasks.Tasks[0].CycleID != "first" || rec.result.Daily.WrittenAt != now {
		t.Fatal("combined old daily records with new tasks")
	}
	rec = readStatistics(dir, "o/r", rec)
	if rec.result.Tasks.Tasks[0].CycleID != "replacement" || rec.result.Daily.WrittenAt != now.Add(time.Nanosecond) {
		t.Fatal("did not recover the new pair")
	}
}

func TestStatisticsRunIndependentOfOverview(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	r := NewStatisticsReader(d.root, Options{Interval: time.Hour})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	published := make(chan []RepositoryStatistics)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx, func(rows []RepositoryStatistics) {
			select {
			case published <- rows:
			case <-ctx.Done():
			}
			<-ctx.Done()
		})
	}()
	select {
	case rows := <-published:
		if len(rows) != 1 || rows[0].Excluded != "" {
			t.Fatalf("published %+v", rows)
		}
	case <-ctx.Done():
		t.Fatal("statistics did not publish")
	}
	d.expect(d.reader(), map[string]State{"o/r": StateActive})
	if ctx.Err() != nil {
		t.Fatal("overview waited for statistics")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("statistics did not stop on cancellation")
	}
}

func TestStatisticsListingFailure(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	r := NewStatisticsReader(d.root, Options{})
	before := expectStatistics(t, r, "", "")
	dir := d.path()
	if err := os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, store.FilePerm); err != nil {
		t.Fatal(err)
	}
	for i, want := range []RepositoryStatistics{before, {Name: "o/r", Excluded: StatisticsUnreadable}} {
		got, err := r.Scan()
		if err == nil || len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Fatalf("failed listing %d: got %+v, error %v, want %+v and an error", i+1, got, err, want)
		}
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+".saved", dir); err != nil {
		t.Fatal(err)
	}
	if got := expectStatistics(t, r, "", ""); !reflect.DeepEqual(got, before) {
		t.Fatalf("did not recover after listing failure: %+v", got)
	}
}

func TestStatisticsConsecutiveFailuresInDifferentFiles(t *testing.T) {
	for _, test := range []struct {
		name    string
		written time.Time
		reason  StatisticsExclusion
	}{
		{"counted", now, ""},
		{"outdated", now.Add(-time.Hour), StatisticsOutdated},
		{"failed task write", now, StatisticsTasksFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := newStateDir(t)
			d.writeStatistics("o/r")
			d.writeDaily("o/r", test.written, test.reason != StatisticsTasksFailed)
			r := NewStatisticsReader(d.root, Options{})
			before := expectStatistics(t, r, test.reason, "")
			if test.reason == StatisticsOutdated && before.RecordedUntil != test.written {
				t.Fatalf("recorded until %v, want %v", before.RecordedUntil, test.written)
			}
			unblock := blockStatisticsFile(t, d.path("o", "r", store.StateFileName))
			if got := expectStatistics(t, r, test.reason, ""); !reflect.DeepEqual(got, before) {
				t.Fatalf("changed after first failure: %+v", got)
			}
			unblock()
			d.writeState("o/r", runningState("o/r"))
			d.write("o/r/daily.json", "{")
			if got := expectStatistics(t, r, StatisticsDamaged, store.DailyFileName); !got.RecordedUntil.IsZero() {
				t.Fatalf("kept cutoff after second failure: %+v", got)
			}
			d.writeDaily("o/r", now, true)
			expectStatistics(t, r, "", "")
		})
	}
}

func TestStatisticsTransientReadFailure(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	r := NewStatisticsReader(d.root, Options{})
	before := expectStatistics(t, r, "", "")
	path := d.path("o", "r", store.TasksFileName)
	for _, id := range []string{"second", "third"} {
		unblock := blockStatisticsFile(t, path)
		if got := expectStatistics(t, r, "", ""); !reflect.DeepEqual(got, before) {
			t.Fatalf("changed during a single failed read: %+v", got)
		}
		unblock()
		d.writeTasks("o/r", id)
		before = expectStatistics(t, r, "", "")
		if before.Tasks.Tasks[0].CycleID != id {
			t.Fatalf("did not recover task %s", id)
		}
	}
}

func TestStatisticsKeepOptionalLimitReadingsPerRepository(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	const data = `{"schema_version":1,"provider_limits":[{"provider":"claude","group":"g","observed_at":"2026-12-27T09:59:00Z","windows":[{"kind":"weekly","used_percent":75,"resets_at":"2026-12-30T21:59:00Z"}]}]}`
	d.write("o/r/limits.json", data)
	reader := NewStatisticsReader(d.root, Options{})
	check := func(want int) {
		t.Helper()
		limits := expectStatistics(t, reader, "", "").Limits
		if len(limits) != want || want > 0 && (limits[0].Group != "g" || limits[0].Windows[0].DurationSeconds != store.LimitWindowWeeklySeconds) {
			t.Fatalf("limits = %+v", limits)
		}
	}
	check(1)
	unblock := blockStatisticsFile(t, d.path("o", "r", store.LimitsFileName))
	check(1)
	check(0)
	unblock()
	d.write("o/r/limits.json", data)
	check(1)
	d.write("o/r/limits.json", "{damaged")
	check(0)
}
