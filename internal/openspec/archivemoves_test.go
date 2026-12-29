package openspec

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	alphaSource      = "openspec/changes/alpha"
	alphaDestination = "openspec/changes/archive/2026-12-29-alpha"
)

func tree(name string) TreeEntry {
	return TreeEntry{Name: name, Mode: ModeTree}
}

func regular(name string) TreeEntry {
	return TreeEntry{Name: name, Mode: ModeRegular}
}

func executable(name string) TreeEntry {
	return TreeEntry{Name: name, Mode: ModeExecutable}
}

func listing(path string, entries ...TreeEntry) Directory {
	return Directory{Path: path, Presence: PresencePresent, Entries: entries}
}

func blob(path string, mode Mode, content string) File {
	return File{Path: path, Presence: PresencePresent, Mode: mode, Content: []byte(content)}
}

func readTasksFixture(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("testdata", "archive-tasks.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(source)
}

func moveInput(t *testing.T) SnapshotInput {
	t.Helper()
	return SnapshotInput{
		Revision: "0123456789abcdef0123456789abcdef01234567",
		Date:     "2026-12-29",
		Changes:  []string{"alpha"},
		Directories: []Directory{
			listing("openspec", tree("changes"), tree("specs"), regular("config.yaml")),
			listing("openspec/changes", tree("alpha"), tree("archive"), tree("beta-unrelated")),
			listing("openspec/changes/archive", regular(".gitkeep"), tree("2026-01-01-alpha")),
			listing(alphaSource, regular(".openspec.yaml"), regular("design.md"), regular("proposal.md"), tree("specs"), regular("tasks.md"), executable("check")),
			listing(alphaSource+"/specs", tree("cap"), regular(".gitkeep")),
			listing(alphaSource+"/specs/cap", regular("spec.md")),
		},
		Files: []File{
			blob(alphaSource+"/.openspec.yaml", ModeRegular, "schema: spec-driven\n"),
			blob(alphaSource+"/design.md", ModeRegular, "# Design\r\n\r\nNo final newline"),
			blob(alphaSource+"/proposal.md", ModeRegular, "\xff\x00binary bytes\n"),
			blob(alphaSource+"/check", ModeExecutable, "executable payload\n"),
			blob(alphaSource+"/specs/.gitkeep", ModeRegular, ""),
			blob(alphaSource+"/specs/cap/spec.md", ModeRegular, "## ADDED Requirements\n"),
			blob(alphaSource+"/tasks.md", ModeRegular, readTasksFixture(t)),
		},
	}
}

func replaceDirectory(input *SnapshotInput, directory Directory) {
	for i := range input.Directories {
		if input.Directories[i].Path == directory.Path {
			input.Directories[i] = directory
			return
		}
	}
	input.Directories = append(input.Directories, directory)
}

func removeDirectory(input *SnapshotInput, path string) {
	input.Directories = slices.DeleteFunc(input.Directories, func(d Directory) bool { return d.Path == path })
}

func replaceFile(input *SnapshotInput, file File) {
	for i := range input.Files {
		if input.Files[i].Path == file.Path {
			input.Files[i] = file
			return
		}
	}
	input.Files = append(input.Files, file)
}

func removeFile(input *SnapshotInput, path string) {
	input.Files = slices.DeleteFunc(input.Files, func(f File) bool { return f.Path == path })
}

func addEntry(input *SnapshotInput, path string, entry TreeEntry) {
	for i := range input.Directories {
		if input.Directories[i].Path == path {
			input.Directories[i].Entries = append(input.Directories[i].Entries, entry)
			return
		}
	}
	panic("no directory " + path)
}

func diagnosticKeys(diagnostics []Diagnostic) []string {
	var keys []string
	for _, diagnostic := range diagnostics {
		keys = append(keys, string(diagnostic.Class)+" "+string(diagnostic.Code)+" "+diagnostic.Path)
	}
	return keys
}

func moveEdits(source, destination string, files ...File) []Edit {
	var edits []Edit
	for _, file := range files {
		content := &Content{Mode: file.Mode, Bytes: file.Content}
		edits = append(edits,
			Edit{Path: file.Path, Before: content},
			Edit{Path: destination + strings.TrimPrefix(file.Path, source), After: content},
		)
	}
	return edits
}

func TestPlanArchiveMovesPreservesFilesAndReportsTasks(t *testing.T) {
	input := moveInput(t)
	files := slices.Clone(input.Files)
	result := PlanArchiveMoves(NewSnapshot(input))

	if result.Outcome() != OutcomePlanned {
		t.Fatalf("outcome %q diagnostics %v", result.Outcome(), result.Diagnostics())
	}
	plan, ok := result.Plan()
	if !ok {
		t.Fatal("plan unavailable")
	}
	if plan.Revision() != input.Revision || plan.Date() != input.Date {
		t.Fatalf("revision %q date %q", plan.Revision(), plan.Date())
	}
	want := NewPlan(input.Revision, input.Date, moveEdits(alphaSource, alphaDestination, files...), nil).Edits()
	if got := plan.Edits(); !reflect.DeepEqual(got, want) {
		t.Fatalf("edits\n%+v\nwant\n%+v", got, want)
	}
	var executableModes []string
	for _, edit := range plan.Edits() {
		content := edit.Before
		if content == nil {
			content = edit.After
		}
		if content.Mode == ModeExecutable {
			executableModes = append(executableModes, edit.Path)
		}
	}
	if want := []string{alphaSource + "/check", alphaDestination + "/check"}; !slices.Equal(executableModes, want) {
		t.Fatalf("executable paths %q, want %q", executableModes, want)
	}

	var notices []string
	for _, notice := range plan.Notices() {
		notices = append(notices, notice.Error())
	}
	wantNotices := []string{
		alphaSource + "/tasks.md:4: notice unchecked-task: 1.2 Open task",
		alphaSource + "/tasks.md:6: notice unchecked-task: Star task",
		alphaSource + "/tasks.md:7: notice unchecked-task",
		alphaSource + "/tasks.md:19: notice unchecked-task: Tab separated task",
	}
	if !slices.Equal(notices, wantNotices) {
		t.Fatalf("notices\n%q\nwant\n%q", notices, wantNotices)
	}
}

func TestPlanArchiveMovesMovesOnlyPlanningDocuments(t *testing.T) {
	input := moveInput(t)
	replaceDirectory(&input, listing(alphaSource, regular("proposal.md")))
	removeDirectory(&input, alphaSource+"/specs")
	removeDirectory(&input, alphaSource+"/specs/cap")
	proposal := blob(alphaSource+"/proposal.md", ModeRegular, "# Proposal\n")
	input.Files = []File{proposal}

	plan, ok := PlanArchiveMoves(NewSnapshot(input)).Plan()
	if !ok {
		t.Fatal("plan unavailable")
	}
	want := moveEdits(alphaSource, alphaDestination, proposal)
	if got := plan.Edits(); !reflect.DeepEqual(got, want) {
		t.Fatalf("edits %+v, want %+v", got, want)
	}
	if len(plan.Notices()) != 0 {
		t.Fatalf("notices %v", plan.Notices())
	}
}

func TestPlanArchiveMovesIsIndependentOfInventoryOrder(t *testing.T) {
	build := func(reverse bool) Result {
		input := moveInput(t)
		input.Changes = []string{"alpha", "gamma", "absent"}
		addEntry(&input, "openspec/changes", tree("gamma"))
		input.Directories = append(input.Directories, listing("openspec/changes/gamma", regular("tasks.md"), regular("a.md")))
		input.Files = append(input.Files,
			blob("openspec/changes/gamma/tasks.md", ModeRegular, "- [ ] Gamma\n"),
			blob("openspec/changes/gamma/a.md", ModeRegular, "a\n"),
		)
		if reverse {
			slices.Reverse(input.Changes)
			slices.Reverse(input.Directories)
			slices.Reverse(input.Files)
			for i := range input.Directories {
				slices.Reverse(input.Directories[i].Entries)
			}
		}
		return PlanArchiveMoves(NewSnapshot(input))
	}
	forward, backward := build(false), build(true)
	if forward.Outcome() != OutcomePlanned {
		t.Fatalf("outcome %q diagnostics %v", forward.Outcome(), forward.Diagnostics())
	}
	if !reflect.DeepEqual(forward, backward) {
		t.Fatal("results differ across inventory orders")
	}
	plan, _ := forward.Plan()
	wantNotices := []string{
		"notice absent-change openspec/changes/absent",
		"notice unchecked-task " + alphaSource + "/tasks.md",
		"notice unchecked-task " + alphaSource + "/tasks.md",
		"notice unchecked-task " + alphaSource + "/tasks.md",
		"notice unchecked-task " + alphaSource + "/tasks.md",
		"notice unchecked-task openspec/changes/gamma/tasks.md",
	}
	if got := diagnosticKeys(plan.Notices()); !slices.Equal(got, wantNotices) {
		t.Fatalf("notices %q, want %q", got, wantNotices)
	}
	if len(plan.Edits()) != 2*(len(moveInput(t).Files)+2) {
		t.Fatalf("edit count %d", len(plan.Edits()))
	}
}

func TestPlanArchiveMovesConfirmedAbsence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*SnapshotInput)
		changes []string
		notices []string
	}{
		{
			name:    "no selected changes",
			changes: []string{},
		},
		{
			name:    "change not listed",
			changes: []string{"absent", "missing"},
			notices: []string{"notice absent-change openspec/changes/absent", "notice absent-change openspec/changes/missing"},
		},
		{
			name: "openspec directory absent",
			mutate: func(input *SnapshotInput) {
				input.Directories = []Directory{{Path: "openspec", Presence: PresenceAbsent}}
				input.Files = nil
			},
			changes: []string{"alpha"},
			notices: []string{"notice absent-change " + alphaSource},
		},
		{
			name: "changes directory not listed",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec", tree("specs")))
				replaceDirectory(input, Directory{Path: "openspec/changes", Presence: PresenceAbsent})
			},
			changes: []string{"alpha"},
			notices: []string{"notice absent-change " + alphaSource},
		},
		{
			name: "changes directory without a record",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec", tree("specs")))
				removeDirectory(input, "openspec/changes")
			},
			changes: []string{"alpha"},
			notices: []string{"notice absent-change " + alphaSource},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := moveInput(t)
			if tc.mutate != nil {
				tc.mutate(&input)
			}
			input.Changes = tc.changes
			result := PlanArchiveMoves(NewSnapshot(input))
			if result.Outcome() != OutcomeNoWork {
				t.Fatalf("outcome %q diagnostics %v", result.Outcome(), result.Diagnostics())
			}
			plan, ok := result.Plan()
			if !ok || len(plan.Edits()) != 0 {
				t.Fatalf("plan %+v available %t", plan, ok)
			}
			if got := diagnosticKeys(plan.Notices()); !slices.Equal(got, tc.notices) {
				t.Fatalf("notices %q, want %q", got, tc.notices)
			}
		})
	}
}

func TestPlanArchiveMovesDestinationParentMayBeAbsent(t *testing.T) {
	input := moveInput(t)
	replaceDirectory(&input, listing("openspec/changes", tree("alpha")))
	replaceDirectory(&input, Directory{Path: "openspec/changes/archive", Presence: PresenceAbsent})
	result := PlanArchiveMoves(NewSnapshot(input))
	if result.Outcome() != OutcomePlanned {
		t.Fatalf("outcome %q diagnostics %v", result.Outcome(), result.Diagnostics())
	}
}

func TestPlanArchiveMovesRejectsInvalidState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*SnapshotInput)
		outcome Outcome
		want    []string
	}{
		{
			name:   "empty revision",
			mutate: func(input *SnapshotInput) { input.Revision = "" },
			want:   []string{"invalid revision "},
		},
		{
			name:   "padded revision",
			mutate: func(input *SnapshotInput) { input.Revision = " abc" },
			want:   []string{"invalid revision "},
		},
		{
			name:   "impossible date",
			mutate: func(input *SnapshotInput) { input.Date = "2026-02-30" },
			want:   []string{"invalid date "},
		},
		{
			name:   "unpadded date",
			mutate: func(input *SnapshotInput) { input.Date = "2026-1-5" },
			want:   []string{"invalid date "},
		},
		{
			name:   "missing date",
			mutate: func(input *SnapshotInput) { input.Date = "" },
			want:   []string{"invalid date "},
		},
		{
			name: "change names",
			mutate: func(input *SnapshotInput) {
				input.Changes = []string{"Alpha", "-a", "a_b", "archive", "", "a/b", "alpha"}
			},
			want: []string{
				"invalid change-name openspec/changes",
				"invalid change-name openspec/changes",
				"invalid change-name openspec/changes",
				"invalid change-name openspec/changes",
				"invalid change-name openspec/changes",
				"invalid change-name openspec/changes",
			},
		},
		{
			name:   "openspec unavailable",
			mutate: func(input *SnapshotInput) { removeDirectory(input, "openspec") },
			want:   []string{"invalid unavailable openspec"},
		},
		{
			name: "openspec explicitly unavailable",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, Directory{Path: "openspec", Presence: PresenceUnavailable})
			},
			want: []string{"invalid unavailable openspec"},
		},
		{
			name:   "changes listing unavailable",
			mutate: func(input *SnapshotInput) { removeDirectory(input, "openspec/changes") },
			want:   []string{"invalid unavailable openspec/changes"},
		},
		{
			name:   "source tree unavailable",
			mutate: func(input *SnapshotInput) { removeDirectory(input, alphaSource) },
			want:   []string{"invalid unavailable " + alphaSource},
		},
		{
			name: "source tree explicitly unavailable",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, Directory{Path: alphaSource, Presence: PresenceUnavailable})
			},
			want: []string{"invalid unavailable " + alphaSource},
		},
		{
			name:   "nested tree unavailable",
			mutate: func(input *SnapshotInput) { removeDirectory(input, alphaSource+"/specs/cap") },
			want:   []string{"invalid unavailable " + alphaSource + "/specs/cap"},
		},
		{
			name:   "file content unavailable",
			mutate: func(input *SnapshotInput) { removeFile(input, alphaSource+"/design.md") },
			want:   []string{"invalid unavailable " + alphaSource + "/design.md"},
		},
		{
			name: "file content explicitly unavailable",
			mutate: func(input *SnapshotInput) {
				replaceFile(input, File{Path: alphaSource + "/design.md", Presence: PresenceUnavailable})
			},
			want: []string{"invalid unavailable " + alphaSource + "/design.md"},
		},
		{
			name:   "archive listing unavailable",
			mutate: func(input *SnapshotInput) { removeDirectory(input, "openspec/changes/archive") },
			want:   []string{"invalid unavailable openspec/changes/archive"},
		},
		{
			name: "listed file recorded absent",
			mutate: func(input *SnapshotInput) {
				replaceFile(input, File{Path: alphaSource + "/design.md", Presence: PresenceAbsent})
			},
			want: []string{"invalid inconsistent-inventory " + alphaSource + "/design.md"},
		},
		{
			name: "listed tree recorded absent",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, Directory{Path: alphaSource + "/specs/cap", Presence: PresenceAbsent})
			},
			want: []string{"invalid inconsistent-inventory " + alphaSource + "/specs/cap"},
		},
		{
			name: "unlisted source directory recorded present",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec/changes", tree("archive")))
			},
			want: []string{"invalid inconsistent-inventory " + alphaSource},
		},
		{
			name: "unlisted file inside source",
			mutate: func(input *SnapshotInput) {
				replaceFile(input, blob(alphaSource+"/extra.md", ModeRegular, "extra\n"))
			},
			want: []string{"invalid inconsistent-inventory " + alphaSource + "/extra.md"},
		},
		{
			name: "unlisted directory inside source",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(alphaSource+"/extra", regular("a.md")))
			},
			want: []string{"invalid inconsistent-inventory " + alphaSource + "/extra"},
		},
		{
			name: "file mode differs from tree mode",
			mutate: func(input *SnapshotInput) {
				replaceFile(input, blob(alphaSource+"/check", ModeRegular, "executable payload\n"))
			},
			want: []string{"invalid inconsistent-inventory " + alphaSource + "/check"},
		},
		{
			name: "duplicate directory record",
			mutate: func(input *SnapshotInput) {
				input.Directories = append(input.Directories, listing(alphaSource, regular("other.md")))
			},
			want: []string{"invalid duplicate-record " + alphaSource},
		},
		{
			name: "duplicate file record",
			mutate: func(input *SnapshotInput) {
				input.Files = append(input.Files, blob(alphaSource+"/design.md", ModeRegular, "other"))
			},
			want: []string{"invalid duplicate-record " + alphaSource + "/design.md"},
		},
		{
			name: "file and directory record share a path",
			mutate: func(input *SnapshotInput) {
				input.Files = append(input.Files, blob(alphaSource+"/specs", ModeRegular, "x"))
			},
			want: []string{"invalid path-conflict " + alphaSource + "/specs"},
		},
		{
			name: "empty tree",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(alphaSource+"/specs/cap"))
				removeFile(input, alphaSource+"/specs/cap/spec.md")
			},
			want: []string{"invalid empty-tree " + alphaSource + "/specs/cap"},
		},
		{
			name: "tasks file needs interpretation",
			mutate: func(input *SnapshotInput) {
				replaceFile(input, blob(alphaSource+"/tasks.md", ModeRegular, "\xef\xbb\xbf- [ ] Task\n"))
			},
			outcome: OutcomeUnsupported,
			want:    []string{"unsupported unsupported-encoding " + alphaSource + "/tasks.md"},
		},
		{
			name: "tasks file with an unclosed fence",
			mutate: func(input *SnapshotInput) {
				replaceFile(input, blob(alphaSource+"/tasks.md", ModeRegular, "```\n- [ ] Task\n"))
			},
			outcome: OutcomeUnsupported,
			want:    []string{"unsupported unclosed-fence " + alphaSource + "/tasks.md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := moveInput(t)
			tc.mutate(&input)
			assertRejected(t, PlanArchiveMoves(NewSnapshot(input)), tc.outcome, tc.want)
		})
	}
}

func assertRejected(t *testing.T, result Result, outcome Outcome, want []string) {
	t.Helper()
	if outcome == "" {
		outcome = OutcomeInvalid
	}
	if result.Outcome() != outcome {
		t.Fatalf("outcome %q, want %q; diagnostics %v", result.Outcome(), outcome, result.Diagnostics())
	}
	if plan, ok := result.Plan(); ok || len(plan.Edits()) != 0 {
		t.Fatal("rejected result exposes a plan")
	}
	if got := diagnosticKeys(result.Diagnostics()); !slices.Equal(got, want) {
		t.Fatalf("diagnostics %q, want %q", got, want)
	}
}

func TestPlanArchiveMovesRejectsUnsafeModes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry TreeEntry
	}{
		{"symlink", TreeEntry{Name: "link", Mode: ModeSymlink}},
		{"gitlink", TreeEntry{Name: "module", Mode: ModeGitlink}},
		{"group writable", TreeEntry{Name: "odd.md", Mode: "100664"}},
		{"empty mode", TreeEntry{Name: "none.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := moveInput(t)
			addEntry(&input, alphaSource, tc.entry)
			assertRejected(t, PlanArchiveMoves(NewSnapshot(input)), "", []string{"invalid unsafe-mode " + alphaSource + "/" + tc.entry.Name})
		})
	}
}

func TestPlanArchiveMovesRejectsUnsafePaths(t *testing.T) {
	for _, name := range []string{
		"", ".", "..", "a/b", `a\b`, "a:b", "na me", "trailing.", "café.md", "tab\t", "star*",
		".git", ".GIT", ".gitmodules", ".GitAttributes", ".gitignore",
		"con", "CON.md", "aux.txt", "nul", "prn", "com1", "LPT9.log", "com0",
		strings.Repeat("a", maxComponentLength+1),
	} {
		t.Run(name, func(t *testing.T) {
			input := moveInput(t)
			addEntry(&input, alphaSource+"/specs", regular(name))
			assertRejected(t, PlanArchiveMoves(NewSnapshot(input)), "", []string{"invalid unsafe-path " + alphaSource + "/specs/" + name})
		})
	}
}

func TestPlanArchiveMovesAcceptsPortableNames(t *testing.T) {
	names := []string{".gitkeep", ".openspec.yaml", "-leading-dash", "com10", "console.md", "Upper_Case-1.2.md", strings.Repeat("a", maxComponentLength)}
	input := moveInput(t)
	addEntry(&input, alphaSource+"/specs", tree("names"))
	directory := listing(alphaSource + "/specs/names")
	for _, name := range names {
		directory.Entries = append(directory.Entries, regular(name))
		replaceFile(&input, blob(directory.Path+"/"+name, ModeRegular, name))
	}
	replaceDirectory(&input, directory)
	result := PlanArchiveMoves(NewSnapshot(input))
	plan, ok := result.Plan()
	if !ok {
		t.Fatalf("outcome %q diagnostics %v", result.Outcome(), result.Diagnostics())
	}
	destinations := map[string]bool{}
	for _, edit := range plan.Edits() {
		if edit.After != nil {
			destinations[edit.Path] = true
		}
	}
	for _, name := range names {
		if !destinations[alphaDestination+"/specs/names/"+name] {
			t.Errorf("missing destination for %q", name)
		}
	}
}

func TestPlanArchiveMovesRejectsCollisions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SnapshotInput)
		want   []string
	}{
		{
			name:   "destination tree exists",
			mutate: func(input *SnapshotInput) { addEntry(input, "openspec/changes/archive", tree("2026-12-29-alpha")) },
			want:   []string{"invalid destination-exists " + alphaDestination},
		},
		{
			name:   "destination file exists",
			mutate: func(input *SnapshotInput) { addEntry(input, "openspec/changes/archive", regular("2026-12-29-alpha")) },
			want:   []string{"invalid destination-exists " + alphaDestination},
		},
		{
			name: "destination symlink exists",
			mutate: func(input *SnapshotInput) {
				addEntry(input, "openspec/changes/archive", TreeEntry{Name: "2026-12-29-alpha", Mode: ModeSymlink})
			},
			want: []string{"invalid destination-exists " + alphaDestination},
		},
		{
			name:   "destination case alias",
			mutate: func(input *SnapshotInput) { addEntry(input, "openspec/changes/archive", tree("2026-12-29-Alpha")) },
			want:   []string{"invalid case-alias " + alphaDestination},
		},
		{
			name: "unlisted destination recorded present",
			mutate: func(input *SnapshotInput) {
				input.Directories = append(input.Directories, listing(alphaDestination, regular("a.md")))
			},
			want: []string{"invalid inconsistent-inventory " + alphaDestination},
		},
		{
			name: "unlisted destination file recorded present",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec/changes", tree("alpha")))
				replaceDirectory(input, Directory{Path: "openspec/changes/archive", Presence: PresenceAbsent})
				input.Files = append(input.Files, blob(alphaDestination, ModeRegular, "x"))
			},
			want: []string{"invalid inconsistent-inventory " + alphaDestination},
		},
		{
			name: "archive parent is a file",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec/changes", tree("alpha"), regular("archive")))
				removeDirectory(input, "openspec/changes/archive")
			},
			want: []string{"invalid path-conflict openspec/changes/archive"},
		},
		{
			name: "archive parent is a symlink",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec/changes", tree("alpha"), TreeEntry{Name: "archive", Mode: ModeSymlink}))
				removeDirectory(input, "openspec/changes/archive")
			},
			want: []string{"invalid unsafe-mode openspec/changes/archive"},
		},
		{
			name: "archive parent case alias",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec/changes", tree("alpha"), tree("Archive")))
				removeDirectory(input, "openspec/changes/archive")
			},
			want: []string{"invalid case-alias openspec/changes/archive"},
		},
		{
			name: "changes parent is a file",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec", regular("changes")))
				removeDirectory(input, "openspec/changes")
			},
			want: []string{"invalid path-conflict openspec/changes"},
		},
		{
			name:   "changes parent case alias",
			mutate: func(input *SnapshotInput) { addEntry(input, "openspec", tree("Changes")) },
			want:   []string{"invalid case-alias openspec/changes"},
		},
		{
			name: "source is a file",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec/changes", regular("alpha"), tree("archive")))
			},
			want: []string{"invalid path-conflict " + alphaSource},
		},
		{
			name: "source is a gitlink",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec/changes", TreeEntry{Name: "alpha", Mode: ModeGitlink}, tree("archive")))
			},
			want: []string{"invalid unsafe-mode " + alphaSource},
		},
		{
			name:   "source case alias",
			mutate: func(input *SnapshotInput) { addEntry(input, "openspec/changes", tree("ALPHA")) },
			want:   []string{"invalid case-alias " + alphaSource},
		},
		{
			name: "source listed only under a case alias",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing("openspec/changes", tree("Alpha"), tree("archive")))
			},
			want: []string{"invalid case-alias " + alphaSource},
		},
		{
			name:   "source listed twice",
			mutate: func(input *SnapshotInput) { addEntry(input, "openspec/changes", tree("alpha")) },
			want:   []string{"invalid duplicate-entry " + alphaSource},
		},
		{
			name:   "case alias inside source",
			mutate: func(input *SnapshotInput) { addEntry(input, alphaSource, regular("Tasks.md")) },
			want:   []string{"invalid case-alias " + alphaSource + "/tasks.md"},
		},
		{
			name:   "duplicate entry inside source",
			mutate: func(input *SnapshotInput) { addEntry(input, alphaSource, regular("design.md")) },
			want:   []string{"invalid duplicate-entry " + alphaSource + "/design.md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := moveInput(t)
			tc.mutate(&input)
			assertRejected(t, PlanArchiveMoves(NewSnapshot(input)), "", tc.want)
		})
	}
}

func TestPlanArchiveMovesAllowsOlderArchiveOfSameName(t *testing.T) {
	input := moveInput(t)
	addEntry(&input, "openspec/changes/archive", tree("2025-12-29-alpha"))
	addEntry(&input, "openspec/changes/archive", tree("2026-12-29-alpha-two"))
	if outcome := PlanArchiveMoves(NewSnapshot(input)).Outcome(); outcome != OutcomePlanned {
		t.Fatalf("outcome %q", outcome)
	}
}

func TestPlanArchiveMovesReportsEveryRejectedChange(t *testing.T) {
	input := moveInput(t)
	input.Changes = []string{"alpha", "gamma", "absent"}
	addEntry(&input, "openspec/changes", tree("gamma"))
	addEntry(&input, "openspec/changes/archive", tree("2026-12-29-alpha"))
	want := []string{"invalid destination-exists " + alphaDestination, "invalid unavailable openspec/changes/gamma"}
	assertRejected(t, PlanArchiveMoves(NewSnapshot(input)), "", want)
}

func TestUncheckedTask(t *testing.T) {
	for _, tc := range []struct {
		text string
		task string
		ok   bool
	}{
		{"- [ ] Open", "Open", true},
		{"* [ ]   Spaced  ", "Spaced", true},
		{"+ [ ]", "", true},
		{"- [x] Done", "", false},
		{"- [ ]x", "", false},
		{" - [ ] Indented", "", false},
		{"1. [ ] Ordered", "", false},
		{"-[ ] Tight", "", false},
	} {
		task, ok := uncheckedTask(tc.text)
		if task != tc.task || ok != tc.ok {
			t.Errorf("uncheckedTask(%q) = %q, %t; want %q, %t", tc.text, task, ok, tc.task, tc.ok)
		}
	}
}
