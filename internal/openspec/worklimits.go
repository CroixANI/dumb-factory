package openspec

import "fmt"

const (
	maxEditPaths        = 512
	maxSelectedChanges  = 64
	maxSnapshotRecords  = 16384
	maxDirectoryEntries = 4096
	maxFileBytes        = 1 << 20
	maxSnapshotBytes    = 8 << 20
)

type WorkLimits struct {
	EditPaths        int
	SelectedChanges  int
	SnapshotRecords  int
	DirectoryEntries int
	FileBytes        int
	SnapshotBytes    int
}

func PlannerWorkLimits() WorkLimits {
	return WorkLimits{
		EditPaths:        maxEditPaths,
		SelectedChanges:  maxSelectedChanges,
		SnapshotRecords:  maxSnapshotRecords,
		DirectoryEntries: maxDirectoryEntries,
		FileBytes:        maxFileBytes,
		SnapshotBytes:    maxSnapshotBytes,
	}
}

func checkWorkLimits(snapshot Snapshot) []Diagnostic {
	var diagnostics []Diagnostic
	if count := len(snapshot.changes); count > maxSelectedChanges {
		diagnostics = append(diagnostics, workLimit(changesPath, "selected changes", count, maxSelectedChanges))
	}
	if count := len(snapshot.directories) + len(snapshot.files); count > maxSnapshotRecords {
		diagnostics = append(diagnostics, workLimit("", "snapshot records", count, maxSnapshotRecords))
	}
	for _, directory := range snapshot.directories {
		if count := len(directory.Entries); count > maxDirectoryEntries {
			diagnostics = append(diagnostics, workLimit(directory.Path, "directory entries", count, maxDirectoryEntries))
		}
	}
	total := 0
	for _, file := range snapshot.files {
		if size := len(file.Content); size > maxFileBytes {
			diagnostics = append(diagnostics, workLimit(file.Path, "file bytes", size, maxFileBytes))
		}
		total += len(file.Content)
	}
	if total > maxSnapshotBytes {
		diagnostics = append(diagnostics, workLimit("", "snapshot bytes", total, maxSnapshotBytes))
	}
	return diagnostics
}

func checkEditBudget(edits []Edit) []Diagnostic {
	if count := len(edits); count > maxEditPaths {
		return []Diagnostic{unsupported(CodeEditBudget, "", 0, limitDetail("edit paths", count, maxEditPaths))}
	}
	return nil
}

func workLimit(path, subject string, count, limit int) Diagnostic {
	return unsupported(CodeWorkLimit, path, 0, limitDetail(subject, count, limit))
}

func limitDetail(subject string, count, limit int) string {
	return fmt.Sprintf("%d %s exceed the limit of %d", count, subject, limit)
}
