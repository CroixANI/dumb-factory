package openspec

import (
	"slices"
	"testing"
)

func verifiedInput() SnapshotInput {
	input := planInput()
	addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
	return input
}

func verifiedEdits(t *testing.T, input SnapshotInput) []Edit {
	t.Helper()
	return mustPlan(t, input, OutcomePlanned).Edits()
}

func editIndex(t *testing.T, edits []Edit, path string) int {
	t.Helper()
	i := slices.IndexFunc(edits, func(edit Edit) bool { return edit.Path == path })
	if i < 0 {
		t.Fatalf("no edit for %s", path)
	}
	return i
}

func TestVerifyPlanAcceptsPlannerOutput(t *testing.T) {
	input := verifiedInput()
	if diagnostics := verifyPlan(NewSnapshot(input), verifiedEdits(t, input)); len(diagnostics) != 0 {
		t.Fatalf("diagnostics %v", diagnostics)
	}
}

func TestVerifyPlanRejectsInconsistentEdits(t *testing.T) {
	proposal := alphaSource + "/proposal.md"
	archived := alphaDestination + "/proposal.md"
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, []Edit) []Edit
		want   []string
	}{
		{
			name: "archived copy differs from its source",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				edits[editIndex(t, edits, archived)].After = &Content{Mode: ModeRegular, Bytes: []byte("changed\n")}
				return edits
			},
			want: []string{"invalid move-mismatch " + proposal},
		},
		{
			name: "archived copy changes mode",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				edits[editIndex(t, edits, archived)].After.Mode = ModeExecutable
				return edits
			},
			want: []string{"invalid move-mismatch " + proposal},
		},
		{
			name: "removal without an addition",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				return slices.Delete(edits, editIndex(t, edits, archived), editIndex(t, edits, archived)+1)
			},
			want: []string{"invalid move-mismatch " + proposal},
		},
		{
			name: "addition without a removal",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				return slices.Delete(edits, editIndex(t, edits, proposal), editIndex(t, edits, proposal)+1)
			},
			want: []string{"invalid move-mismatch " + archived},
		},
		{
			name: "removal differs from the snapshot",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				changed := &Content{Mode: ModeRegular, Bytes: []byte("other\n")}
				edits[editIndex(t, edits, proposal)].Before = changed
				edits[editIndex(t, edits, archived)].After = changed
				return edits
			},
			want: []string{"invalid stale-content " + proposal},
		},
		{
			name: "spec before differs from the snapshot",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				edits[editIndex(t, edits, sharedSpecPath)].Before.Bytes = capabilitySpec("shared", requirementBlock("One"))
				return edits
			},
			want: []string{"invalid stale-content " + sharedSpecPath},
		},
		{
			name: "spec replaced as a new file",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				edits[editIndex(t, edits, sharedSpecPath)].Before = nil
				return edits
			},
			want: []string{"invalid destination-exists " + sharedSpecPath},
		},
		{
			name: "spec result is invalid",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				edits[editIndex(t, edits, sharedSpecPath)].After.Bytes = capabilitySpec("other", requirementBlock("One"))
				return edits
			},
			want: []string{"unsupported title " + sharedSpecPath},
		},
		{
			name: "spec result keeps a delta heading",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				edits[editIndex(t, edits, sharedSpecPath)].After.Bytes = joinDocument(capabilitySpec("shared", requirementBlock("One")), deltaDocument(deltaSection(addedTitle, requirementBlock("Two"))))
				return edits
			},
			want: []string{"unsupported delta-heading " + sharedSpecPath},
		},
		{
			name: "spec removed",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				edits[editIndex(t, edits, sharedSpecPath)].After = nil
				return edits
			},
			want: []string{"invalid unexpected-edit " + sharedSpecPath},
		},
		{
			name: "duplicate edit",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				return append(edits, edits[editIndex(t, edits, archived)])
			},
			want: []string{"invalid duplicate-edit " + archived},
		},
		{
			name: "case alias",
			mutate: func(_ *testing.T, edits []Edit) []Edit {
				return append(edits, Edit{Path: alphaDestination + "/Proposal.md", After: &Content{Mode: ModeRegular, Bytes: []byte("x")}})
			},
			want: []string{
				"invalid case-alias " + alphaDestination + "/Proposal.md",
				"invalid move-mismatch " + alphaDestination + "/Proposal.md",
			},
		},
		{
			name: "edit beneath a planned file",
			mutate: func(_ *testing.T, edits []Edit) []Edit {
				return append(edits, Edit{Path: archived + "/nested.md", After: &Content{Mode: ModeRegular, Bytes: []byte("x")}})
			},
			want: []string{"invalid path-conflict " + archived + "/nested.md"},
		},
		{
			name: "edit outside the archive scope",
			mutate: func(_ *testing.T, edits []Edit) []Edit {
				return append(edits,
					Edit{Path: "openspec/config.yaml", After: &Content{Mode: ModeRegular, Bytes: []byte("x")}},
					Edit{Path: changesPath + "/beta/proposal.md", Before: &Content{Mode: ModeRegular, Bytes: []byte("x")}},
					Edit{Path: archivePath + "/2026-12-28-alpha/proposal.md", After: &Content{Mode: ModeRegular, Bytes: []byte("x")}},
				)
			},
			want: []string{
				"invalid unexpected-edit openspec/changes/archive/2026-12-28-alpha/proposal.md",
				"invalid unexpected-edit openspec/changes/beta/proposal.md",
				"invalid unexpected-edit openspec/config.yaml",
			},
		},
		{
			name: "unsafe paths",
			mutate: func(_ *testing.T, edits []Edit) []Edit {
				content := &Content{Mode: ModeRegular, Bytes: []byte("x")}
				return append(edits,
					Edit{Path: "README.md", After: content},
					Edit{Path: alphaDestination + "/../escape.md", After: content},
					Edit{Path: alphaDestination + "//empty.md", After: content},
					Edit{Path: "", After: content},
				)
			},
			want: []string{
				"invalid unsafe-path ",
				"invalid unsafe-path README.md",
				"invalid unsafe-path " + alphaDestination + "/../escape.md",
				"invalid unsafe-path " + alphaDestination + "//empty.md",
			},
		},
		{
			name: "unsafe modes",
			mutate: func(t *testing.T, edits []Edit) []Edit {
				edits[editIndex(t, edits, proposal)].Before = &Content{Mode: ModeSymlink, Bytes: []byte("# Proposal alpha\n")}
				edits[editIndex(t, edits, archived)].After = &Content{Mode: ModeGitlink, Bytes: []byte("# Proposal alpha\n")}
				return edits
			},
			want: []string{"invalid unsafe-mode " + proposal, "invalid unsafe-mode " + archived},
		},
		{
			name: "empty edit",
			mutate: func(_ *testing.T, edits []Edit) []Edit {
				return append(edits, Edit{Path: alphaDestination + "/empty.md"})
			},
			want: []string{"invalid unexpected-edit " + alphaDestination + "/empty.md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := verifiedInput()
			edits := tc.mutate(t, verifiedEdits(t, input))
			got := diagnosticKeys(sortedDiagnostics(verifyPlan(NewSnapshot(input), edits)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("diagnostics %q, want %q", got, tc.want)
			}
		})
	}
}

func joinDocument(parts ...[]byte) []byte {
	var joined []byte
	for _, part := range parts {
		joined = append(joined, part...)
	}
	return joined
}

func TestPlanArchiveRejectsCrossFileInconsistency(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SnapshotInput)
		want   []string
	}{
		{
			name: "file recorded inside an unlisted destination",
			mutate: func(input *SnapshotInput) {
				input.Files = append(input.Files, blob(alphaDestination+"/proposal.md", ModeRegular, "# Proposal alpha\n"))
			},
			want: []string{"invalid inconsistent-inventory " + alphaDestination + "/proposal.md"},
		},
		{
			name: "directory recorded inside an unlisted destination",
			mutate: func(input *SnapshotInput) {
				input.Directories = append(input.Directories, listing(alphaDestination+"/specs", tree("shared")))
			},
			want: []string{"invalid inconsistent-inventory " + alphaDestination + "/specs"},
		},
		{
			name: "file recorded inside an absent archive",
			mutate: func(input *SnapshotInput) {
				replaceDirectory(input, listing(changesPath, tree("alpha")))
				replaceDirectory(input, Directory{Path: archivePath, Presence: PresenceAbsent})
				input.Files = append(input.Files, blob(alphaDestination+"/specs/shared/spec.md", ModeRegular, "x"))
			},
			want: []string{"invalid inconsistent-inventory " + alphaDestination + "/specs/shared/spec.md"},
		},
		{
			name: "file recorded inside an unlisted capability",
			mutate: func(input *SnapshotInput) {
				input.Files = append(input.Files, blob(specsPath+"/fresh/notes.md", ModeRegular, "notes\n"))
			},
			want: []string{"invalid inconsistent-inventory " + specsPath + "/fresh/notes.md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := planInput()
			addChange(&input, "alpha",
				delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha"))),
				delta("shared", deltaSection(modifiedTitle, changedBlock("One"))),
			)
			tc.mutate(&input)
			assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeInvalid, tc.want)
		})
	}
}

func TestPlanArchiveRejectsLateFailure(t *testing.T) {
	t.Run("second change empties a valid first result", func(t *testing.T) {
		input := planInput()
		addChange(&input, "alpha",
			delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha"))),
			delta("shared", deltaSection(removedTitle, []string{"### Requirement: One"})),
		)
		addChange(&input, "beta", delta("shared", deltaSection(removedTitle, []string{"### Requirement: Two", "", "### Requirement: Three"})))
		assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeUnsupported, []string{"unsupported empty-requirements " + sharedSpecPath})
	})
	t.Run("final validation after valid deltas", func(t *testing.T) {
		input := planInput()
		addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
		addChange(&input, "beta", delta("shared", deltaSection(modifiedTitle, changedBlock("Two"))))
		input.Files = append(input.Files, blob(archivePath+"/2026-12-29-beta/proposal.md", ModeRegular, "# Proposal beta\n"))
		assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeInvalid, []string{
			"invalid inconsistent-inventory " + archivePath + "/2026-12-29-beta/proposal.md",
		})
	})
}

func TestPlanArchiveClassifiesMixedFailures(t *testing.T) {
	input := planInput()
	addEntry(&input, specsPath, tree("other"))
	input.Directories = append(input.Directories, listing(specsPath+"/other", regular(specFileName)))
	addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("Missing"))))
	addChange(&input, "beta", delta("other", deltaSection(modifiedTitle, changedBlock("One"))))
	assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeInvalid, []string{
		"unsupported missing-target " + deltaPath("alpha", "shared"),
		"invalid unavailable " + specsPath + "/other/spec.md",
	})
}

func TestPlanArchiveRejectsUnsafeInputWithValidDeltas(t *testing.T) {
	input := planInput()
	addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
	addEntry(&input, alphaSource, TreeEntry{Name: "link", Mode: ModeSymlink})
	addChange(&input, "beta", delta("shared", deltaSection(modifiedTitle, changedBlock("Two"))))
	addEntry(&input, changesPath+"/beta", regular(".git"))
	assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeInvalid, []string{
		"invalid unsafe-mode " + alphaSource + "/link",
		"invalid unsafe-path openspec/changes/beta/.git",
	})
}
