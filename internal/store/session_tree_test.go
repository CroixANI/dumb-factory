package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var errTestFactoryFolder = errors.New("factory folder")

const privateSessionText = "PRIVATE conversation text"

type testSessionLog struct {
	dir    string
	name   string
	id     string
	parent string
	fork   string
	cwd    string
	head   string
}

type testSessionLogs struct {
	t     *testing.T
	root  string
	paths []string
	reads map[string]int
}

func newTestSessionLogs(t *testing.T, logs ...testSessionLog) *testSessionLogs {
	t.Helper()
	s := &testSessionLogs{t: t, root: t.TempDir(), reads: map[string]int{}}
	for _, log := range logs {
		s.add(log)
	}
	return s
}

func (s *testSessionLogs) add(log testSessionLog) string {
	s.t.Helper()
	name := log.name
	if name == "" {
		name = log.id
	}
	dir := filepath.Join(s.root, log.dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	head := log.head
	if head == "" {
		data, err := json.Marshal(map[string]string{"id": log.id, "parent": log.parent, "fork": log.fork, "cwd": log.cwd})
		if err != nil {
			s.t.Fatal(err)
		}
		head = string(data) + "\n"
	}
	body := head + `{"usage":{"input":100},"text":"` + privateSessionText + `"}` + "\n" + "{not json\n"
	path := filepath.Join(dir, name+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		s.t.Fatal(err)
	}
	s.paths = append(s.paths, path)
	return path
}

func (s *testSessionLogs) path(dir, name string) string {
	return filepath.Join(s.root, dir, name+".jsonl")
}

func (s *testSessionLogs) index() SessionLogIndex {
	return SessionLogIndex{
		Paths: s.paths,
		NamedID: func(path string) string {
			return strings.TrimSuffix(filepath.Base(path), ".jsonl")
		},
		ReadMeta: func(path string) (SessionLogMeta, error) {
			s.reads[path]++
			head, err := ReadSessionLogHead(path)
			if err != nil {
				return SessionLogMeta{}, err
			}
			if bytes.Contains(head, []byte(privateSessionText)) {
				s.t.Fatalf("first entry of %s contains later entries", path)
			}
			var entry struct {
				ID     string `json:"id"`
				Parent string `json:"parent"`
				Fork   string `json:"fork"`
				Cwd    string `json:"cwd"`
			}
			if err := json.Unmarshal(head, &entry); err != nil {
				return SessionLogMeta{}, errors.New("unknown first entry")
			}
			return SessionLogMeta{ID: entry.ID, ParentID: entry.Parent, ForkedFrom: entry.Fork, Folder: entry.Cwd}, nil
		},
		CheckFolder: func(folder string) error {
			if strings.HasPrefix(folder, "/factory/") {
				return errTestFactoryFolder
			}
			return nil
		},
	}
}

func (s *testSessionLogs) resolve(id string) (SessionTree, error) {
	return ResolveSessionTree(s.index(), id)
}

func (s *testSessionLogs) wantEachReadOnce() {
	s.t.Helper()
	for _, path := range s.paths {
		if s.reads[path] != 1 {
			s.t.Fatalf("first entry of %s read %d times, want 1", filepath.Base(path), s.reads[path])
		}
	}
}

func sessionTreeIDs(tree SessionTree) (string, []string) {
	var ids []string
	for _, d := range tree.Descendants {
		ids = append(ids, d.ID)
	}
	return tree.Root.ID, ids
}

func wantSessionTree(t *testing.T, tree SessionTree, err error, root string, descendants ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("ResolveSessionTree: %v", err)
	}
	gotRoot, gotDescendants := sessionTreeIDs(tree)
	if gotRoot != root || !slices.Equal(gotDescendants, descendants) {
		t.Fatalf("tree = %s %v, want %s %v", gotRoot, gotDescendants, root, descendants)
	}
}

func TestResolveSessionTreeRootWithoutDescendants(t *testing.T) {
	logs := newTestSessionLogs(t,
		testSessionLog{id: "root", cwd: "/work/a"},
		testSessionLog{id: "other", cwd: "/work/a"},
		testSessionLog{id: "other-child", parent: "other", cwd: "/work/a"},
	)
	tree, err := logs.resolve("root")
	wantSessionTree(t, tree, err, "root")
	if tree.Root.Path != logs.path("", "root") || tree.Root.Folder != "/work/a" || tree.Unresolved != 0 {
		t.Fatalf("root = %+v, unresolved %d", tree.Root, tree.Unresolved)
	}
	logs.wantEachReadOnce()
}

func TestResolveSessionTreeNestedSubagents(t *testing.T) {
	logs := newTestSessionLogs(t,
		testSessionLog{id: "root", cwd: "/work/a"},
		testSessionLog{dir: "root/subagents", id: "child", parent: "root", cwd: "/work/a"},
		testSessionLog{dir: "root/subagents", id: "grandchild", parent: "child", cwd: "/work/a"},
		testSessionLog{dir: "root/subagents", id: "sibling", parent: "root", cwd: "/work/a"},
		testSessionLog{id: "other", cwd: "/work/a"},
		testSessionLog{id: "other-child", parent: "other", cwd: "/work/a"},
	)
	for _, start := range []string{"root", "child", "grandchild"} {
		t.Run(start, func(t *testing.T) {
			tree, err := logs.resolve(start)
			wantSessionTree(t, tree, err, "root", "child", "grandchild", "sibling")
		})
	}
}

func TestResolveSessionTreeSubagentInAnotherFolder(t *testing.T) {
	logs := newTestSessionLogs(t,
		testSessionLog{id: "root", cwd: "/work/a"},
		testSessionLog{id: "child", parent: "root", cwd: "/work/b"},
		testSessionLog{id: "elsewhere", cwd: "/work/b"},
	)
	tree, err := logs.resolve("child")
	wantSessionTree(t, tree, err, "root", "child")
	if tree.Root.Folder != "/work/a" || tree.Descendants[0].Folder != "/work/b" {
		t.Fatalf("folders = %s %s", tree.Root.Folder, tree.Descendants[0].Folder)
	}
}

func TestResolveSessionTreeForks(t *testing.T) {
	tests := []struct {
		name        string
		logs        []testSessionLog
		start       string
		root        string
		descendants []string
		unread      []string
	}{
		{
			name: "fork without parent and with original",
			logs: []testSessionLog{
				{id: "original", cwd: "/work/a"},
				{id: "original-child", parent: "original", cwd: "/work/a"},
				{id: "fork", fork: "original", cwd: "/work/a"},
			},
			start:  "fork",
			root:   "fork",
			unread: []string{"original"},
		},
		{
			name:  "fork without parent or original",
			logs:  []testSessionLog{{id: "fork", fork: "gone", cwd: "/work/a"}},
			start: "fork",
			root:  "fork",
		},
		{
			name: "original ignores its fork",
			logs: []testSessionLog{
				{id: "original", cwd: "/work/a"},
				{id: "fork", fork: "original", cwd: "/work/a"},
			},
			start: "original",
			root:  "original",
		},
		{
			name: "fork with parent",
			logs: []testSessionLog{
				{id: "root", cwd: "/work/a"},
				{id: "original", cwd: "/work/a"},
				{id: "fork", parent: "root", fork: "original", cwd: "/work/a"},
			},
			start:       "fork",
			root:        "root",
			descendants: []string{"fork"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := newTestSessionLogs(t, tt.logs...)
			tree, err := logs.resolve(tt.start)
			wantSessionTree(t, tree, err, tt.root, tt.descendants...)
			for _, name := range tt.unread {
				if reads := logs.reads[logs.path("", name)]; reads != 0 {
					t.Fatalf("first entry of %s read %d times, want 0", name, reads)
				}
			}
		})
	}
}

func TestResolveSessionTreeRejectsUnverifiedAncestry(t *testing.T) {
	tests := []struct {
		name  string
		logs  []testSessionLog
		start string
		want  error
	}{
		{
			name:  "missing start",
			logs:  []testSessionLog{{id: "other"}},
			start: "root",
			want:  ErrSessionLogNotFound,
		},
		{
			name:  "missing parent",
			logs:  []testSessionLog{{id: "child", parent: "gone"}},
			start: "child",
			want:  ErrSessionParentMissing,
		},
		{
			name: "missing grandparent",
			logs: []testSessionLog{
				{id: "child", parent: "middle"},
				{id: "middle", parent: "gone"},
			},
			start: "child",
			want:  ErrSessionParentMissing,
		},
		{
			name:  "own parent",
			logs:  []testSessionLog{{id: "loop", parent: "loop"}},
			start: "loop",
			want:  ErrSessionCycle,
		},
		{
			name: "cycle of three",
			logs: []testSessionLog{
				{id: "a", parent: "b"},
				{id: "b", parent: "c"},
				{id: "c", parent: "a"},
			},
			start: "a",
			want:  ErrSessionCycle,
		},
		{
			name:  "start log names another session",
			logs:  []testSessionLog{{name: "root", id: "other"}},
			start: "root",
			want:  ErrSessionIdentityMismatch,
		},
		{
			name: "parent log names another session",
			logs: []testSessionLog{
				{id: "child", parent: "root"},
				{name: "root", id: "other"},
			},
			start: "child",
			want:  ErrSessionIdentityMismatch,
		},
		{
			name:  "parent with path components",
			logs:  []testSessionLog{{id: "child", parent: "../root"}},
			start: "child",
			want:  ErrSessionIdentityMismatch,
		},
		{
			name: "two logs for the start",
			logs: []testSessionLog{
				{dir: "a", id: "root"},
				{dir: "b", id: "root"},
			},
			start: "root",
			want:  ErrAmbiguousSession,
		},
		{
			name: "two logs for the parent",
			logs: []testSessionLog{
				{id: "child", parent: "root"},
				{dir: "a", id: "root"},
				{dir: "b", id: "root"},
			},
			start: "child",
			want:  ErrAmbiguousSession,
		},
		{
			name: "another log claims the root",
			logs: []testSessionLog{
				{id: "root"},
				{name: "copy", id: "root"},
			},
			start: "root",
			want:  ErrAmbiguousSession,
		},
		{
			name: "descendant log names another session",
			logs: []testSessionLog{
				{id: "root"},
				{name: "child", id: "renamed", parent: "root"},
			},
			start: "root",
			want:  ErrSessionIdentityMismatch,
		},
		{
			name: "descendant with an invalid ID",
			logs: []testSessionLog{
				{id: "root"},
				{name: "bad.id", id: "bad.id", parent: "root"},
			},
			start: "root",
			want:  ErrSessionIdentityMismatch,
		},
		{
			name: "two descendants with one ID",
			logs: []testSessionLog{
				{id: "root"},
				{dir: "a", id: "child", parent: "root"},
				{dir: "b", id: "child", parent: "root"},
			},
			start: "root",
			want:  ErrAmbiguousSession,
		},
		{
			name: "unreadable duplicate of a descendant",
			logs: []testSessionLog{
				{id: "root"},
				{dir: "a", id: "child", parent: "root"},
				{dir: "b", name: "child", head: "\n"},
			},
			start: "root",
			want:  ErrAmbiguousSession,
		},
		{
			name:  "unreadable start",
			logs:  []testSessionLog{{id: "root", head: "\n"}},
			start: "root",
			want:  ErrIncompleteSessionEntry,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree, err := newTestSessionLogs(t, tt.logs...).resolve(tt.start)
			if !errors.Is(err, tt.want) {
				t.Fatalf("ResolveSessionTree = %+v, %v, want %v", tree, err, tt.want)
			}
			if strings.Contains(err.Error(), privateSessionText) {
				t.Fatalf("error reveals log contents: %v", err)
			}
		})
	}
}

func TestResolveSessionTreeIgnoresUnrelatedMismatchesAndCycles(t *testing.T) {
	logs := newTestSessionLogs(t,
		testSessionLog{id: "root", cwd: "/work/a"},
		testSessionLog{id: "child", parent: "root", cwd: "/work/a"},
		testSessionLog{name: "stray", id: "renamed", parent: "other", cwd: "/work/a"},
		testSessionLog{id: "loop-a", parent: "loop-b", cwd: "/work/a"},
		testSessionLog{id: "loop-b", parent: "loop-a", cwd: "/work/a"},
		testSessionLog{name: "unknown", head: "not json\n"},
		testSessionLog{name: "empty", head: "\n"},
	)
	tree, err := logs.resolve("child")
	wantSessionTree(t, tree, err, "root", "child")
	if tree.Unresolved != 2 {
		t.Fatalf("unresolved = %d, want 2", tree.Unresolved)
	}
	logs.wantEachReadOnce()
}

func TestResolveSessionTreeRefusesFactoryFolders(t *testing.T) {
	t.Run("factory root", func(t *testing.T) {
		logs := newTestSessionLogs(t,
			testSessionLog{id: "root", cwd: "/factory/worktrees/issue-1"},
			testSessionLog{id: "child", parent: "root", cwd: "/work/a"},
			testSessionLog{id: "unrelated", cwd: "/work/a"},
		)
		_, err := logs.resolve("child")
		if !errors.Is(err, errTestFactoryFolder) {
			t.Fatalf("ResolveSessionTree = %v, want factory refusal", err)
		}
		if logs.reads[logs.path("", "unrelated")] != 0 {
			t.Fatal("unrelated log read before the factory root was refused")
		}
	})
	t.Run("factory start", func(t *testing.T) {
		logs := newTestSessionLogs(t,
			testSessionLog{id: "root", cwd: "/work/a"},
			testSessionLog{id: "child", parent: "root", cwd: "/factory/worktrees/issue-1"},
		)
		_, err := logs.resolve("child")
		if !errors.Is(err, errTestFactoryFolder) {
			t.Fatalf("ResolveSessionTree = %v, want factory refusal", err)
		}
		if logs.reads[logs.path("", "root")] != 0 {
			t.Fatal("parent log read after the factory session was refused")
		}
	})
}

func TestResolveSessionTreeRejectsInvalidInput(t *testing.T) {
	logs := newTestSessionLogs(t, testSessionLog{id: "root"})
	for _, id := range []string{"", "../root", "a/b", `a\b`, "."} {
		if _, err := logs.resolve(id); err == nil {
			t.Fatalf("ResolveSessionTree(%q) succeeded", id)
		}
	}
	incomplete := logs.index()
	incomplete.CheckFolder = nil
	if _, err := ResolveSessionTree(incomplete, "root"); err == nil {
		t.Fatal("ResolveSessionTree without a folder check succeeded")
	}
	if len(logs.reads) != 0 {
		t.Fatalf("logs read for invalid input: %v", logs.reads)
	}
}

type countingSessionReader struct {
	r    *strings.Reader
	read int
}

func (c *countingSessionReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += n
	return n, err
}

func TestReadSessionLogHeadReadsOnlyTheFirstEntry(t *testing.T) {
	first := `{"id":"root","cwd":"/work/a"}`
	rest := strings.Repeat(privateSessionText, (maxSessionLogHead/len(privateSessionText))+1)
	dir := t.TempDir()
	path := filepath.Join(dir, "root.jsonl")
	if err := os.WriteFile(path, []byte(first+"\r\n"+rest+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	head, err := ReadSessionLogHead(path)
	if err != nil || string(head) != first {
		t.Fatalf("ReadSessionLogHead = %q, %v, want %q", head, err, first)
	}
	counter := &countingSessionReader{r: strings.NewReader(first + "\n" + rest)}
	if _, err := firstLine(bufio.NewReaderSize(counter, sessionLogHeadBuffer), maxSessionLogHead); err != nil {
		t.Fatal(err)
	}
	if counter.read > sessionLogHeadBuffer {
		t.Fatalf("read %d bytes for a first entry of %d bytes", counter.read, len(first))
	}
}

func TestReadSessionLogHeadRejectsIncompleteEntries(t *testing.T) {
	long := strings.Repeat("x", maxSessionLogHead+1)
	tests := []struct {
		name string
		data string
		want error
	}{
		{name: "empty file", data: "", want: ErrIncompleteSessionEntry},
		{name: "blank first line", data: " \n{}\n", want: ErrIncompleteSessionEntry},
		{name: "cut first entry", data: `{"id":"root"`, want: ErrIncompleteSessionEntry},
		{name: "oversized first entry", data: long + "\n", want: ErrSharedFileTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "root.jsonl")
			if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadSessionLogHead(path); !errors.Is(err, tt.want) {
				t.Fatalf("ReadSessionLogHead = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := ReadSessionLogHead(t.TempDir()); err == nil {
		t.Fatal("ReadSessionLogHead read a directory")
	}
}
