package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const (
	codexTestActive   = "sessions/2027/01/01"
	codexTestArchived = "archived_sessions"
)

type codexTestSession struct {
	dir, started     string
	id, parent, fork string
	cwd, head        string
	calls            []codexTestCall
}

func writeCodexTestSession(t *testing.T, home string, s codexTestSession) string {
	t.Helper()
	head := s.head
	if head == "" {
		payload := map[string]any{"id": s.id, "cwd": s.cwd, "originator": "synthetic", "source": "cli"}
		if s.parent != "" {
			payload["source"] = map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": s.parent, "depth": 1}}}
		}
		if s.fork != "" {
			payload["forked_from_id"] = s.fork
		}
		data, err := json.Marshal(map[string]any{"timestamp": "2027-01-01T09:00:00Z", "type": "session_meta", "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		head = string(data)
	}
	lines := []string{head, `{"type":"response_item","payload":{"text":"` + privateSessionText + `"}}`}
	for _, call := range s.calls {
		lines = append(lines, codexTestLine(t, call))
	}
	dir := filepath.Join(home, filepath.FromSlash(s.dir))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2027-01-01T"+s.started+"-"+s.id+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeCodexTestHome(t *testing.T, sessions ...codexTestSession) string {
	t.Helper()
	home := t.TempDir()
	for _, s := range sessions {
		writeCodexTestSession(t, home, s)
	}
	return home
}

func allowCodexTestFolder(string) error { return nil }

func readCodexTestUsage(t *testing.T, home, id string) CodexSessionUsage {
	t.Helper()
	usage, err := ReadCodexSessionUsage(home, id, allowCodexTestFolder)
	if err != nil {
		t.Fatalf("ReadCodexSessionUsage(%s): %v", id, err)
	}
	return usage
}

func wantCodexTestUsage(t *testing.T, usage CodexSessionUsage, root string, input int64, partial bool) {
	t.Helper()
	if usage.RootID != root {
		t.Errorf("root = %q, want %q", usage.RootID, root)
	}
	if got := codexInputTotal(usage.Usage); got != input {
		t.Errorf("input = %d, want %d", got, input)
	}
	if usage.Partial != partial {
		t.Errorf("partial = %t, want %t", usage.Partial, partial)
	}
}

func TestCodexHome(t *testing.T) {
	base := t.TempDir()
	noHome := func() (string, error) { return "", errors.New("no home") }
	home, err := CodexHome(func(string) string { return filepath.Join(base, "custom") + string(filepath.Separator) }, noHome)
	if err != nil || home != filepath.Join(base, "custom") {
		t.Fatalf("CodexHome with %s = %q, %v", codexHomeVariable, home, err)
	}
	if _, err := CodexHome(func(string) string { return "relative" }, noHome); !errors.Is(err, ErrRelativeCodexHome) {
		t.Fatalf("relative %s: %v", codexHomeVariable, err)
	}
	unset := func(string) string { return "" }
	home, err = CodexHome(unset, func() (string, error) { return base, nil })
	if err != nil || home != filepath.Join(base, ".codex") {
		t.Fatalf("default home = %q, %v", home, err)
	}
	if _, err := CodexHome(unset, noHome); err == nil {
		t.Fatal("CodexHome without a user home succeeded")
	}
}

func TestListCodexLogsFindsActiveAndArchivedLogs(t *testing.T) {
	home := t.TempDir()
	active := writeCodexTestSession(t, home, codexTestSession{dir: codexTestActive, started: "09-00-00", id: "root"})
	archived := writeCodexTestSession(t, home, codexTestSession{dir: codexTestArchived, started: "09-05-00", id: "child", parent: "root"})
	for _, name := range []string{
		"sessions/2027/01/01/notes.jsonl",
		"sessions/2027/01/01/rollout-2027-01-01T09-10-00-zst.jsonl.zst",
		"sessions/2027/01/01/rollout-bad-time-other.jsonl",
		"archived_sessions/rollout-2027-01-01T09-10-00-.jsonl",
		"archived_sessions/rollout-2027-01-01T09-10-00-bad.id.jsonl",
	} {
		path := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(home, codexTestActive, "rollout-2027-01-01T09-20-00-dir.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	logs, err := ListCodexLogs(home)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, path := range []string{archived, active} {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, resolved)
	}
	if !reflect.DeepEqual(logs.Paths, want) || logs.UnreadableDirs != 0 {
		t.Fatalf("logs = %q (%d unreadable), want %q", logs.Paths, logs.UnreadableDirs, want)
	}
	if len(logs.Compressed) != 1 || codexLogID(logs.Compressed[0]) != "zst" {
		t.Fatalf("compressed logs = %q, want the one compressed rollout", logs.Compressed)
	}
	empty, err := ListCodexLogs(filepath.Join(home, "missing"))
	if err != nil || len(empty.Paths) != 0 {
		t.Fatalf("missing home = %v, %v", empty, err)
	}
}

func TestListCodexLogsFollowsLinkedDirectoriesOnly(t *testing.T) {
	store := t.TempDir()
	log := writeCodexTestSession(t, store, codexTestSession{dir: "real", started: "09-00-00", id: "root"})
	home := t.TempDir()
	if err := os.Symlink(filepath.Join(store, "real"), filepath.Join(home, codexActiveLogsDir)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, codexArchivedLogsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(log, filepath.Join(home, codexArchivedLogsDir, "rollout-2027-01-01T09-01-00-linked.jsonl")); err != nil {
		t.Fatal(err)
	}
	logs, err := ListCodexLogs(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.Paths) != 1 || codexLogID(logs.Paths[0]) != "root" {
		t.Fatalf("logs = %q, want only the log in the linked directory", logs.Paths)
	}
}

func TestListCodexLogsCountsUnreadableDirectories(t *testing.T) {
	home := t.TempDir()
	writeCodexTestSession(t, home, codexTestSession{dir: codexTestActive, started: "09-00-00", id: "root", calls: []codexTestCall{codexTestCallAt("root", "r1", 1, 100, 100)}})
	locked := filepath.Join(home, codexActiveLogsDir, "2027", "01", "02")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("directory permissions are not enforced")
	}
	logs, err := ListCodexLogs(home)
	if err != nil || len(logs.Paths) != 1 || logs.UnreadableDirs != 1 {
		t.Fatalf("logs = %+v, %v", logs, err)
	}
	wantCodexTestUsage(t, readCodexTestUsage(t, home, "root"), "root", 100, true)
}

func TestReadCodexSessionUsageChildRepeatsParent(t *testing.T) {
	rootCall := codexTestCallAt("root", "r-root", 1, 100, 100)
	for _, tc := range []struct {
		name   string
		repeat codexTestCall
	}{
		{"under the parent thread", rootCall},
		{"under the child thread", codexTestCallAt("child", "r-root", 1, 100, 100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := writeCodexTestHome(t,
				codexTestSession{dir: codexTestActive, started: "09-00-00", id: "root", calls: []codexTestCall{rootCall}},
				codexTestSession{dir: codexTestArchived, started: "09-01-00", id: "child", parent: "root", calls: []codexTestCall{
					tc.repeat, codexTestCallAt("child", "r-child", 2, 40, 140),
				}},
			)
			for _, start := range []string{"root", "child"} {
				wantCodexTestUsage(t, readCodexTestUsage(t, home, start), "root", 140, false)
			}
		})
	}
}

func TestReadCodexSessionUsageRepeatedCallsAndCompaction(t *testing.T) {
	first := codexTestCallAt("root", "r1", 1, 100, 100)
	compaction := codexTestCallAt("root", "r-compact", 2, 20, 120)
	home := writeCodexTestHome(t,
		codexTestSession{dir: codexTestArchived, started: "09-00-00", id: "root", calls: []codexTestCall{
			first, first, compaction, compaction, codexTestCallAt("root", "r2", 3, 10, 130),
		}},
		codexTestSession{dir: codexTestActive, started: "09-02-00", id: "child", parent: "root", calls: []codexTestCall{
			codexTestCallAt("child", "r-compact", 2, 20, 20), codexTestCallAt("child", "r-child", 4, 5, 25),
		}},
	)
	wantCodexTestUsage(t, readCodexTestUsage(t, home, "root"), "root", 135, false)
}

func TestReadCodexSessionUsageNestedSubagents(t *testing.T) {
	childCall := codexTestCall{at: "2027-01-01T23:50:00Z", thread: "b-child", response: "r-child", model: "gpt-5.5", input: 40, total: 40}
	copied := childCall
	copied.at, copied.thread = "2027-01-02T00:10:00Z", "a-grandchild"
	home := writeCodexTestHome(t,
		codexTestSession{dir: codexTestArchived, started: "09-00-00", id: "root", cwd: "/work/a", calls: []codexTestCall{
			codexTestCallAt("root", "r-root", 1, 100, 100),
		}},
		codexTestSession{dir: codexTestActive, started: "23-45-00", id: "b-child", parent: "root", cwd: "/work/b", calls: []codexTestCall{childCall}},
		codexTestSession{dir: codexTestArchived, started: "23-55-00", id: "a-grandchild", parent: "b-child", calls: []codexTestCall{
			copied, {at: "2027-01-02T00:20:00Z", thread: "a-grandchild", response: "r-grandchild", model: "gpt-5.5-mini", input: 7, total: 47},
		}},
		codexTestSession{dir: codexTestActive, started: "09-30-00", id: "other", calls: []codexTestCall{codexTestCallAt("other", "r-other", 3, 900, 900)}},
	)
	usage := readCodexTestUsage(t, home, "a-grandchild")
	wantCodexTestUsage(t, usage, "root", 147, false)
	got := map[string]int64{}
	for _, u := range usage.Usage {
		got[u.Day+" "+u.Model] += knownCount(u.InputTokens)
	}
	if want := map[string]int64{"2027-01-01 gpt-5.5": 140, "2027-01-02 gpt-5.5-mini": 7}; !reflect.DeepEqual(got, want) {
		t.Fatalf("input by day and model = %v, want %v", got, want)
	}
}

func TestReadCodexSessionUsageForks(t *testing.T) {
	inherited := codexTestCallAt("original", "r-original", 1, 500, 500)
	for _, withOriginal := range []bool{false, true} {
		sessions := []codexTestSession{{dir: codexTestActive, started: "09-10-00", id: "fork", fork: "original", calls: []codexTestCall{
			inherited, codexTestCallAt("fork", "r-fork", 2, 40, 540),
		}}}
		if withOriginal {
			sessions = append(sessions, codexTestSession{dir: codexTestArchived, started: "09-00-00", id: "original", calls: []codexTestCall{inherited}})
		}
		home := writeCodexTestHome(t, sessions...)
		wantCodexTestUsage(t, readCodexTestUsage(t, home, "fork"), "fork", 40, false)
		if withOriginal {
			wantCodexTestUsage(t, readCodexTestUsage(t, home, "original"), "original", 500, false)
		}
	}
}

func TestReadCodexSessionUsageRejectsMalformedForkOrigin(t *testing.T) {
	for _, fork := range []string{"../original", "bad.id", "nested/original", " original"} {
		t.Run(fork, func(t *testing.T) {
			head, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{
				"id": "fork", "cwd": "/work/a", "source": "cli", "forked_from_id": fork, "note": privateSessionText,
			}})
			if err != nil {
				t.Fatal(err)
			}
			home := writeCodexTestHome(t, codexTestSession{dir: codexTestActive, started: "09-10-00", id: "fork", head: string(head), calls: []codexTestCall{
				codexTestCallAt("fork", "r-fork", 2, 40, 540),
			}})
			_, err = ReadCodexSessionUsage(home, "fork", allowCodexTestFolder)
			if !errors.Is(err, errCodexForkOrigin) {
				t.Fatalf("error %v, want %v", err, errCodexForkOrigin)
			}
			if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(err.Error(), "bad.id") {
				t.Fatalf("error reveals log contents: %v", err)
			}
		})
	}
}

func TestReadCodexSessionUsageMarksPossiblyMissingLogs(t *testing.T) {
	root := codexTestSession{dir: codexTestActive, started: "09-00-00", id: "root", calls: []codexTestCall{codexTestCallAt("root", "r-root", 1, 100, 100)}}
	for _, tc := range []struct {
		name    string
		other   codexTestSession
		partial bool
	}{
		{"unreadable log before the root", codexTestSession{dir: codexTestArchived, started: "08-00-00", id: "older", head: "{damaged"}, false},
		{"unreadable log after the root", codexTestSession{dir: codexTestArchived, started: "09-05-00", id: "later", head: "{damaged"}, true},
		{"child without calls", codexTestSession{dir: codexTestArchived, started: "09-05-00", id: "child", parent: "root"}, true},
		{"child with a cut call", codexTestSession{dir: codexTestArchived, started: "09-05-00", id: "child", parent: "root", calls: []codexTestCall{
			codexTestCallAt("child", "r-child", 2, 40, 40), {fields: map[string]any{"response_id": nil}},
		}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := writeCodexTestHome(t, root, tc.other)
			usage := readCodexTestUsage(t, home, "root")
			if usage.Partial != tc.partial {
				t.Errorf("partial = %t, want %t", usage.Partial, tc.partial)
			}
		})
	}
}

func TestReadCodexSessionUsageFailures(t *testing.T) {
	errFactory := errors.New("factory folder")
	home := writeCodexTestHome(t,
		codexTestSession{dir: codexTestActive, started: "09-00-00", id: "silent"},
		codexTestSession{dir: codexTestActive, started: "09-01-00", id: "factory", cwd: "/factory/work", calls: []codexTestCall{codexTestCallAt("factory", "r1", 1, 10, 10)}},
		codexTestSession{dir: codexTestArchived, started: "09-02-00", id: "broken", head: `{"type":"session_meta","payload":{"text":"` + privateSessionText + `"}}`},
	)
	check := func(folder string) error {
		if strings.HasPrefix(folder, "/factory/") {
			return errFactory
		}
		return nil
	}
	for _, tc := range []struct {
		id   string
		want error
	}{
		{"silent", ErrNoCodexCallRecords},
		{"factory", errFactory},
		{"missing", ErrSessionLogNotFound},
		{"broken", errCodexSessionMeta},
	} {
		_, err := ReadCodexSessionUsage(home, tc.id, check)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: error %v, want %v", tc.id, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("%s: error reveals log contents: %v", tc.id, err)
		}
	}
}

func TestReadCodexLogMetaReadsParentAndFork(t *testing.T) {
	home := t.TempDir()
	path := writeCodexTestSession(t, home, codexTestSession{dir: codexTestActive, started: "09-00-00", id: "child", parent: "root", fork: "original", cwd: "/work/a"})
	meta, err := ReadCodexLogMeta(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := (SessionLogMeta{ID: "child", ParentID: "root", ForkedFrom: "original", Folder: "/work/a"}); meta != want {
		t.Fatalf("meta = %+v, want %+v", meta, want)
	}
	review := writeCodexTestSession(t, home, codexTestSession{dir: codexTestActive, started: "09-01-00", id: "review",
		head: `{"type":"session_meta","payload":{"id":"review","cwd":"/work/a","source":{"subagent":"review"}}}`})
	if meta, err := ReadCodexLogMeta(review); err != nil || meta.ParentID != "" {
		t.Fatalf("review meta = %+v, %v", meta, err)
	}
}

func TestReadCodexSessionUsageRejectsMalformedSpawnParent(t *testing.T) {
	root := codexTestSession{dir: codexTestActive, started: "09-00-00", id: "root", calls: []codexTestCall{codexTestCallAt("root", "r-root", 1, 100, 100)}}
	for name, spawn := range map[string]string{
		"numeric parent":      `{"parent_thread_id":7,"depth":1}`,
		"null parent":         `{"parent_thread_id":null,"depth":1}`,
		"missing parent":      `{"depth":1}`,
		"empty parent":        `{"parent_thread_id":""}`,
		"invalid parent":      `{"parent_thread_id":"bad.id"}`,
		"null thread spawn":   `null`,
		"string thread spawn": `"root"`,
	} {
		t.Run(name, func(t *testing.T) {
			head := `{"type":"session_meta","payload":{"id":"child","cwd":"/work/a","source":{"subagent":{"thread_spawn":` + spawn + `}},"note":"` + privateSessionText + `"}}`
			home := writeCodexTestHome(t, root, codexTestSession{dir: codexTestArchived, started: "09-05-00", id: "child", head: head, calls: []codexTestCall{
				codexTestCallAt("child", "r-child", 2, 40, 40),
			}})
			_, err := ReadCodexSessionUsage(home, "child", allowCodexTestFolder)
			if !errors.Is(err, errCodexSpawnParent) {
				t.Fatalf("child: error %v, want %v", err, errCodexSpawnParent)
			}
			if strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("child: error reveals log contents: %v", err)
			}
			wantCodexTestUsage(t, readCodexTestUsage(t, home, "root"), "root", 100, true)
		})
	}
}

func TestReadCodexLogMetaAcceptsSourcesWithoutSpawn(t *testing.T) {
	home := t.TempDir()
	for i, source := range []string{`"cli"`, `"exec"`, `{"subagent":"review"}`, `{"subagent":{"other":"compact"}}`, `null`} {
		id := "session" + strconv.Itoa(i)
		path := writeCodexTestSession(t, home, codexTestSession{dir: codexTestActive, started: "09-0" + strconv.Itoa(i) + "-00", id: id,
			head: `{"type":"session_meta","payload":{"id":"` + id + `","source":` + source + `}}`})
		if meta, err := ReadCodexLogMeta(path); err != nil || meta.ID != id || meta.ParentID != "" {
			t.Errorf("source %s: meta = %+v, %v", source, meta, err)
		}
	}
}
