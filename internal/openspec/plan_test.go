package openspec

import (
	"slices"
	"testing"
)

func TestSnapshotCopiesAndSortsInput(t *testing.T) {
	input := SnapshotInput{
		Revision: "abc123",
		Date:     "2026-12-29",
		Changes:  []string{"zeta", "alpha", "zeta"},
		Directories: []Directory{
			{Path: "openspec/specs", Presence: PresencePresent, Entries: []TreeEntry{{Name: "b", Mode: ModeTree}, {Name: "a", Mode: ModeTree}}},
			{Path: "openspec/changes/archive", Presence: PresenceAbsent},
		},
		Files: []File{
			{Path: "openspec/specs/b/spec.md", Presence: PresencePresent, Mode: ModeRegular, Content: []byte("b")},
			{Path: "openspec/specs/a/spec.md", Presence: PresencePresent, Mode: ModeExecutable, Content: []byte("a")},
		},
	}
	snapshot := NewSnapshot(input)
	input.Changes[0] = "mutated"
	input.Directories[0].Entries[0].Name = "mutated"
	input.Files[0].Content[0] = 'X'

	if snapshot.Revision() != "abc123" || snapshot.Date() != "2026-12-29" {
		t.Fatalf("revision %q date %q", snapshot.Revision(), snapshot.Date())
	}
	if want := []string{"alpha", "zeta"}; !slices.Equal(snapshot.Changes(), want) {
		t.Fatalf("changes %q, want %q", snapshot.Changes(), want)
	}
	directories := snapshot.Directories()
	if directories[0].Path != "openspec/changes/archive" || directories[1].Path != "openspec/specs" {
		t.Fatalf("directories %+v", directories)
	}
	if want := []TreeEntry{{Name: "a", Mode: ModeTree}, {Name: "b", Mode: ModeTree}}; !slices.Equal(directories[1].Entries, want) {
		t.Fatalf("entries %+v", directories[1].Entries)
	}
	files := snapshot.Files()
	if files[0].Path != "openspec/specs/a/spec.md" || string(files[1].Content) != "b" {
		t.Fatalf("files %+v", files)
	}

	files[1].Content[0] = 'Y'
	directories[1].Entries[0].Name = "changed"
	changes := snapshot.Changes()
	changes[0] = "changed"
	file, ok := snapshot.File("openspec/specs/b/spec.md")
	if !ok || string(file.Content) != "b" || file.Mode != ModeRegular {
		t.Fatalf("file %+v found %t", file, ok)
	}
	directory, ok := snapshot.Directory("openspec/specs")
	if !ok || directory.Entries[0].Name != "a" {
		t.Fatalf("directory %+v found %t", directory, ok)
	}
	if snapshot.Changes()[0] != "alpha" {
		t.Fatal("Changes exposes internal state")
	}
}

func TestSnapshotLookupWithoutEntryIsUnavailable(t *testing.T) {
	snapshot := NewSnapshot(SnapshotInput{
		Directories: []Directory{{Path: "openspec/changes", Presence: PresenceAbsent}},
		Files:       []File{{Path: "openspec/specs/a/spec.md", Presence: PresenceAbsent}},
	})
	if file, ok := snapshot.File("openspec/specs/missing/spec.md"); ok || file.Presence != PresenceUnavailable || file.Path != "openspec/specs/missing/spec.md" {
		t.Fatalf("file %+v found %t", file, ok)
	}
	if directory, ok := snapshot.Directory("openspec/missing"); ok || directory.Presence != PresenceUnavailable {
		t.Fatalf("directory %+v found %t", directory, ok)
	}
	if file, ok := snapshot.File("openspec/specs/a/spec.md"); !ok || file.Presence != PresenceAbsent {
		t.Fatalf("absent file %+v found %t", file, ok)
	}
	if directory, ok := snapshot.Directory("openspec/changes"); !ok || directory.Presence != PresenceAbsent {
		t.Fatalf("absent directory %+v found %t", directory, ok)
	}
}

func TestPlanSortsAndCopiesEdits(t *testing.T) {
	after := &Content{Mode: ModeRegular, Bytes: []byte("new")}
	edits := []Edit{
		{Path: "openspec/specs/b/spec.md", Before: &Content{Mode: ModeRegular, Bytes: []byte("old")}, After: after},
		{Path: "openspec/changes/archive/2026-12-29-a/tasks.md", After: &Content{Mode: ModeExecutable, Bytes: []byte("tasks")}},
		{Path: "openspec/changes/a/tasks.md", Before: &Content{Mode: ModeExecutable, Bytes: []byte("tasks")}},
	}
	notices := []Diagnostic{
		{Class: ClassNotice, Code: CodeMissingScenario, Path: "b", Line: 2},
		{Class: ClassNotice, Code: CodeMissingScenario, Path: "a", Line: 9},
		{Class: ClassNotice, Code: CodeMissingScenario, Path: "b", Line: 1},
	}
	plan := NewPlan("abc123", "2026-12-29", edits, notices)
	after.Bytes[0] = 'X'
	edits[0].Path = "mutated"
	notices[0].Path = "mutated"

	got := plan.Edits()
	var paths []string
	for _, edit := range got {
		paths = append(paths, edit.Path)
	}
	if want := []string{"openspec/changes/a/tasks.md", "openspec/changes/archive/2026-12-29-a/tasks.md", "openspec/specs/b/spec.md"}; !slices.Equal(paths, want) {
		t.Fatalf("paths %q, want %q", paths, want)
	}
	if got[0].After != nil || got[1].Before != nil || got[1].After.Mode != ModeExecutable {
		t.Fatalf("move edits %+v %+v", got[0], got[1])
	}
	if string(got[2].After.Bytes) != "new" || string(got[2].Before.Bytes) != "old" {
		t.Fatalf("spec edit %q -> %q", got[2].Before.Bytes, got[2].After.Bytes)
	}
	got[2].After.Bytes[0] = 'Y'
	if string(plan.Edits()[2].After.Bytes) != "new" {
		t.Fatal("Edits exposes internal bytes")
	}
	var order []string
	for _, notice := range plan.Notices() {
		order = append(order, notice.Error())
	}
	want := []string{
		"a:9: notice missing-scenario",
		"b:1: notice missing-scenario",
		"b:2: notice missing-scenario",
	}
	if !slices.Equal(order, want) {
		t.Fatalf("notices %q, want %q", order, want)
	}
	if plan.Revision() != "abc123" || plan.Date() != "2026-12-29" {
		t.Fatalf("revision %q date %q", plan.Revision(), plan.Date())
	}
}

func TestResultOutcomes(t *testing.T) {
	notice := Diagnostic{Class: ClassNotice, Code: CodeMissingScenario, Path: "openspec/changes/a"}
	planned := Planned(NewPlan("r", "d", []Edit{{Path: "p", After: &Content{Mode: ModeRegular}}}, nil))
	noWork := Planned(NewPlan("r", "d", nil, []Diagnostic{notice}))
	unsupportedResult := Rejected([]Diagnostic{notice, {Class: ClassUnsupported, Code: CodeDuplicateRequirement, Path: "x"}})
	invalid := Rejected([]Diagnostic{{Class: ClassUnsupported, Code: CodeTitle, Path: "y"}, {Class: ClassInvalid, Code: CodeEncoding, Path: "x"}})

	for _, tc := range []struct {
		name    string
		result  Result
		outcome Outcome
		hasPlan bool
	}{
		{"planned", planned, OutcomePlanned, true},
		{"no work", noWork, OutcomeNoWork, true},
		{"unsupported", unsupportedResult, OutcomeUnsupported, false},
		{"invalid", invalid, OutcomeInvalid, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.result.Outcome() != tc.outcome {
				t.Fatalf("outcome %q, want %q", tc.result.Outcome(), tc.outcome)
			}
			plan, ok := tc.result.Plan()
			if ok != tc.hasPlan {
				t.Fatalf("plan available %t, want %t", ok, tc.hasPlan)
			}
			if !ok && len(plan.Edits()) != 0 {
				t.Fatal("rejected result exposes edits")
			}
		})
	}
	if plan, _ := noWork.Plan(); len(plan.Notices()) != 1 {
		t.Fatalf("no-work notices %+v", plan.Notices())
	}
	diagnostics := invalid.Diagnostics()
	if len(diagnostics) != 2 || diagnostics[0].Path != "x" {
		t.Fatalf("diagnostics %+v", diagnostics)
	}
	diagnostics[0].Path = "changed"
	if invalid.Diagnostics()[0].Path != "x" {
		t.Fatal("Diagnostics exposes internal state")
	}
}

func TestDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		diagnostic Diagnostic
		message    string
		blocking   bool
	}{
		{Diagnostic{Class: ClassUnsupported, Code: CodeDuplicateRequirement, Path: "spec.md", Line: 4, Detail: "Alpha"}, "spec.md:4: unsupported duplicate-requirement: Alpha", true},
		{Diagnostic{Class: ClassInvalid, Code: CodeEncoding, Path: "spec.md"}, "spec.md: invalid unsupported-encoding", true},
		{Diagnostic{Class: ClassNotice, Code: CodeMissingSection, Path: "spec.md", Detail: "Purpose"}, "spec.md: notice missing-section: Purpose", false},
	} {
		if got := tc.diagnostic.Error(); got != tc.message {
			t.Errorf("Error() = %q, want %q", got, tc.message)
		}
		if got := tc.diagnostic.Blocking(); got != tc.blocking {
			t.Errorf("%s: Blocking() = %t, want %t", tc.message, got, tc.blocking)
		}
	}
}
