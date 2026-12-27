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
	d.write("o/locked/factory.lock", "1")
	d.write("state.json", "{}")
	want := map[string]State{"o/r": StateActive, "o/mixed": StateActive}
	snap := d.expect(r, want)
	if snap.Repositories[1].Folder != "/work/o/r" {
		t.Errorf("folder = %q", snap.Repositories[1].Folder)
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
		if repo.State == StateUnknown && !reflect.DeepEqual(repo, Repository{Name: repo.Name, State: StateUnknown}) {
			t.Errorf("unreadable repository has values: %+v", repo)
		}
	}
	if snap.Summary.Active != 1 || snap.Summary.Repositories != 8 || snap.Summary.Cost.MeasuredRepositories != 1 {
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

func TestScanChangesNothing(t *testing.T) {
	d := newStateDir(t)
	d.writeState("o/r", runningState("o/r"))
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
	if after := list(); !reflect.DeepEqual(before, after) {
		t.Errorf("scan changed files:\n%v\n%v", before, after)
	}
}

func TestScanFailureKeepsLastRepositories(t *testing.T) {
	d := newStateDir(t)
	d.writeState("o/r", runningState("o/r"))
	r := d.reader()
	d.expect(r, map[string]State{"o/r": StateActive})
	if err := os.RemoveAll(d.path()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.path(), nil, store.FilePerm); err != nil {
		t.Fatal(err)
	}
	d.now = d.now.Add(2 * SignalTimeout)
	snap, err := r.Scan()
	if err == nil || !reflect.DeepEqual(states(snap), map[string]State{"o/r": StateNoSignal}) {
		t.Errorf("snapshot = %v, error %v", states(snap), err)
	}
}

func TestRunPublishesUntilCanceled(t *testing.T) {
	d := newStateDir(t)
	if err := os.WriteFile(d.path(), nil, store.FilePerm); err != nil {
		t.Fatal(err)
	}
	warnings := make(chan string, 10)
	r := NewReader(d.root, Options{Interval: time.Millisecond, Warn: func(err error) { warnings <- err.Error() }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	published := make(chan int)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx, func(snap *Snapshot) {
			select {
			case published <- len(snap.Repositories):
			case <-ctx.Done():
			}
		})
	}()
	next := func() int {
		t.Helper()
		select {
		case count := <-published:
			return count
		case <-time.After(5 * time.Second):
			t.Fatal("no snapshot published")
			return 0
		}
	}
	for i := 0; i < 3; i++ {
		next()
	}
	if err := os.Remove(d.path()); err != nil {
		t.Fatal(err)
	}
	d.writeState("o/r", runningState("o/r"))
	deadline := time.Now().Add(5 * time.Second)
	for next() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("new repository was not published")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reader did not stop")
	}
	close(warnings)
	var got []string
	for warning := range warnings {
		got = append(got, warning)
	}
	if len(got) != 2 || !strings.Contains(got[0], "incomplete") || !strings.Contains(got[1], "complete again") {
		t.Errorf("warnings = %q, want one per failure and recovery", got)
	}
}
