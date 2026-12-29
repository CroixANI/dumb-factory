package gitobject

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/openspec"
)

const archiveDate = "2026-12-29"

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func collect(t *testing.T, r repository, commit string, changes ...string) openspec.Snapshot {
	t.Helper()
	snapshot, err := CollectArchiveSnapshot(context.Background(), r.dir, ArchiveSnapshotRequest{Commit: commit, Date: archiveDate, Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func directoryPaths(snapshot openspec.Snapshot) []string {
	var paths []string
	for _, directory := range snapshot.Directories() {
		paths = append(paths, directory.Path)
	}
	return paths
}

func filePaths(snapshot openspec.Snapshot) []string {
	var paths []string
	for _, file := range snapshot.Files() {
		paths = append(paths, file.Path)
	}
	return paths
}

func editPaths(t *testing.T, result openspec.Result) []string {
	t.Helper()
	plan, planned := result.Plan()
	if !planned {
		t.Fatalf("outcome %q, diagnostics %v", result.Outcome(), result.Diagnostics())
	}
	var paths []string
	for _, edit := range plan.Edits() {
		paths = append(paths, edit.Path)
	}
	return paths
}

func diagnostics(result openspec.Result) []string {
	var found []string
	for _, diagnostic := range result.Diagnostics() {
		found = append(found, string(diagnostic.Class)+" "+string(diagnostic.Code)+" "+diagnostic.Path)
	}
	return found
}

func expectRejected(t *testing.T, snapshot openspec.Snapshot, outcome openspec.Outcome, want ...string) {
	t.Helper()
	result := openspec.PlanArchive(snapshot)
	if result.Outcome() != outcome {
		t.Fatalf("outcome %q, want %q; diagnostics %v", result.Outcome(), outcome, result.Diagnostics())
	}
	if got := diagnostics(result); !reflect.DeepEqual(got, want) {
		t.Fatalf("diagnostics %q, want %q", got, want)
	}
}

func writeArchiveFixture(t *testing.T, r repository) string {
	t.Helper()
	for path, content := range map[string]string{
		"README.md":                                           "readme\n",
		"openspec/specs/demo/spec.md":                         readTestdata(t, "main-spec.md"),
		"openspec/specs/other/spec.md":                        readTestdata(t, "main-spec.md"),
		"openspec/changes/demo/proposal.md":                   "# Proposal\n",
		"openspec/changes/demo/tasks.md":                      "# Tasks\n\n- [x] 1.1 Done\n",
		"openspec/changes/demo/specs/demo/spec.md":            readTestdata(t, "delta-spec.md"),
		"openspec/changes/other/proposal.md":                  "# Other\n",
		"openspec/changes/archive/2026-01-01-old/proposal.md": "# Old\n",
	} {
		gittest.WriteFile(t, r.dir, path, content)
	}
	return gittest.CommitAll(t, r.dir, "fixture")
}

func TestCollectArchiveSnapshotPlansThePinnedCommit(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			r := newRepository(t, format)
			pinned := writeArchiveFixture(t, r)
			snapshot := collect(t, r, pinned, "demo", "missing", "demo")
			if snapshot.Revision() != pinned || snapshot.Date() != archiveDate || !reflect.DeepEqual(snapshot.Changes(), []string{"demo", "missing"}) {
				t.Fatalf("snapshot identity %s %s %v", snapshot.Revision(), snapshot.Date(), snapshot.Changes())
			}
			wantDirectories := []string{
				"openspec",
				"openspec/changes",
				"openspec/changes/archive",
				"openspec/changes/demo",
				"openspec/changes/demo/specs",
				"openspec/changes/demo/specs/demo",
				"openspec/specs",
				"openspec/specs/demo",
			}
			if got := directoryPaths(snapshot); !reflect.DeepEqual(got, wantDirectories) {
				t.Fatalf("directories %q, want %q", got, wantDirectories)
			}
			wantFiles := []string{
				"openspec/changes/demo/proposal.md",
				"openspec/changes/demo/specs/demo/spec.md",
				"openspec/changes/demo/tasks.md",
				"openspec/specs/demo/spec.md",
			}
			if got := filePaths(snapshot); !reflect.DeepEqual(got, wantFiles) {
				t.Fatalf("files %q, want %q", got, wantFiles)
			}
			changes, _ := snapshot.Directory("openspec/changes")
			if want := []openspec.TreeEntry{{Name: "archive", Mode: openspec.ModeTree}, {Name: "demo", Mode: openspec.ModeTree}, {Name: "other", Mode: openspec.ModeTree}}; !reflect.DeepEqual(changes.Entries, want) {
				t.Fatalf("changes entries %+v", changes.Entries)
			}
			mainSpec, _ := snapshot.File("openspec/specs/demo/spec.md")
			if string(mainSpec.Content) != readTestdata(t, "main-spec.md") || mainSpec.Mode != openspec.ModeRegular {
				t.Fatalf("main spec %+v", mainSpec)
			}

			result := openspec.PlanArchive(snapshot)
			wantEdits := []string{
				"openspec/changes/archive/2026-12-29-demo/proposal.md",
				"openspec/changes/archive/2026-12-29-demo/specs/demo/spec.md",
				"openspec/changes/archive/2026-12-29-demo/tasks.md",
				"openspec/changes/demo/proposal.md",
				"openspec/changes/demo/specs/demo/spec.md",
				"openspec/changes/demo/tasks.md",
				"openspec/specs/demo/spec.md",
			}
			if got := editPaths(t, result); !reflect.DeepEqual(got, wantEdits) {
				t.Fatalf("edits %q, want %q", got, wantEdits)
			}

			gittest.WriteFile(t, r.dir, "openspec/changes/demo/tasks.md", "# Tasks\n\n- [ ] 1.1 Reopened\n")
			gittest.Git(t, r.dir, false, "rm", "-q", "-r", "openspec/specs")
			moved := gittest.CommitAll(t, r.dir, "move")
			gittest.Git(t, r.dir, false, "update-ref", "refs/heads/"+pinned, moved)
			gittest.Git(t, r.dir, false, "tag", "pinned", moved)
			if again := collect(t, r, pinned, "demo", "missing"); !reflect.DeepEqual(again, snapshot) {
				t.Fatalf("snapshot of the pinned commit changed after refs moved")
			}
			if latest := collect(t, r, moved, "demo", "missing"); reflect.DeepEqual(latest.Files(), snapshot.Files()) {
				t.Fatalf("snapshot of the moved commit matches the pinned commit")
			}
		})
	}
}

func TestCollectArchiveSnapshotRejectsUnpinnedOrUnreadableCommits(t *testing.T) {
	r := newRepository(t, "sha1")
	pinned := writeArchiveFixture(t, r)
	blob := r.blob("not a commit\n")
	for _, tc := range []struct {
		name, dir, commit string
		want              error
	}{
		{"branch name", r.dir, "main", ErrReadFailed},
		{"head", r.dir, "HEAD", ErrReadFailed},
		{"abbreviated", r.dir, pinned[:12], ErrReadFailed},
		{"uppercase", r.dir, strings.ToUpper(pinned), ErrReadFailed},
		{"missing commit", r.dir, r.missingID(), ErrUnavailable},
		{"blob", r.dir, blob, ErrUnavailable},
		{"not a repository", t.TempDir(), pinned, ErrReadFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CollectArchiveSnapshot(context.Background(), tc.dir, ArchiveSnapshotRequest{Commit: tc.commit, Date: archiveDate, Changes: []string{"demo"}})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCollectArchiveSnapshotDistinguishesAbsenceFromUnreadableData(t *testing.T) {
	r := newRepository(t, "sha1")
	tasks := rawEntry{"100644", "tasks.md", r.blob("# Tasks\n")}
	missing := r.missingID()
	for _, tc := range []struct {
		name        string
		commit      string
		directories []string
		files       []string
		outcome     openspec.Outcome
		want        []string
	}{
		{
			name:        "openspec absent",
			commit:      r.commit(r.tree(rawEntry{"100644", "README.md", r.blob("readme\n")})),
			directories: []string{"openspec"},
			outcome:     openspec.OutcomeNoWork,
		},
		{
			name:        "change absent",
			commit:      r.nest("openspec/changes/other", tasks),
			directories: []string{"openspec", "openspec/changes"},
			outcome:     openspec.OutcomeNoWork,
		},
		{
			name:        "openspec is a file",
			commit:      r.commit(r.tree(rawEntry{"100644", "openspec", r.blob("x\n")})),
			directories: []string{"openspec"},
			outcome:     openspec.OutcomeInvalid,
			want:        []string{"invalid unavailable openspec"},
		},
		{
			name:        "change tree missing",
			commit:      r.commit(r.tree(rawEntry{"40000", "openspec", r.tree(rawEntry{"40000", "changes", r.tree(rawEntry{"40000", "demo", missing})})})),
			directories: []string{"openspec", "openspec/changes", "openspec/changes/demo"},
			outcome:     openspec.OutcomeInvalid,
			want:        []string{"invalid unavailable openspec/changes/demo"},
		},
		{
			name:        "file blob missing",
			commit:      r.nest("openspec/changes/demo", rawEntry{"100644", "tasks.md", missing}),
			directories: []string{"openspec", "openspec/changes", "openspec/changes/demo"},
			files:       []string{"openspec/changes/demo/tasks.md"},
			outcome:     openspec.OutcomeInvalid,
			want:        []string{"invalid unavailable openspec/changes/demo/tasks.md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := collect(t, r, tc.commit, "demo")
			if got := directoryPaths(snapshot); !reflect.DeepEqual(got, tc.directories) {
				t.Fatalf("directories %q, want %q", got, tc.directories)
			}
			if got := filePaths(snapshot); !reflect.DeepEqual(got, tc.files) {
				t.Fatalf("files %q, want %q", got, tc.files)
			}
			if tc.outcome == openspec.OutcomeNoWork {
				result := openspec.PlanArchive(snapshot)
				plan, _ := result.Plan()
				if result.Outcome() != openspec.OutcomeNoWork || len(plan.Notices()) != 1 || plan.Notices()[0].Code != openspec.CodeAbsentChange {
					t.Fatalf("outcome %q, notices %v, diagnostics %v", result.Outcome(), plan.Notices(), result.Diagnostics())
				}
				return
			}
			expectRejected(t, snapshot, tc.outcome, tc.want...)
		})
	}
	snapshot := collect(t, r, r.nest("openspec/changes/demo", rawEntry{"100644", "tasks.md", missing}), "demo")
	file, _ := snapshot.File("openspec/changes/demo/tasks.md")
	if file.Presence != openspec.PresenceUnavailable || file.Mode != openspec.ModeRegular || file.Content != nil {
		t.Fatalf("unreadable file %+v", file)
	}
	directory, _ := snapshot.Directory("openspec")
	if directory.Presence != openspec.PresencePresent {
		t.Fatalf("openspec presence %v", directory.Presence)
	}
	absent := collect(t, r, r.commit(r.tree(rawEntry{"100644", "README.md", r.blob("readme\n")})), "demo")
	if directory, _ := absent.Directory("openspec"); directory.Presence != openspec.PresenceAbsent {
		t.Fatalf("absent openspec presence %v", directory.Presence)
	}
}

func TestCollectArchiveSnapshotPreservesCaseAliases(t *testing.T) {
	r := newRepository(t, "sha1")
	tasks := rawEntry{"100644", "tasks.md", r.blob("# Tasks\n")}
	demo := r.tree(tasks)
	openspecTree := r.tree(rawEntry{"40000", "changes", r.tree(rawEntry{"40000", "demo", demo})})
	for _, tc := range []struct {
		name        string
		commit      string
		directories []string
		outcome     openspec.Outcome
		want        []string
	}{
		{
			name:        "change and alias",
			commit:      r.nest("openspec/changes", rawEntry{"40000", "Demo", demo}, rawEntry{"40000", "demo", demo}),
			directories: []string{"openspec", "openspec/changes", "openspec/changes/demo"},
			outcome:     openspec.OutcomeInvalid,
			want:        []string{"invalid case-alias openspec/changes/demo"},
		},
		{
			name:        "only an alias",
			commit:      r.nest("openspec/changes", rawEntry{"40000", "Demo", demo}),
			directories: []string{"openspec", "openspec/changes"},
			outcome:     openspec.OutcomeInvalid,
			want:        []string{"invalid case-alias openspec/changes/demo"},
		},
		{
			name:        "file aliases",
			commit:      r.nest("openspec/changes/demo", rawEntry{"100644", "TASKS.md", r.blob("# Upper\n")}, tasks),
			directories: []string{"openspec", "openspec/changes", "openspec/changes/demo"},
			outcome:     openspec.OutcomeInvalid,
			want:        []string{"invalid case-alias openspec/changes/demo/tasks.md"},
		},
		{
			name:        "root alias",
			commit:      r.commit(r.tree(rawEntry{"40000", "OpenSpec", openspecTree})),
			directories: []string{"openspec"},
			outcome:     openspec.OutcomeInvalid,
			want:        []string{"invalid unavailable openspec"},
		},
		{
			name:        "root and alias",
			commit:      r.commit(r.tree(rawEntry{"40000", "OPENSPEC", openspecTree}, rawEntry{"40000", "openspec", openspecTree})),
			directories: []string{"openspec"},
			outcome:     openspec.OutcomeInvalid,
			want:        []string{"invalid unavailable openspec"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := collect(t, r, tc.commit, "demo")
			if got := directoryPaths(snapshot); !reflect.DeepEqual(got, tc.directories) {
				t.Fatalf("directories %q, want %q", got, tc.directories)
			}
			expectRejected(t, snapshot, tc.outcome, tc.want...)
		})
	}
	snapshot := collect(t, r, r.nest("openspec/changes/demo", rawEntry{"100644", "TASKS.md", r.blob("# Upper\n")}, tasks), "demo")
	if got := filePaths(snapshot); !reflect.DeepEqual(got, []string{"openspec/changes/demo/TASKS.md", "openspec/changes/demo/tasks.md"}) {
		t.Fatalf("files %q", got)
	}
}

func TestCollectArchiveSnapshotPreservesGitModes(t *testing.T) {
	r := newRepository(t, "sha1")
	proposal := r.blob("# Proposal\n")
	commit := r.nest("openspec/changes/demo",
		rawEntry{"100644", "proposal.md", proposal},
		rawEntry{"100755", "run.md", r.blob("# Run\n")},
		rawEntry{"120000", "link.md", r.blob("proposal.md")},
		rawEntry{"160000", "module", r.missingID()},
		rawEntry{"100664", "group.md", proposal},
		rawEntry{"40000", "nested", r.tree(rawEntry{"100644", "deep.md", r.blob("# Deep\n")})},
	)
	snapshot := collect(t, r, commit, "demo")
	demo, _ := snapshot.Directory("openspec/changes/demo")
	wantEntries := []openspec.TreeEntry{
		{Name: "group.md", Mode: "100664"},
		{Name: "link.md", Mode: openspec.ModeSymlink},
		{Name: "module", Mode: openspec.ModeGitlink},
		{Name: "nested", Mode: openspec.ModeTree},
		{Name: "proposal.md", Mode: openspec.ModeRegular},
		{Name: "run.md", Mode: openspec.ModeExecutable},
	}
	if !reflect.DeepEqual(demo.Entries, wantEntries) {
		t.Fatalf("entries %+v, want %+v", demo.Entries, wantEntries)
	}
	want := map[string]openspec.File{
		"openspec/changes/demo/link.md":        {Mode: openspec.ModeSymlink, Content: []byte("proposal.md")},
		"openspec/changes/demo/nested/deep.md": {Mode: openspec.ModeRegular, Content: []byte("# Deep\n")},
		"openspec/changes/demo/proposal.md":    {Mode: openspec.ModeRegular, Content: []byte("# Proposal\n")},
		"openspec/changes/demo/run.md":         {Mode: openspec.ModeExecutable, Content: []byte("# Run\n")},
	}
	files := snapshot.Files()
	if len(files) != len(want) {
		t.Fatalf("files %q", filePaths(snapshot))
	}
	for _, file := range files {
		expected, found := want[file.Path]
		if !found || file.Mode != expected.Mode || string(file.Content) != string(expected.Content) || file.Presence != openspec.PresencePresent {
			t.Errorf("file %+v", file)
		}
	}
	expectRejected(t, snapshot, openspec.OutcomeInvalid, "invalid unsafe-mode openspec/changes/demo/group.md")
}

func TestCollectArchiveSnapshotPreservesUnusualNames(t *testing.T) {
	r := newRepository(t, "sha1")
	content := r.blob("x\n")
	names := []string{"with space.md", "line\nbreak.md", "tab\t.md", "quote\".md", "\xff.md", "ünï.md", ".git", "CON", "-dash"}
	var entries []rawEntry
	for _, name := range names {
		entries = append(entries, rawEntry{"100644", name, content})
	}
	entries = append(entries,
		rawEntry{"100644", "a/b", content},
		rawEntry{"100644", "..", content},
		rawEntry{"40000", "dir\nname", r.tree(rawEntry{"100644", "inner.md", content})},
	)
	snapshot := collect(t, r, r.nest("openspec/changes/demo", entries...), "demo")
	demo, _ := snapshot.Directory("openspec/changes/demo")
	var listed []string
	for _, entry := range demo.Entries {
		listed = append(listed, entry.Name)
	}
	wantListed := append(slices.Clone(names), "a/b", "..", "dir\nname")
	slices.Sort(wantListed)
	if !reflect.DeepEqual(listed, wantListed) {
		t.Fatalf("entries %q, want %q", listed, wantListed)
	}
	var wantFiles []string
	for _, name := range append(slices.Clone(names), "dir\nname/inner.md") {
		wantFiles = append(wantFiles, "openspec/changes/demo/"+name)
	}
	slices.Sort(wantFiles)
	if got := filePaths(snapshot); !reflect.DeepEqual(got, wantFiles) {
		t.Fatalf("files %q, want %q", got, wantFiles)
	}
	if _, found := snapshot.Directory("openspec/changes/demo/dir\nname"); !found {
		t.Fatalf("nested directory with a newline is not recorded")
	}
	result := openspec.PlanArchive(snapshot)
	if result.Outcome() != openspec.OutcomeInvalid || result.Diagnostics()[0].Code != openspec.CodeUnsafePath {
		t.Fatalf("outcome %q, diagnostics %v", result.Outcome(), result.Diagnostics())
	}
}

func TestCollectArchiveSnapshotSkipsInvalidChangeNames(t *testing.T) {
	r := newRepository(t, "sha1")
	tasks := rawEntry{"100644", "tasks.md", r.blob("# Tasks\n")}
	commit := r.nest("openspec/changes", rawEntry{"40000", "archive", r.tree(rawEntry{"40000", "2026-01-01-old", r.tree(tasks)})})
	snapshot := collect(t, r, commit, "archive", "../demo")
	if got := directoryPaths(snapshot); !reflect.DeepEqual(got, []string{"openspec", "openspec/changes", "openspec/changes/archive"}) {
		t.Fatalf("directories %q", got)
	}
	expectRejected(t, snapshot, openspec.OutcomeInvalid, "invalid change-name openspec/changes", "invalid change-name openspec/changes")
}

func TestCollectArchiveSnapshotBoundsWork(t *testing.T) {
	r := newRepository(t, "sha1")
	commit := r.nest("openspec/changes/demo", rawEntry{"100644", "a.md", r.blob("aaaa")}, rawEntry{"100644", "b.md", r.blob("bbbb")})
	exact := openspec.WorkLimits{SelectedChanges: 1, SnapshotRecords: 5, DirectoryEntries: 2, FileBytes: 4, SnapshotBytes: 8}
	request := ArchiveSnapshotRequest{Commit: commit, Date: archiveDate, Changes: []string{"demo"}}
	if _, err := collectArchiveSnapshot(context.Background(), r.dir, request, exact); err != nil {
		t.Fatalf("collection at the limits: %v", err)
	}
	for _, tc := range []struct {
		name    string
		mutate  func(*openspec.WorkLimits)
		changes []string
	}{
		{name: "selected changes", changes: []string{"demo", "other"}},
		{name: "records", mutate: func(limits *openspec.WorkLimits) { limits.SnapshotRecords-- }},
		{name: "directory entries", mutate: func(limits *openspec.WorkLimits) { limits.DirectoryEntries-- }},
		{name: "file bytes", mutate: func(limits *openspec.WorkLimits) { limits.FileBytes-- }},
		{name: "snapshot bytes", mutate: func(limits *openspec.WorkLimits) { limits.SnapshotBytes-- }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := exact
			if tc.mutate != nil {
				tc.mutate(&limits)
			}
			request := request
			if tc.changes != nil {
				request.Changes = tc.changes
			}
			if _, err := collectArchiveSnapshot(context.Background(), r.dir, request, limits); !errors.Is(err, ErrLimit) {
				t.Fatalf("error %v, want %v", err, ErrLimit)
			}
		})
	}
	oversized := r.blob("ccccc")
	wide := r.tree(rawEntry{"100644", "a", oversized}, rawEntry{"100644", "b", oversized}, rawEntry{"100644", "c", oversized})
	for name, last := range map[string]rawEntry{"file": {"100644", "z.md", oversized}, "directory": {"40000", "z", wide}} {
		t.Run("records before reading the next "+name, func(t *testing.T) {
			limits := exact
			limits.SnapshotRecords = 4
			request := request
			request.Commit = r.nest("openspec/changes/demo", rawEntry{"100644", "a.md", r.blob("aaaa")}, last)
			_, err := collectArchiveSnapshot(context.Background(), r.dir, request, limits)
			if !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "snapshot records") {
				t.Fatalf("error %v, want the snapshot record limit", err)
			}
		})
	}
	planner := openspec.PlannerWorkLimits()
	big := r.nest("openspec/changes/demo", rawEntry{"100644", "big.md", r.blob(strings.Repeat("x", planner.FileBytes+1))})
	if _, err := CollectArchiveSnapshot(context.Background(), r.dir, ArchiveSnapshotRequest{Commit: big, Date: archiveDate, Changes: []string{"demo"}}); !errors.Is(err, ErrLimit) {
		t.Fatalf("oversized blob error %v", err)
	}
	want := Limits{TreeEntries: planner.DirectoryEntries, TreeBytes: planner.DirectoryEntries * maxTreeEntryBytes, TotalTreeBytes: planner.SnapshotRecords * maxTreeEntryBytes, BlobBytes: planner.FileBytes, TotalBlobBytes: planner.SnapshotBytes}
	if got := readerLimits(planner); got != want {
		t.Fatalf("reader limits %+v, want %+v", got, want)
	}
}
