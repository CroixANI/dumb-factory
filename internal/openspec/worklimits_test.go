package openspec

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
)

func addFillers(input *SnapshotInput, change string, count, size int) {
	source := changesPath + "/" + change
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("note-%03d.md", i)
		addEntry(input, source, regular(name))
		input.Files = append(input.Files, File{
			Path:     source + "/" + name,
			Presence: PresencePresent,
			Mode:     ModeRegular,
			Content:  bytes.Repeat([]byte("n"), size),
		})
	}
}

func snapshotBytes(input SnapshotInput) int {
	total := 0
	for _, file := range input.Files {
		total += len(file.Content)
	}
	return total
}

func budgetInput(withCreation bool, fillers int) SnapshotInput {
	input := planInput()
	deltas := []deltaFixture{delta("shared", deltaSection(modifiedTitle, changedBlock("One")))}
	if withCreation {
		deltas = append(deltas, delta("fresh", purposeSection(), deltaSection(addedTitle, requirementBlock("Alpha"))))
	}
	addChange(&input, "alpha", deltas...)
	addFillers(&input, "alpha", fillers, 1)
	return input
}

func TestPlanArchiveEditBudget(t *testing.T) {
	t.Run("512 paths", func(t *testing.T) {
		plan := mustPlan(t, budgetInput(true, 252), OutcomePlanned)
		paths := editPaths(plan)
		if len(paths) != maxEditPaths {
			t.Fatalf("edit count %d", len(paths))
		}
		for _, path := range []string{sharedSpecPath, freshSpecPath, alphaSource + "/note-251.md", alphaDestination + "/note-251.md"} {
			if !slices.Contains(paths, path) {
				t.Fatalf("missing edit %s", path)
			}
		}
	})
	t.Run("513 paths", func(t *testing.T) {
		result := PlanArchive(NewSnapshot(budgetInput(false, 254)))
		assertRejected(t, result, OutcomeUnsupported, []string{"unsupported edit-budget "})
		if detail := result.Diagnostics()[0].Detail; detail != "513 edit paths exceed the limit of 512" {
			t.Fatalf("detail %q", detail)
		}
	})
	t.Run("moves alone", func(t *testing.T) {
		input := planInput()
		addChange(&input, "alpha")
		addFillers(&input, "alpha", 256, 1)
		assertRejected(t, PlanArchiveMoves(NewSnapshot(input)), OutcomeUnsupported, []string{"unsupported edit-budget "})
	})
	t.Run("over budget with invalid state", func(t *testing.T) {
		input := budgetInput(false, 254)
		input.Files = append(input.Files, blob(alphaDestination+"/stale.md", ModeRegular, "stale\n"))
		assertRejected(t, PlanArchive(NewSnapshot(input)), OutcomeInvalid, []string{
			"unsupported edit-budget ",
			"invalid inconsistent-inventory " + alphaDestination + "/stale.md",
		})
	})
}

func TestPlanArchiveWorkLimits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*SnapshotInput)
		outcome Outcome
		want    []string
	}{
		{
			name: "selected changes at the limit",
			mutate: func(input *SnapshotInput) {
				for i := len(input.Changes); i < maxSelectedChanges; i++ {
					input.Changes = append(input.Changes, fmt.Sprintf("absent-%02d", i))
				}
			},
			outcome: OutcomePlanned,
		},
		{
			name: "too many selected changes",
			mutate: func(input *SnapshotInput) {
				for i := len(input.Changes); i <= maxSelectedChanges; i++ {
					input.Changes = append(input.Changes, fmt.Sprintf("absent-%02d", i))
				}
			},
			want: []string{"unsupported work-limit " + changesPath},
		},
		{
			name: "directory entries at the limit",
			mutate: func(input *SnapshotInput) {
				for i := 1; i < maxDirectoryEntries; i++ {
					addEntry(input, archivePath, tree(fmt.Sprintf("2026-01-01-old-%04d", i)))
				}
			},
			outcome: OutcomePlanned,
		},
		{
			name: "too many directory entries",
			mutate: func(input *SnapshotInput) {
				for i := 1; i <= maxDirectoryEntries; i++ {
					addEntry(input, archivePath, tree(fmt.Sprintf("2026-01-01-old-%04d", i)))
				}
			},
			want: []string{"unsupported work-limit " + archivePath},
		},
		{
			name:    "file at the size limit",
			mutate:  func(input *SnapshotInput) { addFillers(input, "alpha", 1, maxFileBytes) },
			outcome: OutcomePlanned,
		},
		{
			name:   "file over the size limit",
			mutate: func(input *SnapshotInput) { addFillers(input, "alpha", 1, maxFileBytes+1) },
			want:   []string{"unsupported work-limit " + alphaSource + "/note-000.md"},
		},
		{
			name: "snapshot at the byte limit",
			mutate: func(input *SnapshotInput) {
				remaining := maxSnapshotBytes - snapshotBytes(*input)
				addFillers(input, "alpha", remaining/maxFileBytes, maxFileBytes)
				addEntry(input, alphaSource, regular("rest.md"))
				input.Files = append(input.Files, File{Path: alphaSource + "/rest.md", Presence: PresencePresent, Mode: ModeRegular, Content: make([]byte, remaining%maxFileBytes)})
			},
			outcome: OutcomePlanned,
		},
		{
			name: "snapshot over the byte limit",
			mutate: func(input *SnapshotInput) {
				remaining := maxSnapshotBytes - snapshotBytes(*input)
				addFillers(input, "alpha", remaining/maxFileBytes, maxFileBytes)
				addEntry(input, alphaSource, regular("rest.md"))
				input.Files = append(input.Files, File{Path: alphaSource + "/rest.md", Presence: PresencePresent, Mode: ModeRegular, Content: make([]byte, remaining%maxFileBytes+1)})
			},
			want: []string{"unsupported work-limit "},
		},
		{
			name:    "records at the limit",
			mutate:  func(input *SnapshotInput) { addAbsentRecords(input, maxSnapshotRecords) },
			outcome: OutcomePlanned,
		},
		{
			name:   "too many records",
			mutate: func(input *SnapshotInput) { addAbsentRecords(input, maxSnapshotRecords+1) },
			want:   []string{"unsupported work-limit "},
		},
		{
			name: "limit beside invalid state",
			mutate: func(input *SnapshotInput) {
				input.Revision = ""
				addFillers(input, "alpha", 1, maxFileBytes+1)
			},
			outcome: OutcomeInvalid,
			want:    []string{"invalid revision ", "unsupported work-limit " + alphaSource + "/note-000.md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := planInput()
			addChange(&input, "alpha", delta("shared", deltaSection(modifiedTitle, changedBlock("One"))))
			tc.mutate(&input)
			if tc.outcome == OutcomePlanned {
				mustPlan(t, input, OutcomePlanned)
				return
			}
			outcome := tc.outcome
			if outcome == "" {
				outcome = OutcomeUnsupported
			}
			assertRejected(t, PlanArchive(NewSnapshot(input)), outcome, tc.want)
		})
	}
}

func TestPlannerWorkLimits(t *testing.T) {
	want := WorkLimits{EditPaths: 512, SelectedChanges: 64, SnapshotRecords: 16384, DirectoryEntries: 4096, FileBytes: 1 << 20, SnapshotBytes: 8 << 20}
	if got := PlannerWorkLimits(); got != want {
		t.Fatalf("limits %+v, want %+v", got, want)
	}
}

func TestValidChangeName(t *testing.T) {
	for name, want := range map[string]bool{
		"demo":        true,
		"add-2-items": true,
		"archive":     false,
		"":            false,
		"Demo":        false,
		"-demo":       false,
		"demo/x":      false,
		"demo.md":     false,
	} {
		if got := ValidChangeName(name); got != want {
			t.Errorf("ValidChangeName(%q) = %v, want %v", name, got, want)
		}
	}
}

func addAbsentRecords(input *SnapshotInput, total int) {
	for i := len(input.Directories) + len(input.Files); i < total; i++ {
		input.Files = append(input.Files, File{Path: fmt.Sprintf("openspec/specs/absent-%05d/spec.md", i), Presence: PresenceAbsent})
	}
}
