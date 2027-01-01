package fleet

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

type stateDir struct {
	t    *testing.T
	root string
	now  time.Time
}

func newStateDir(t *testing.T) *stateDir {
	t.Helper()
	return &stateDir{t: t, root: t.TempDir(), now: now}
}

func (d *stateDir) reader() *Reader {
	return NewReader(d.root, Options{Now: func() time.Time { return d.now }})
}

func (d *stateDir) path(elements ...string) string {
	return filepath.Join(append([]string{d.root, store.AppDirName}, elements...)...)
}

func (d *stateDir) write(file, data string) {
	d.t.Helper()
	path := d.path(filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(path), store.DirPerm); err != nil {
		d.t.Fatal(err)
	}
	if err := store.WriteFileAtomic(path, []byte(data)); err != nil {
		d.t.Fatal(err)
	}
}

func (d *stateDir) writeState(directory string, st store.FactoryState) {
	d.t.Helper()
	data, err := json.Marshal(st)
	if err != nil {
		d.t.Fatal(err)
	}
	d.write(directory+"/"+store.StateFileName, string(data))
}

func (d *stateDir) scan(r *Reader) *Snapshot {
	d.t.Helper()
	snap, err := r.Scan()
	if err != nil {
		d.t.Fatal(err)
	}
	return snap
}

func states(snap *Snapshot) map[string]State {
	got := map[string]State{}
	for _, repo := range snap.Repositories {
		got[repo.Name] = repo.State
	}
	return got
}

func (d *stateDir) expect(r *Reader, want map[string]State) *Snapshot {
	d.t.Helper()
	snap := d.scan(r)
	if got := states(snap); !reflect.DeepEqual(got, want) {
		d.t.Fatalf("repositories = %v, want %v", got, want)
	}
	return snap
}

func TestScanFindsRepositoriesOnly(t *testing.T) {
	d := newStateDir(t)
	r := d.reader()
	d.expect(r, map[string]State{})

	d.writeState("o/r", runningState("o/r"))
	d.writeState("o/mixed", runningState("O/Mixed"))
	d.writeState("backup/r", runningState("o/r"))
	d.writeState("backup-007.x/r", runningState("backup-007.x/r"))
	d.writeState("O/Upper", runningState("O/Upper"))
	d.write("logs/20261216-013051-issue-10.log", "log")
	d.write("backup/newer/state.json", `{"schema_version":99,"repository":"o/r"}`)
	d.write("backup/retyped/state.json", `{"schema_version":"99","repository":"o/r"}`)
	d.write("backup/retyped/limits.json", `{"schema_version":1,"provider_limits":[{"provider":"claude","observed_at":"2026-12-27T09:59:00Z","windows":[{"kind":"5h","used_percent":1}]}]}`)
	d.write("o/locked/factory.lock", "1")
	d.write("state.json", "{}")
	want := map[string]State{"o/r": StateActive, "o/mixed": StateActive}
	snap := d.expect(r, want)
	if snap.Repositories[1].Folder != "/work/o/r" || len(snap.Limits) != 0 {
		t.Errorf("folder = %q, limits = %+v", snap.Repositories[1].Folder, snap.Limits)
	}

	d.writeState("new/repo", runningState("new/repo"))
	want["new/repo"] = StateActive
	d.expect(r, want)
	if err := os.RemoveAll(d.path("o")); err != nil {
		t.Fatal(err)
	}
	d.expect(r, map[string]State{"new/repo": StateActive})
	if err := os.RemoveAll(d.path()); err != nil {
		t.Fatal(err)
	}
	d.expect(r, map[string]State{})
}

func TestScanKeepsUnreadableRepositories(t *testing.T) {
	d := newStateDir(t)
	d.writeState("o/good", runningState("o/good"))
	d.write("o/damaged/state.json", `{"schema_version":1,`)
	d.write("o/empty/state.json", "")
	d.write("o/unnamed/state.json", `{"schema_version":1,"status":"running"}`)
	d.write("o/newer/state.json", `{"schema_version":99,"repository":"o/newer","slots":"many"}`)
	d.write("o/retyped/state.json", `{"schema_version":1,"repository":"o/retyped","slots":"many"}`)
	d.write("o/large/state.json", `{"schema_version":1,"repository":"o/large","x":"`+strings.Repeat("a", 1<<20)+`"}`)
	if err := os.MkdirAll(d.path("o", "directory", store.StateFileName), store.DirPerm); err != nil {
		t.Fatal(err)
	}
	snap := d.expect(d.reader(), map[string]State{
		"o/good": StateActive, "o/damaged": StateUnknown, "o/empty": StateUnknown, "o/unnamed": StateUnknown,
		"o/newer": StateUnknown, "o/retyped": StateUnknown, "o/large": StateUnknown, "o/directory": StateUnknown,
	})
	for _, repo := range snap.Repositories {
		if repo.State == StateUnknown && !reflect.DeepEqual(repo, Repository{Name: repo.Name, State: StateUnknown, ReportPath: d.path(filepath.FromSlash(repo.Name), store.ReportFileName)}) {
			t.Errorf("unreadable repository has values: %+v", repo)
		}
	}
	if snap.Summary.Active != 1 || snap.Summary.Repositories != 8 || snap.Summary.Cost.UnmeasuredRepositories != 7 {
		t.Errorf("summary = %+v", snap.Summary)
	}
}

func TestScanRecomputesUnchangedFiles(t *testing.T) {
	d := newStateDir(t)
	d.writeState("o/r", runningState("o/r"))
	r := d.reader()
	d.expect(r, map[string]State{"o/r": StateActive})
	d.now = d.now.Add(2 * SignalTimeout)
	d.expect(r, map[string]State{"o/r": StateNoSignal})
}

func TestScanDecodesOnlyChangedFiles(t *testing.T) {
	d := newStateDir(t)
	modified := now.Add(-time.Minute)
	write := func(folder string, at time.Time) {
		t.Helper()
		st := runningState("o/r")
		st.Folder = folder
		d.writeState("o/r", st)
		if err := os.Chtimes(d.path("o", "r", store.StateFileName), at, at); err != nil {
			t.Fatal(err)
		}
	}
	r := d.reader()
	for _, step := range []struct {
		folder string
		at     time.Time
		want   string
	}{
		{"/one", modified, "/one"},
		{"/two", modified, "/one"},
		{"/two", modified.Add(10 * time.Second), "/two"},
		{"/three", modified.Add(10 * time.Second), "/three"},
	} {
		write(step.folder, step.at)
		if got := d.scan(r).Repositories[0].Folder; got != step.want {
			t.Errorf("folder = %q after writing %q, want %q", got, step.folder, step.want)
		}
	}
}

func TestScanToleratesOneFailedRead(t *testing.T) {
	d := newStateDir(t)
	d.writeState("o/r", runningState("o/r"))
	r := d.reader()
	d.expect(r, map[string]State{"o/r": StateActive})
	path := d.path("o", "r", store.StateFileName)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	d.expect(r, map[string]State{"o/r": StateActive})
	d.expect(r, map[string]State{"o/r": StateUnknown})
	d.expect(r, map[string]State{"o/r": StateUnknown})
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	d.writeState("o/r", runningState("o/r"))
	d.expect(r, map[string]State{"o/r": StateActive})
}

func TestScanDropsTimesOutsideTheCalendar(t *testing.T) {
	for _, moment := range []string{"9999-12-31T23:59:59-01:00", "0000-01-01T00:00:00+01:00"} {
		d := newStateDir(t)
		d.writeState("o/healthy", runningState("o/healthy"))
		d.write("o/broken/state.json", `{"schema_version":1,"repository":"o/broken","status":"running","heartbeat_at":"`+moment+`"}`)
		d.write("o/healthy/limits.json", `{"schema_version":1,"provider_limits":[
			{"provider":"claude","observed_at":"`+moment+`","windows":[{"kind":"5h","used_percent":1}]},
			{"provider":"codex","observed_at":"2026-12-27T09:59:00Z","windows":[{"kind":"5h","used_percent":1,"resets_at":"`+moment+`"}]}]}`)
		snap := d.expect(d.reader(), map[string]State{"o/healthy": StateActive, "o/broken": StateUnknown})
		if len(snap.Limits) != 0 || !snap.Repositories[0].HeartbeatAt.IsZero() {
			t.Errorf("%s reaches the snapshot: %+v", moment, snap)
		}
		if _, err := json.Marshal(snap); err != nil {
			t.Errorf("the snapshot cannot be encoded: %v", err)
		}
	}
}

func TestPauseTimesCanBeEncoded(t *testing.T) {
	for moment, want := range map[string]State{"2026-12-27T09:00:00+24:00": StateActive, "9999-12-31T23:59:59-01:00": StateUnknown} {
		d := newStateDir(t)
		d.writeState("o/healthy", runningState("o/healthy"))
		d.write("o/paused/state.json", `{"schema_version":1,"repository":"o/paused","status":"running","heartbeat_at":"2026-12-27T09:59:59Z","providers":[{"provider":"claude","status":"paused","next_attempt":"`+moment+`"}]}`)
		snap := d.expect(d.reader(), map[string]State{"o/healthy": StateActive, "o/paused": want})
		if _, err := json.Marshal(snap); err != nil {
			t.Errorf("%s: the snapshot cannot be encoded: %v", moment, err)
		}
	}
}

func TestScanReadsLimits(t *testing.T) {
	d := newStateDir(t)
	limits := func(used string) string {
		return `{"schema_version":1,"provider_limits":[{"provider":"claude","observed_at":"2026-12-27T09:59:00Z","windows":[{"kind":"5h","used_percent":` + used + `}]}]}`
	}
	d.writeState("o/r", runningState("o/r"))
	d.writeState("backup/r", runningState("o/r"))
	d.write("backup/r/limits.json", limits("99.5"))
	r := d.reader()
	if got := d.scan(r).Limits; got == nil || len(got) != 0 {
		t.Errorf("limits without a reading = %+v", got)
	}
	d.write("o/r/limits.json", limits("7"))
	got := d.scan(r).Limits
	if len(got) != 1 || got[0].Provider != "claude" || *got[0].Windows[0].UsedPercent != 7 {
		t.Fatalf("limits = %+v", got)
	}
	d.write("o/r/limits.json", "{damaged")
	if snap := d.expect(r, map[string]State{"o/r": StateActive}); len(snap.Limits) != 0 {
		t.Errorf("damaged limits = %+v", snap.Limits)
	}
}

func TestScanDropsUnreadableLimits(t *testing.T) {
	d := newStateDir(t)
	write := func(repository, observed, used string) {
		d.write(repository+"/limits.json", `{"schema_version":1,"provider_limits":[{"provider":"claude","observed_at":"`+observed+`","windows":[{"kind":"5h","used_percent":`+used+`}]}]}`)
	}
	d.writeState("o/newer", runningState("o/newer"))
	d.writeState("o/older", runningState("o/older"))
	write("o/newer", "2026-12-27T09:59:00Z", "80")
	write("o/older", "2026-12-27T09:00:00Z", "10")
	r := d.reader()
	expectUsed := func(want float64) {
		t.Helper()
		limits := d.scan(r).Limits
		if len(limits) != 1 || *limits[0].Windows[0].UsedPercent != want {
			t.Fatalf("limits = %+v, want %v percent used", limits, want)
		}
	}
	expectUsed(80)
	path := d.path("o", "newer", store.LimitsFileName)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	expectUsed(80)
	expectUsed(10)
	expectUsed(10)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write("o/newer", "2026-12-27T09:59:30Z", "85")
	expectUsed(85)
}

func TestScanChangesNothing(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	list := func() []string {
		t.Helper()
		var entries []string
		err := filepath.Walk(d.root, func(path string, info os.FileInfo, err error) error {
			if err == nil {
				entries = append(entries, path+" "+info.Mode().String()+" "+info.ModTime().String())
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}
	before := list()
	d.scan(d.reader())
	scanStatistics(t, NewStatisticsReader(d.root, Options{}))
	if after := list(); !reflect.DeepEqual(before, after) {
		t.Errorf("scan changed files:\n%v\n%v", before, after)
	}
}

func TestScanFailureKeepsRepositoriesOnce(t *testing.T) {
	for _, blocked := range []string{"", "o"} {
		t.Run("blocked "+blocked, func(t *testing.T) {
			d := newStateDir(t)
			d.writeState("o/r", runningState("o/r"))
			d.write("o/r/limits.json", `{"schema_version":1,"provider_limits":[{"provider":"claude","observed_at":"2026-12-27T09:59:00Z","windows":[{"kind":"5h","used_percent":1}]}]}`)
			r := d.reader()
			d.expect(r, map[string]State{"o/r": StateActive})
			restore := blockListing(t, d.path(blocked))
			for scan, want := range []struct {
				state  State
				limits int
			}{{StateActive, 1}, {StateUnknown, 0}, {StateUnknown, 0}} {
				snap, err := r.Scan()
				if err == nil || !reflect.DeepEqual(states(snap), map[string]State{"o/r": want.state}) || len(snap.Limits) != want.limits {
					t.Errorf("failed scan %d = %v with %d limits, error %v; want %+v", scan+1, states(snap), len(snap.Limits), err, want)
				}
			}
			restore()
			if snap := d.expect(r, map[string]State{"o/r": StateActive}); len(snap.Limits) != 1 {
				t.Errorf("limits after recovery = %+v", snap.Limits)
			}
		})
	}
}

func blockListing(t *testing.T, dir string) func() {
	t.Helper()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	restore := func() {
		if err := os.Chmod(dir, store.DirPerm); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("directory permissions do not restrict this user")
	}
	return restore
}

func TestDefaultPollInterval(t *testing.T) {
	if got := NewReader(t.TempDir(), Options{}).opts.Interval; got != 2*time.Second {
		t.Fatalf("default poll interval = %v, want 2s", got)
	}
}

func TestRunPublishesUntilCanceled(t *testing.T) {
	d := newStateDir(t)
	if err := os.WriteFile(d.path(), nil, store.FilePerm); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	r := NewReader(d.root, Options{Interval: time.Millisecond, Warn: func(err error) { warnings = append(warnings, err.Error()) }})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var published []int
	r.Run(ctx, func(snap *Snapshot) {
		published = append(published, len(snap.Repositories))
		switch len(published) {
		case 3:
			if err := os.Remove(d.path()); err != nil {
				t.Error(err)
			}
			d.writeState("o/r", runningState("o/r"))
		case 5:
			cancel()
		}
	})
	if want := []int{0, 0, 0, 1, 1}; !reflect.DeepEqual(published, want) {
		t.Errorf("published repositories = %v, want %v", published, want)
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "incomplete") || !strings.Contains(warnings[1], "complete again") {
		t.Errorf("warnings = %q, want one per failure and recovery", warnings)
	}
}
