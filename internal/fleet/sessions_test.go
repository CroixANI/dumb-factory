package fleet

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func sessionRecord(provider, id string, input int64) store.SessionRecord {
	return store.SessionRecord{
		Version:    store.SessionRecordVersion,
		Provider:   provider,
		SessionID:  id,
		Category:   "coding",
		Tasks:      []string{"task"},
		Repository: "o/r",
		RecordedAt: now,
		Usage: []store.SessionUsage{{
			Day:           today,
			Model:         "model-a",
			SessionTokens: store.SessionTokens{InputTokens: &input},
			CostUSD:       ptr(0.5),
		}},
	}
}

func (d *stateDir) writeSession(name string, record store.SessionRecord) {
	d.t.Helper()
	data, err := store.EncodeSessionRecord(record)
	if err != nil {
		d.t.Fatal(err)
	}
	d.write(store.SessionsDirName+"/"+name, string(data))
}

func (d *stateDir) sessionReader() *SessionReader {
	return NewSessionReader(d.root, Options{})
}

func scanSessions(t *testing.T, r *SessionReader) SessionRecords {
	t.Helper()
	got, err := r.Scan()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sessionIDs(records SessionRecords) []string {
	ids := []string{}
	for _, record := range records.Records {
		ids = append(ids, record.Provider+"-"+record.SessionID)
	}
	return ids
}

func fileTree(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil {
			entries = append(entries, path+" "+info.Mode().String()+" "+info.ModTime().String()+" "+fmt.Sprint(info.Size()))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestSessionsWithoutRecords(t *testing.T) {
	d := newStateDir(t)
	r := d.sessionReader()
	if got := scanSessions(t, r); len(got.Records) != 0 || got.Omitted != 0 {
		t.Fatalf("missing state directory: %+v", got)
	}
	d.writeState("o/r", runningState("o/r"))
	if got := scanSessions(t, r); len(got.Records) != 0 || got.Omitted != 0 {
		t.Fatalf("missing session directory: %+v", got)
	}
	if _, err := os.Stat(d.path(store.SessionsDirName)); !os.IsNotExist(err) {
		t.Fatalf("scan created the session directory: %v", err)
	}
	if err := os.Mkdir(d.path(store.SessionsDirName), store.DirPerm); err != nil {
		t.Fatal(err)
	}
	if got := scanSessions(t, r); len(got.Records) != 0 || got.Omitted != 0 {
		t.Fatalf("empty session directory: %+v", got)
	}
}

func TestSessionsStayApartFromFactories(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("sessions/example")
	d.writeSession("claude-a.json", sessionRecord(store.SessionProviderClaude, "a", 10))
	d.writeState(store.SessionsDirName+"/decoy", runningState("o/decoy"))
	d.writeStatistics(store.SessionsDirName + "/other")
	factory := fileTree(t, d.path("sessions"))
	d.expect(d.reader(), map[string]State{"sessions/example": StateActive})
	if got := scanStatistics(t, NewStatisticsReader(d.root, Options{})); len(got) != 1 || got[0].Name != "sessions/example" || got[0].Excluded != "" {
		t.Fatalf("statistics = %+v", got)
	}
	if got := scanSessions(t, d.sessionReader()); !reflect.DeepEqual(sessionIDs(got), []string{"claude-a"}) || got.Omitted != 0 {
		t.Fatalf("sessions = %+v", got)
	}
	if err := os.RemoveAll(d.path(store.SessionsDirName)); err != nil {
		t.Fatal(err)
	}
	if after := fileTree(t, d.path("sessions")); !reflect.DeepEqual(factory, after) {
		t.Fatalf("factory files changed:\n%v\n%v", factory, after)
	}
	d.expect(d.reader(), map[string]State{"sessions/example": StateActive})
	if got := scanSessions(t, d.sessionReader()); len(got.Records) != 0 {
		t.Fatalf("sessions after removal = %+v", got)
	}
}

func TestSessionsManyRecords(t *testing.T) {
	d := newStateDir(t)
	var want []string
	for i := 0; i < 300; i++ {
		provider := []string{store.SessionProviderClaude, store.SessionProviderCodex}[i%2]
		id := fmt.Sprintf("s%03d", i)
		d.writeSession(provider+"-"+id+".json", sessionRecord(provider, id, int64(i)))
		want = append(want, provider+"-"+id)
	}
	r := d.sessionReader()
	got := scanSessions(t, r)
	slices.Sort(want)
	if !reflect.DeepEqual(sessionIDs(got), want) || got.Omitted != 0 {
		t.Fatalf("records = %v, omitted %d", sessionIDs(got), got.Omitted)
	}
	if first := got.Records[0]; !reflect.DeepEqual(first, sessionRecord(store.SessionProviderClaude, "s000", 0)) {
		t.Fatalf("first record = %+v", first)
	}
	*got.Records[0].Usage[0].InputTokens = 99
	got.Records[0].Tasks[0] = "changed"
	again := scanSessions(t, r)
	if *again.Records[0].Usage[0].InputTokens != 0 || again.Records[0].Tasks[0] != "task" {
		t.Fatal("published records share memory with the reader")
	}
	path := d.path(store.SessionsDirName, "claude-s000.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat(" ", int(info.Size()))), store.FilePerm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if unchanged := scanSessions(t, r); len(unchanged.Records) != 300 || unchanged.Omitted != 0 {
		t.Fatalf("reread an unchanged file: %d records, omitted %d", len(unchanged.Records), unchanged.Omitted)
	}
	if err := os.Remove(filepath.Join(d.path(store.SessionsDirName), "codex-s299.json")); err != nil {
		t.Fatal(err)
	}
	if fresh := scanSessions(t, d.sessionReader()); len(fresh.Records) != 298 || fresh.Omitted != 1 {
		t.Fatalf("fresh reader: %d records, omitted %d", len(fresh.Records), fresh.Omitted)
	}
}

func TestSessionsSkipUnusableRecords(t *testing.T) {
	d := newStateDir(t)
	d.writeSession("claude-a.json", sessionRecord(store.SessionProviderClaude, "a", 1))
	d.write(store.SessionsDirName+"/claude-b.json", "{")
	d.write(store.SessionsDirName+"/codex-c.json", `{"version":2,"provider":"codex","session_id":"c"}`)
	d.writeSession("codex-d.json", sessionRecord(store.SessionProviderCodex, "other", 1))
	d.writeSession("codex-e.json", sessionRecord(store.SessionProviderClaude, "e", 1))
	d.write(store.SessionsDirName+"/claude-f.json", strings.Repeat(" ", store.MaxSessionRecordFileSize+1))
	d.write(store.SessionsDirName+"/gemini-g.json", "{}")
	d.write(store.SessionsDirName+"/claude-h.json/x", "")
	d.write(store.SessionsDirName+"/claude-a.lock", "")
	d.write(store.SessionsDirName+"/.claude-a.json.tmp-1", "{")
	d.write(store.SessionsDirName+"/notes.txt", "{")
	r := d.sessionReader()
	got := scanSessions(t, r)
	if !reflect.DeepEqual(sessionIDs(got), []string{"claude-a"}) || got.Omitted != 7 {
		t.Fatalf("records = %v, omitted %d", sessionIDs(got), got.Omitted)
	}
	d.writeSession("claude-b.json", sessionRecord(store.SessionProviderClaude, "b", 2))
	if err := os.Remove(d.path(store.SessionsDirName, "codex-c.json")); err != nil {
		t.Fatal(err)
	}
	got = scanSessions(t, r)
	if !reflect.DeepEqual(sessionIDs(got), []string{"claude-a", "claude-b"}) || got.Omitted != 5 {
		t.Fatalf("after repair: records = %v, omitted %d", sessionIDs(got), got.Omitted)
	}
	if err := os.Remove(d.path(store.SessionsDirName, "gemini-g.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(d.path(store.SessionsDirName, "codex-d.json"), d.path(store.SessionsDirName, "codex-d.bak")); err != nil {
		t.Fatal(err)
	}
	got = scanSessions(t, r)
	if !reflect.DeepEqual(sessionIDs(got), []string{"claude-a", "claude-b"}) || got.Omitted != 3 {
		t.Fatalf("after removal: records = %v, omitted %d", sessionIDs(got), got.Omitted)
	}
}

func TestSessionsAtomicReplacement(t *testing.T) {
	d := newStateDir(t)
	lock, err := store.AcquireSessionLock(d.root, store.SessionProviderCodex, "root")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lock.Release(); err != nil {
			t.Error(err)
		}
	}()
	if err := lock.Replace(sessionRecord(store.SessionProviderCodex, "root", 0)); err != nil {
		t.Fatal(err)
	}
	r := d.sessionReader()
	const replacements = 200
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 1; i <= replacements; i++ {
			if err := lock.Replace(sessionRecord(store.SessionProviderCodex, "root", int64(i))); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	var last int64
	for scanning := true; scanning; {
		select {
		case <-done:
			scanning = false
		default:
		}
		got, err := r.Scan()
		if err != nil || len(got.Records) != 1 || got.Omitted != 0 {
			t.Errorf("during replacement: %d records, omitted %d, error %v", len(got.Records), got.Omitted, err)
			break
		}
		input := *got.Records[0].Usage[0].InputTokens
		if input < last {
			t.Errorf("read %d after %d", input, last)
			break
		}
		last = input
	}
	<-done
	if t.Failed() {
		return
	}
	if got := scanSessions(t, d.sessionReader()); *got.Records[0].Usage[0].InputTokens != replacements {
		t.Fatalf("final record = %+v", got.Records[0].Usage[0])
	}
}

func TestSessionsScanWritesNothing(t *testing.T) {
	d := newStateDir(t)
	d.writeStatistics("o/r")
	d.writeSession("claude-a.json", sessionRecord(store.SessionProviderClaude, "a", 1))
	d.write(store.SessionsDirName+"/claude-a.lock", "")
	d.write(store.SessionsDirName+"/claude-b.json", "{")
	before := fileTree(t, d.root)
	r := d.sessionReader()
	scanSessions(t, r)
	scanSessions(t, r)
	if after := fileTree(t, d.root); !reflect.DeepEqual(before, after) {
		t.Errorf("scan changed files:\n%v\n%v", before, after)
	}
}

func TestSessionsListingFailure(t *testing.T) {
	d := newStateDir(t)
	d.writeSession("claude-a.json", sessionRecord(store.SessionProviderClaude, "a", 1))
	r := d.sessionReader()
	scanSessions(t, r)
	restore := blockListing(t, d.path(store.SessionsDirName))
	for scan, want := range []int{1, 0, 0} {
		got, err := r.Scan()
		if err == nil || len(got.Records) != want {
			t.Errorf("failed scan %d = %d records, error %v; want %d", scan+1, len(got.Records), err, want)
		}
	}
	restore()
	if got := scanSessions(t, r); len(got.Records) != 1 {
		t.Errorf("after recovery = %+v", got)
	}
}

func TestSessionsRunPublishesUntilCanceled(t *testing.T) {
	d := newStateDir(t)
	r := NewSessionReader(d.root, Options{Interval: time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var published []int
	r.Run(ctx, func(records SessionRecords) {
		published = append(published, len(records.Records))
		switch len(published) {
		case 1:
			d.writeSession("codex-a.json", sessionRecord(store.SessionProviderCodex, "a", 1))
		case 2:
			cancel()
		}
	})
	if want := []int{0, 1}; !reflect.DeepEqual(published, want) {
		t.Errorf("published records = %v, want %v", published, want)
	}
}
