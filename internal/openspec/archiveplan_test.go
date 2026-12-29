package openspec

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	sharedSpecPath = "openspec/specs/shared/spec.md"
	freshSpecPath  = "openspec/specs/fresh/spec.md"
)

type deltaFixture struct {
	capability string
	source     []byte
}

func joinBlocks(blocks ...[]string) []string {
	var lines []string
	for i, block := range blocks {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, block...)
	}
	return lines
}

func capabilitySpec(name string, blocks ...[]string) []byte {
	header := []string{"# " + name + " Specification", "", "## Purpose", "", "Purpose text.", "", "## Requirements", ""}
	return document(joinLines(header, joinBlocks(blocks...))...)
}

func changedBlock(name string) []string {
	block := requirementBlock(name)
	block[1] = name + " changed text."
	return block
}

func deltaSection(title string, blocks ...[]string) []string {
	return joinLines([]string{"## " + title, ""}, joinBlocks(blocks...))
}

func renameSection(from, to string) []string {
	return []string{"## RENAMED Requirements", "", "- FROM: `### Requirement: " + from + "`", "- TO: `### Requirement: " + to + "`"}
}

func deltaDocument(sections ...[]string) []byte {
	return document(joinBlocks(sections...)...)
}

func purposeSection() []string {
	return []string{"## Purpose", "", "Purpose text."}
}

func delta(capability string, sections ...[]string) deltaFixture {
	return deltaFixture{capability: capability, source: deltaDocument(sections...)}
}

func sharedSpec() []byte {
	return capabilitySpec("shared", requirementBlock("One"), requirementBlock("Two"), requirementBlock("Three"))
}

func deltaPath(change, capability string) string {
	return changesPath + "/" + change + "/specs/" + capability + "/spec.md"
}

func planInput() SnapshotInput {
	return SnapshotInput{
		Revision: "0123456789abcdef0123456789abcdef01234567",
		Date:     "2026-12-29",
		Directories: []Directory{
			listing(openspecPath, tree("changes"), tree("specs"), regular("config.yaml")),
			listing(changesPath, tree("archive")),
			listing(archivePath, regular(".gitkeep")),
			listing(specsPath, tree("shared")),
			listing(specsPath+"/shared", regular("spec.md")),
		},
		Files: []File{blob(sharedSpecPath, ModeRegular, string(sharedSpec()))},
	}
}

func addChange(input *SnapshotInput, name string, deltas ...deltaFixture) {
	source := changesPath + "/" + name
	input.Changes = append(input.Changes, name)
	addEntry(input, changesPath, tree(name))
	entries := []TreeEntry{regular("proposal.md")}
	input.Files = append(input.Files, blob(source+"/proposal.md", ModeRegular, "# Proposal "+name+"\n"))
	if len(deltas) > 0 {
		entries = append(entries, tree(specsName))
		var capabilities []TreeEntry
		for _, fixture := range deltas {
			capabilities = append(capabilities, tree(fixture.capability))
			input.Directories = append(input.Directories, listing(source+"/specs/"+fixture.capability, regular(specFileName)))
			input.Files = append(input.Files, blob(deltaPath(name, fixture.capability), ModeRegular, string(fixture.source)))
		}
		input.Directories = append(input.Directories, listing(source+"/specs", capabilities...))
	}
	input.Directories = append(input.Directories, listing(source, entries...))
}

func mustPlan(t *testing.T, input SnapshotInput, outcome Outcome) Plan {
	t.Helper()
	result := PlanArchive(NewSnapshot(input))
	if result.Outcome() != outcome {
		t.Fatalf("outcome %q, want %q; diagnostics %v", result.Outcome(), outcome, result.Diagnostics())
	}
	plan, ok := result.Plan()
	if !ok {
		t.Fatal("plan unavailable")
	}
	return plan
}

func findEdit(t *testing.T, plan Plan, path string) Edit {
	t.Helper()
	for _, edit := range plan.Edits() {
		if edit.Path == path {
			return edit
		}
	}
	t.Fatalf("no edit for %s", path)
	return Edit{}
}

func editPaths(plan Plan) []string {
	var paths []string
	for _, edit := range plan.Edits() {
		paths = append(paths, edit.Path)
	}
	return paths
}

func disjointInput() SnapshotInput {
	input := planInput()
	addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
	addChange(&input, "beta", delta("shared",
		deltaSection(modifiedTitle, changedBlock("Second")),
		renameSection("Two", "Second"),
	))
	addChange(&input, "gamma",
		delta("shared", deltaSection(addedTitle, requirementBlock("Four")), deltaSection(modifiedTitle, changedBlock("Three"))),
		delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha"))),
	)
	return input
}

func TestPlanArchiveCombinesDisjointChanges(t *testing.T) {
	plan := mustPlan(t, disjointInput(), OutcomePlanned)

	shared := findEdit(t, plan, sharedSpecPath)
	if shared.Before == nil || string(shared.Before.Bytes) != string(sharedSpec()) || shared.Before.Mode != ModeRegular {
		t.Fatalf("before %+v", shared.Before)
	}
	want := capabilitySpec("shared", changedBlock("One"), changedBlock("Second"), changedBlock("Three"), requirementBlock("Four"))
	if shared.After == nil || string(shared.After.Bytes) != string(want) || shared.After.Mode != ModeRegular {
		t.Fatalf("after\n%q\nwant\n%q", shared.After.Bytes, want)
	}

	fresh := findEdit(t, plan, freshSpecPath)
	wantFresh := capabilitySpec("fresh", requirementBlock("Alpha"))
	if fresh.Before != nil || fresh.After == nil || string(fresh.After.Bytes) != string(wantFresh) || fresh.After.Mode != ModeRegular {
		t.Fatalf("fresh edit %+v", fresh)
	}

	wantPaths := []string{
		"openspec/changes/alpha/proposal.md",
		deltaPath("alpha", "shared"),
		"openspec/changes/archive/2026-12-29-alpha/proposal.md",
		"openspec/changes/archive/2026-12-29-alpha/specs/shared/spec.md",
		"openspec/changes/archive/2026-12-29-beta/proposal.md",
		"openspec/changes/archive/2026-12-29-beta/specs/shared/spec.md",
		"openspec/changes/archive/2026-12-29-gamma/proposal.md",
		"openspec/changes/archive/2026-12-29-gamma/specs/fresh/spec.md",
		"openspec/changes/archive/2026-12-29-gamma/specs/shared/spec.md",
		"openspec/changes/beta/proposal.md",
		deltaPath("beta", "shared"),
		"openspec/changes/gamma/proposal.md",
		deltaPath("gamma", "fresh"),
		deltaPath("gamma", "shared"),
		freshSpecPath,
		sharedSpecPath,
	}
	if got := editPaths(plan); !slices.Equal(got, wantPaths) {
		t.Fatalf("paths\n%q\nwant\n%q", got, wantPaths)
	}
	moved := findEdit(t, plan, "openspec/changes/archive/2026-12-29-beta/specs/shared/spec.md")
	source := findEdit(t, plan, deltaPath("beta", "shared"))
	if moved.After == nil || source.Before == nil || string(moved.After.Bytes) != string(source.Before.Bytes) {
		t.Fatal("archived delta differs from its source")
	}
	if len(plan.Notices()) != 0 {
		t.Fatalf("notices %v", plan.Notices())
	}
}

func TestPlanArchiveIsIndependentOfInputOrder(t *testing.T) {
	build := func(permute func(*SnapshotInput)) Result {
		input := disjointInput()
		input.Changes = append(input.Changes, "absent")
		if permute != nil {
			permute(&input)
		}
		return PlanArchive(NewSnapshot(input))
	}
	reverse := func(input *SnapshotInput) {
		slices.Reverse(input.Changes)
		slices.Reverse(input.Directories)
		slices.Reverse(input.Files)
		for i := range input.Directories {
			slices.Reverse(input.Directories[i].Entries)
		}
	}
	permutations := map[string]func(*SnapshotInput){
		"reversed": reverse,
		"repeated names": func(input *SnapshotInput) {
			input.Changes = []string{"gamma", "absent", "beta", "gamma", "alpha", "beta"}
		},
		"rotated": func(input *SnapshotInput) {
			input.Changes = append(input.Changes[1:], input.Changes[0])
			input.Files = append(input.Files[2:], input.Files[:2]...)
			input.Directories = append(input.Directories[3:], input.Directories[:3]...)
		},
	}
	baseline := build(nil)
	if baseline.Outcome() != OutcomePlanned {
		t.Fatalf("outcome %q diagnostics %v", baseline.Outcome(), baseline.Diagnostics())
	}
	plan, _ := baseline.Plan()
	if got := diagnosticKeys(plan.Notices()); !slices.Equal(got, []string{"notice absent-change openspec/changes/absent"}) {
		t.Fatalf("notices %q", got)
	}
	for name, permute := range permutations {
		t.Run(name, func(t *testing.T) {
			if got := build(permute); !reflect.DeepEqual(got, baseline) {
				t.Fatalf("result differs\n%+v\nwant\n%+v", got, baseline)
			}
		})
	}
}

func TestPlanArchiveCreatesCapability(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SnapshotInput)
	}{
		{name: "capability directory absent"},
		{
			name: "specs directory absent",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(openspecPath, tree("changes")))
				replaceDirectory(input, Directory{Path: specsPath, Presence: PresenceAbsent})
				removeDirectory(input, specsPath+"/shared")
				removeFile(input, sharedSpecPath)
			},
		},
		{
			name: "capability directory without a spec",
			mutate: func(input *SnapshotInput) {
				addEntry(input, specsPath, tree("fresh"))
				input.Directories = append(input.Directories, listing(specsPath+"/fresh", regular("notes.md")))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := planInput()
			if tc.mutate != nil {
				tc.mutate(&input)
			}
			addChange(&input, "alpha", delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha"), requirementBlock("Beta"))))
			edit := findEdit(t, mustPlan(t, input, OutcomePlanned), freshSpecPath)
			want := capabilitySpec("fresh", requirementBlock("Alpha"), requirementBlock("Beta"))
			if edit.Before != nil || edit.After == nil || string(edit.After.Bytes) != string(want) || edit.After.Mode != ModeRegular {
				t.Fatalf("edit %+v", edit)
			}
		})
	}
}

func TestPlanArchivePreservesExecutableSpecMode(t *testing.T) {
	input := planInput()
	replaceDirectory(&input, listing(specsPath+"/shared", executable("spec.md")))
	replaceFile(&input, blob(sharedSpecPath, ModeExecutable, string(sharedSpec())))
	addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("Two"))))
	edit := findEdit(t, mustPlan(t, input, OutcomePlanned), sharedSpecPath)
	if edit.Before.Mode != ModeExecutable || edit.After.Mode != ModeExecutable {
		t.Fatalf("modes %q %q", edit.Before.Mode, edit.After.Mode)
	}
}

func TestPlanArchiveSkipsIdenticalSpec(t *testing.T) {
	input := planInput()
	addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, requirementBlock("Two"))))
	addChange(&input, "beta", delta("shared", deltaSection(modifiedTitle, requirementBlock("Three"))))
	plan := mustPlan(t, input, OutcomePlanned)
	if slices.Contains(editPaths(plan), sharedSpecPath) {
		t.Fatal("plan writes an identical spec")
	}
	if len(plan.Edits()) != 8 {
		t.Fatalf("edit count %d", len(plan.Edits()))
	}
	if got := diagnosticKeys(plan.Notices()); !slices.Equal(got, []string{"notice identical-spec " + sharedSpecPath}) {
		t.Fatalf("notices %q", got)
	}
}

func TestPlanArchiveMissingSources(t *testing.T) {
	t.Run("all absent", func(t *testing.T) {
		input := planInput()
		input.Changes = []string{"missing", "gone", "missing"}
		plan := mustPlan(t, input, OutcomeNoWork)
		if len(plan.Edits()) != 0 {
			t.Fatalf("edits %v", plan.Edits())
		}
		want := []string{"notice absent-change openspec/changes/gone", "notice absent-change openspec/changes/missing"}
		if got := diagnosticKeys(plan.Notices()); !slices.Equal(got, want) {
			t.Fatalf("notices %q, want %q", got, want)
		}
	})
	t.Run("one absent", func(t *testing.T) {
		input := planInput()
		addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
		input.Changes = append(input.Changes, "gone")
		plan := mustPlan(t, input, OutcomePlanned)
		if !slices.Contains(editPaths(plan), sharedSpecPath) {
			t.Fatal("spec edit missing")
		}
		if got := diagnosticKeys(plan.Notices()); !slices.Equal(got, []string{"notice absent-change openspec/changes/gone"}) {
			t.Fatalf("notices %q", got)
		}
	})
	t.Run("no selected changes", func(t *testing.T) {
		plan := mustPlan(t, planInput(), OutcomeNoWork)
		if len(plan.Edits()) != 0 || len(plan.Notices()) != 0 {
			t.Fatalf("plan %+v", plan)
		}
	})
}

func TestPlanArchiveRejectsOverlappingChanges(t *testing.T) {
	alphaShared := "unsupported overlapping-changes " + deltaPath("beta", "shared")
	for _, tc := range []struct {
		name  string
		alpha []deltaFixture
		beta  []deltaFixture
		want  []string
	}{
		{
			name:  "same requirement modified",
			alpha: []deltaFixture{delta("shared", deltaSection(modifiedTitle, changedBlock("Two")))},
			beta:  []deltaFixture{delta("shared", deltaSection(modifiedTitle, changedBlock("Two")))},
			want:  []string{alphaShared},
		},
		{
			name:  "rename source reused",
			alpha: []deltaFixture{delta("shared", renameSection("Two", "Second"))},
			beta:  []deltaFixture{delta("shared", deltaSection(removedTitle, []string{"### Requirement: Two"}))},
			want:  []string{alphaShared},
		},
		{
			name:  "rename destination reused",
			alpha: []deltaFixture{delta("shared", renameSection("Two", "Second"))},
			beta:  []deltaFixture{delta("shared", deltaSection(addedTitle, requirementBlock("Second")))},
			want:  []string{alphaShared},
		},
		{
			name:  "modify after a rename in another change",
			alpha: []deltaFixture{delta("shared", renameSection("Two", "Second"))},
			beta:  []deltaFixture{delta("shared", deltaSection(modifiedTitle, changedBlock("Second")))},
			want:  []string{alphaShared},
		},
		{
			name:  "removed then added",
			alpha: []deltaFixture{delta("shared", deltaSection(removedTitle, []string{"### Requirement: One"}))},
			beta:  []deltaFixture{delta("shared", deltaSection(addedTitle, requirementBlock("One")))},
			want:  []string{alphaShared},
		},
		{
			name:  "shared creation",
			alpha: []deltaFixture{delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha")))},
			beta:  []deltaFixture{delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Beta")))},
			want: []string{
				"unsupported competing-creation " + deltaPath("alpha", "fresh"),
				"unsupported competing-creation " + deltaPath("beta", "fresh"),
			},
		},
		{
			name:  "shared creation of one requirement",
			alpha: []deltaFixture{delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha")))},
			beta:  []deltaFixture{delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha")))},
			want:  []string{"unsupported overlapping-changes " + deltaPath("beta", "fresh")},
		},
		{
			name: "overlap beside a valid capability",
			alpha: []deltaFixture{
				delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha"))),
				delta("shared", deltaSection(modifiedTitle, changedBlock("One"))),
			},
			beta: []deltaFixture{delta("shared", deltaSection(modifiedTitle, changedBlock("One")))},
			want: []string{alphaShared},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := planInput()
			addChange(&input, "alpha", tc.alpha...)
			addChange(&input, "beta", tc.beta...)
			assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeUnsupported, tc.want)
		})
	}
}

func TestPlanArchiveRejectsUnsupportedContent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SnapshotInput)
		want   []string
	}{
		{
			name: "missing target",
			mutate: func(input *SnapshotInput) {
				addChange(input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
				addChange(input, "beta", delta("shared", deltaSection(modifiedTitle, changedBlock("Missing"))))
			},
			want: []string{"unsupported missing-target " + deltaPath("beta", "shared")},
		},
		{
			name: "malformed delta",
			mutate: func(input *SnapshotInput) {
				addChange(input, "alpha", deltaFixture{capability: "shared", source: document("## ADDED Requirements")})
			},
			want: []string{"unsupported empty-requirements " + deltaPath("alpha", "shared")},
		},
		{
			name: "capability without a delta",
			mutate: func(input *SnapshotInput) {
				addChange(input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
				replaceDirectory(input, listing(changesPath+"/alpha/specs/shared", regular("notes.md")))
				removeFile(input, deltaPath("alpha", "shared"))
				input.Files = append(input.Files, blob(changesPath+"/alpha/specs/shared/notes.md", ModeRegular, "notes\n"))
			},
			want: []string{"unsupported missing-delta openspec/changes/alpha/specs/shared"},
		},
		{
			name: "invalid capability name",
			mutate: func(input *SnapshotInput) {
				addChange(input, "alpha", delta("Shared_Spec", deltaSection(modifiedTitle, changedBlock("One"))))
			},
			want: []string{"unsupported capability-name " + deltaPath("alpha", "Shared_Spec")},
		},
		{
			name: "defect in the main spec",
			mutate: func(input *SnapshotInput) {
				defective := capabilitySpec("shared", requirementBlock("One"), []string{"### Requirement: Bare", "No scenario."})
				replaceFile(input, blob(sharedSpecPath, ModeRegular, string(defective)))
				addChange(input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
			},
			want: []string{"unsupported missing-scenario " + sharedSpecPath},
		},
		{
			name: "purpose differs",
			mutate: func(input *SnapshotInput) {
				addChange(input, "alpha", delta("shared", []string{"## Purpose", "", "Other purpose."}, deltaSection(modifiedTitle, changedBlock("One"))))
			},
			want: []string{"unsupported purpose-mismatch " + deltaPath("alpha", "shared")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := planInput()
			tc.mutate(&input)
			assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeUnsupported, tc.want)
		})
	}
}

func TestPlanArchiveRejectsInvalidMainSpecState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SnapshotInput)
		want   []string
	}{
		{
			name:   "spec content unavailable",
			mutate: func(input *SnapshotInput) { removeFile(input, sharedSpecPath) },
			want:   []string{"invalid unavailable " + sharedSpecPath},
		},
		{
			name: "capability listing unavailable",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, Directory{Path: specsPath + "/shared", Presence: PresenceUnavailable})
			},
			want: []string{"invalid unavailable " + specsPath + "/shared"},
		},
		{
			name: "specs listing unavailable",
			mutate: func(input *SnapshotInput) {
				removeDirectory(input, specsPath)
			},
			want: []string{"invalid unavailable " + specsPath},
		},
		{
			name: "spec recorded but not listed",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(specsPath+"/shared", regular("notes.md")))
			},
			want: []string{"invalid inconsistent-inventory " + sharedSpecPath},
		},
		{
			name: "spec recorded under an absent capability",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(specsPath, tree("other")))
				removeDirectory(input, specsPath+"/shared")
			},
			want: []string{"invalid inconsistent-inventory " + sharedSpecPath},
		},
		{
			name: "case alias of the spec",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(specsPath+"/shared", regular("Spec.md")))
				removeFile(input, sharedSpecPath)
			},
			want: []string{"invalid case-alias " + sharedSpecPath},
		},
		{
			name: "case alias of the capability",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(specsPath, tree("Shared")))
				removeDirectory(input, specsPath+"/shared")
				removeFile(input, sharedSpecPath)
			},
			want: []string{"invalid case-alias " + specsPath + "/shared"},
		},
		{
			name: "spec is a tree",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(specsPath+"/shared", tree("spec.md")))
				removeFile(input, sharedSpecPath)
			},
			want: []string{"invalid path-conflict " + sharedSpecPath},
		},
		{
			name: "spec is a symlink",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(specsPath+"/shared", TreeEntry{Name: "spec.md", Mode: ModeSymlink}))
			},
			want: []string{"invalid unsafe-mode " + sharedSpecPath},
		},
		{
			name: "capability is a file",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(specsPath, regular("shared")))
				removeDirectory(input, specsPath+"/shared")
				removeFile(input, sharedSpecPath)
			},
			want: []string{"invalid path-conflict " + specsPath + "/shared"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := planInput()
			tc.mutate(&input)
			addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
			assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeInvalid, tc.want)
		})
	}
}

func TestPlanArchiveRejectsInvalidMoves(t *testing.T) {
	input := planInput()
	addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
	addEntry(&input, archivePath, tree("2026-12-29-alpha"))
	assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeInvalid, []string{"invalid destination-exists " + alphaDestination})
}

func TestDeltaLocation(t *testing.T) {
	for _, tc := range []struct {
		path string
		want []string
	}{
		{path: "openspec/changes/a/specs/cap/spec.md", want: []string{"a", "cap", "spec.md"}},
		{path: "openspec/changes/a/specs/cap/nested/spec.md", want: []string{"a", "cap", "nested/spec.md"}},
		{path: "openspec/changes/a/specs/.gitkeep"},
		{path: "openspec/changes/a/tasks.md"},
		{path: "openspec/changes/a/design/cap/spec.md"},
		{path: "openspec/specs/cap/spec.md"},
	} {
		change, capability, rest, ok := deltaLocation(tc.path)
		got := []string{change, capability, rest}
		if !ok {
			got = nil
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("deltaLocation(%q) = %q, want %q", tc.path, strings.Join(got, ","), strings.Join(tc.want, ","))
		}
	}
}
