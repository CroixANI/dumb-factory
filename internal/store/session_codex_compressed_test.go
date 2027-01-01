package store

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var zstdTestMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

func compressCodexTestLog(t *testing.T, plain, dir string, keepPlain bool) string {
	t.Helper()
	if dir == "" {
		dir = filepath.Dir(plain)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, filepath.Base(plain)+codexCompressedSuffix)
	if err := os.WriteFile(path, append(append([]byte{}, zstdTestMagic...), privateSessionText...), 0o600); err != nil {
		t.Fatal(err)
	}
	if !keepPlain {
		if err := os.Remove(plain); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func codexTestRoot(calls ...codexTestCall) codexTestSession {
	return codexTestSession{dir: codexTestActive, started: "09-00-00", id: "root", cwd: "/work/a", calls: calls}
}

func codexTestChild() codexTestSession {
	return codexTestSession{dir: codexTestArchived, started: "09-05-00", id: "child", parent: "root", cwd: "/work/a", calls: []codexTestCall{
		codexTestCallAt("child", "r-child", 2, 40, 40),
	}}
}

func TestReadCodexSessionUsagePrefersPlainCopies(t *testing.T) {
	home := t.TempDir()
	root := writeCodexTestSession(t, home, codexTestRoot(codexTestCallAt("root", "r-root", 1, 100, 100)))
	child := writeCodexTestSession(t, home, codexTestChild())
	compressCodexTestLog(t, child, "", true)
	compressCodexTestLog(t, root, filepath.Join(home, codexTestArchived), true)
	logs, err := ListCodexLogs(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.Paths) != 2 || len(logs.Compressed) != 0 {
		t.Fatalf("logs = %q, compressed %q, want only the two plain copies", logs.Paths, logs.Compressed)
	}
	for _, start := range []string{"root", "child"} {
		wantCodexTestUsage(t, readCodexTestUsage(t, home, start), "root", 140, false)
	}
}

func TestReadCodexSessionUsageMarksCompressedLogsAfterTheRoot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		other   codexTestSession
		input   int64
		partial bool
	}{
		{"older unrelated log", codexTestSession{dir: codexTestArchived, started: "08-59-59", id: "older"}, 100, false},
		{"log started with the root", codexTestSession{dir: codexTestArchived, started: "09-00-00", id: "same"}, 100, true},
		{"newer unrelated log", codexTestSession{dir: codexTestActive, started: "09-30-00", id: "newer"}, 100, true},
		{"compressed subagent", codexTestChild(), 100, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := writeCodexTestHome(t, codexTestRoot(codexTestCallAt("root", "r-root", 1, 100, 100)))
			compressCodexTestLog(t, writeCodexTestSession(t, home, tc.other), "", false)
			wantCodexTestUsage(t, readCodexTestUsage(t, home, "root"), "root", tc.input, tc.partial)
		})
	}
}

func TestReadCodexSessionUsageFailsForCompressedChain(t *testing.T) {
	for _, tc := range []struct {
		name, start, compressed string
	}{
		{"compressed root", "root", "root"},
		{"plain subagent of a compressed root", "child", "root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			logs := map[string]string{
				"root":  writeCodexTestSession(t, home, codexTestRoot(codexTestCallAt("root", "r-root", 1, 100, 100))),
				"child": writeCodexTestSession(t, home, codexTestChild()),
			}
			compressCodexTestLog(t, logs[tc.compressed], "", false)
			_, err := ReadCodexSessionUsage(home, tc.start, allowCodexTestFolder)
			if !errors.Is(err, ErrCompressedCodexLog) {
				t.Fatalf("error %v, want %v", err, ErrCompressedCodexLog)
			}
			if strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("error reveals log contents: %v", err)
			}
		})
	}
}

func TestCodexCompressionAfterRecordingKeepsEarlierUsage(t *testing.T) {
	home := t.TempDir()
	rootCall := codexTestCallAt("root", "r-root", 1, 100, 100)
	writeCodexTestSession(t, home, codexTestRoot(rootCall))
	child := writeCodexTestSession(t, home, codexTestChild())
	l := mustAcquireSession(t, t.TempDir(), SessionProviderCodex, "root")
	record := func(at time.Duration) SessionRecordResult {
		t.Helper()
		usage := readCodexTestUsage(t, home, "root")
		return mustRecordSession(t, l, SessionReading{
			Category:   "coding",
			RecordedAt: repeatRecordedAt.Add(at),
			Partial:    usage.Partial,
			Usage:      usage.Usage,
		})
	}
	first := record(0)
	if first.Record.Partial || codexInputTotal(first.Record.Usage) != 140 {
		t.Fatalf("first record = %d tokens, partial %t", codexInputTotal(first.Record.Usage), first.Record.Partial)
	}
	compressCodexTestLog(t, child, "", false)
	kept := record(time.Hour)
	if !kept.KeptEarlierUsage || !kept.Record.Partial || !reflect.DeepEqual(kept.Record.Usage, first.Record.Usage) {
		t.Fatalf("record after compression = %#v, kept %t", kept.Record, kept.KeptEarlierUsage)
	}
	writeCodexTestSession(t, home, codexTestRoot(rootCall, codexTestCallAt("root", "r-later", 3, 60, 160)))
	grown := record(2 * time.Hour)
	if grown.KeptEarlierUsage || !grown.Record.Partial || codexInputTotal(grown.Record.Usage) != 160 {
		t.Fatalf("record after more root usage = %d tokens, partial %t, kept %t",
			codexInputTotal(grown.Record.Usage), grown.Record.Partial, grown.KeptEarlierUsage)
	}
}

func TestListCodexFolderSessionsWarnsAboutUnidentifiableLogs(t *testing.T) {
	home := writeCodexTestHome(t,
		codexTestSession{dir: codexTestActive, started: "09-00-00", id: "a-root", cwd: "/work/a"},
		codexTestSession{dir: codexTestActive, started: "09-01-00", id: "b-child", parent: "a-root", cwd: "/work/a"},
		codexTestSession{dir: codexTestArchived, started: "09-02-00", id: "c-elsewhere", cwd: "/work/b"},
		codexTestSession{dir: codexTestArchived, started: "09-03-00", id: "d-fork", fork: "x-original", cwd: "/work/a"},
		codexTestSession{dir: codexTestActive, started: "09-04-00", id: "e-subfolder", cwd: "/work/a/sub"},
	)
	inFolder := func(folder string) bool { return folder == "/work/a" }
	clean, err := ListCodexFolderSessions(home, inFolder)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a-root", "d-fork"}; !reflect.DeepEqual(clean.RootIDs, want) || clean.MayMissSessions() {
		t.Fatalf("folder sessions = %+v, want roots %q and no warning", clean, want)
	}
	copied := writeCodexTestSession(t, home, codexTestSession{dir: codexTestActive, started: "09-05-00", id: "f-copy", cwd: "/work/a"})
	compressCodexTestLog(t, copied, filepath.Join(home, codexTestArchived), true)
	packed := writeCodexTestSession(t, home, codexTestSession{dir: codexTestActive, started: "09-06-00", id: "g-packed", cwd: "/work/a"})
	compressCodexTestLog(t, packed, "", false)
	writeCodexTestSession(t, home, codexTestSession{dir: codexTestArchived, started: "09-07-00", id: "h-damaged", head: "{damaged"})
	writeCodexTestSession(t, home, codexTestSession{dir: codexTestArchived, started: "09-08-00", id: "i-mismatch",
		head: `{"type":"session_meta","payload":{"id":"other","cwd":"/work/a","source":"cli"}}`})
	found, err := ListCodexFolderSessions(home, inFolder)
	if err != nil {
		t.Fatal(err)
	}
	want := CodexFolderSessions{RootIDs: []string{"a-root", "d-fork", "f-copy"}, Unidentified: 3}
	if !reflect.DeepEqual(found, want) || !found.MayMissSessions() {
		t.Fatalf("folder sessions = %+v, want %+v with a warning", found, want)
	}
	if !(CodexFolderSessions{UnreadableDirs: 1}).MayMissSessions() {
		t.Fatal("an unreadable directory did not warn about missing sessions")
	}
}

func TestListCodexFolderSessionsWarnsAboutRootsWithoutFolder(t *testing.T) {
	for name, meta := range map[string]string{
		"missing": `{"id":"b-nowhere","source":"cli"}`,
		"null":    `{"id":"b-nowhere","cwd":null,"source":"cli"}`,
		"empty":   `{"id":"b-nowhere","cwd":"","source":"cli"}`,
	} {
		t.Run(name, func(t *testing.T) {
			home := writeCodexTestHome(t,
				codexTestSession{dir: codexTestActive, started: "09-00-00", id: "a-root", cwd: "/work/a"},
				codexTestSession{dir: codexTestActive, started: "09-01-00", id: "c-child", parent: "a-root"},
				codexTestSession{dir: codexTestArchived, started: "09-02-00", id: "b-nowhere",
					head: `{"type":"session_meta","payload":` + meta + `}`},
			)
			found, err := ListCodexFolderSessions(home, func(folder string) bool { return folder == "/work/a" })
			if err != nil {
				t.Fatal(err)
			}
			want := CodexFolderSessions{RootIDs: []string{"a-root"}, Unidentified: 1}
			if !reflect.DeepEqual(found, want) || !found.MayMissSessions() {
				t.Fatalf("folder sessions = %+v, want %+v with a warning", found, want)
			}
		})
	}
}
