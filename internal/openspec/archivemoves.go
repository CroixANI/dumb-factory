package openspec

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	openspecPath       = "openspec"
	changesName        = "changes"
	archiveName        = "archive"
	changesPath        = "openspec/changes"
	archivePath        = "openspec/changes/archive"
	tasksName          = "tasks.md"
	dateLayout         = "2006-01-02"
	maxComponentLength = 255
)

var changeNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

var protectedComponents = []string{".git", ".gitattributes", ".gitignore", ".gitmodules"}

var uncheckedTaskMarkers = []string{"- [ ]", "* [ ]", "+ [ ]"}

type archiveMoves struct {
	edits   []Edit
	notices []Diagnostic
}

func PlanArchiveMoves(snapshot Snapshot) Result {
	moves, blocking := planArchiveMoves(snapshot)
	if len(blocking) > 0 {
		return Rejected(blocking)
	}
	return finishPlan(snapshot, moves.edits, moves.notices)
}

func planArchiveMoves(snapshot Snapshot) (archiveMoves, []Diagnostic) {
	blocking := checkSnapshotInputs(snapshot)
	blocking = append(blocking, checkWorkLimits(snapshot)...)
	blocking = append(blocking, checkDuplicateRecords(snapshot)...)
	if len(blocking) > 0 {
		return archiveMoves{}, blocking
	}
	var moves archiveMoves
	for _, name := range snapshot.Changes() {
		change, err := planChangeMove(snapshot, name)
		if err != nil {
			blocking = append(blocking, diagnosticOf(err))
			continue
		}
		moves.edits = append(moves.edits, change.edits...)
		moves.notices = append(moves.notices, change.notices...)
	}
	return moves, blocking
}

func checkSnapshotInputs(snapshot Snapshot) []Diagnostic {
	var diagnostics []Diagnostic
	revision := snapshot.Revision()
	if revision == "" || strings.TrimSpace(revision) != revision {
		diagnostics = append(diagnostics, invalid(CodeRevision, "", 0, revision))
	}
	date := snapshot.Date()
	if parsed, err := time.Parse(dateLayout, date); err != nil || parsed.Format(dateLayout) != date {
		diagnostics = append(diagnostics, invalid(CodeDate, "", 0, date))
	}
	for _, name := range snapshot.Changes() {
		if !ValidChangeName(name) {
			diagnostics = append(diagnostics, invalid(CodeChangeName, changesPath, 0, name))
		}
	}
	return diagnostics
}

func ValidChangeName(name string) bool {
	return changeNamePattern.MatchString(name) && name != archiveName
}

func checkDuplicateRecords(snapshot Snapshot) []Diagnostic {
	var diagnostics []Diagnostic
	directories := map[string]bool{}
	for _, directory := range snapshot.Directories() {
		if directories[directory.Path] {
			diagnostics = append(diagnostics, invalid(CodeDuplicateRecord, directory.Path, 0, "directory"))
		}
		directories[directory.Path] = true
	}
	files := map[string]bool{}
	for _, file := range snapshot.Files() {
		switch {
		case files[file.Path]:
			diagnostics = append(diagnostics, invalid(CodeDuplicateRecord, file.Path, 0, "file"))
		case directories[file.Path]:
			diagnostics = append(diagnostics, invalid(CodePathConflict, file.Path, 0, "both a directory and a file record"))
		}
		files[file.Path] = true
	}
	return diagnostics
}

func planChangeMove(snapshot Snapshot, name string) (archiveMoves, error) {
	sourcePath := changesPath + "/" + name
	changes, err := locateChanges(snapshot)
	if err != nil {
		return archiveMoves{}, err
	}
	source := Directory{Path: sourcePath, Presence: PresenceAbsent}
	if changes.Presence == PresencePresent {
		if source, err = descend(snapshot, changes, name); err != nil {
			return archiveMoves{}, err
		}
	}
	if source.Presence == PresenceAbsent {
		return archiveMoves{notices: []Diagnostic{{Class: ClassNotice, Code: CodeAbsentChange, Path: sourcePath}}}, nil
	}
	destinationName := snapshot.Date() + "-" + name
	destinationPath := archivePath + "/" + destinationName
	if err := checkComponent(destinationPath, destinationName); err != nil {
		return archiveMoves{}, err
	}
	if err := checkDestination(snapshot, changes, destinationName); err != nil {
		return archiveMoves{}, err
	}
	files, err := collectTree(snapshot, source)
	if err != nil {
		return archiveMoves{}, err
	}
	var moves archiveMoves
	for _, file := range files {
		target := destinationPath + strings.TrimPrefix(file.Path, sourcePath)
		moves.edits = append(moves.edits,
			Edit{Path: file.Path, Before: &Content{Mode: file.Mode, Bytes: file.Content}},
			Edit{Path: target, After: &Content{Mode: file.Mode, Bytes: file.Content}},
		)
		if file.Path == sourcePath+"/"+tasksName {
			notices, err := uncheckedTasks(file.Path, file.Content)
			if err != nil {
				return archiveMoves{}, err
			}
			moves.notices = append(moves.notices, notices...)
		}
	}
	return moves, nil
}

func locateChanges(snapshot Snapshot) (Directory, error) {
	root, found := snapshot.Directory(openspecPath)
	if !found || root.Presence == PresenceUnavailable {
		return Directory{}, invalid(CodeUnavailable, openspecPath, 0, "directory listing")
	}
	if root.Presence == PresenceAbsent {
		return Directory{Path: changesPath, Presence: PresenceAbsent}, nil
	}
	return descend(snapshot, root, changesName)
}

func descend(snapshot Snapshot, parent Directory, name string) (Directory, error) {
	childPath := parent.Path + "/" + name
	entry, listed, err := findEntry(parent, name)
	if err != nil {
		return Directory{}, err
	}
	record, recorded := snapshot.Directory(childPath)
	if !listed {
		if recorded && record.Presence == PresencePresent {
			return Directory{}, invalid(CodeInconsistent, childPath, 0, "directory record is not listed by its parent")
		}
		return Directory{Path: childPath, Presence: PresenceAbsent}, nil
	}
	if err := expectTree(childPath, entry.Mode); err != nil {
		return Directory{}, err
	}
	return presentDirectory(snapshot, childPath)
}

func presentDirectory(snapshot Snapshot, path string) (Directory, error) {
	record, recorded := snapshot.Directory(path)
	if !recorded || record.Presence == PresenceUnavailable {
		return Directory{}, invalid(CodeUnavailable, path, 0, "directory listing")
	}
	if record.Presence == PresenceAbsent {
		return Directory{}, invalid(CodeInconsistent, path, 0, "listed tree is recorded as absent")
	}
	return record, nil
}

func expectTree(path string, mode Mode) error {
	if err := checkMode(path, mode); err != nil {
		return err
	}
	if mode != ModeTree {
		return invalid(CodePathConflict, path, 0, "expected a tree, found mode "+string(mode))
	}
	return nil
}

func findEntry(directory Directory, name string) (TreeEntry, bool, error) {
	var match TreeEntry
	found := false
	for _, entry := range directory.Entries {
		switch {
		case entry.Name == name && found:
			return TreeEntry{}, false, invalid(CodeDuplicateEntry, directory.Path+"/"+name, 0, "")
		case entry.Name == name:
			match = entry
			found = true
		case strings.EqualFold(entry.Name, name):
			return TreeEntry{}, false, invalid(CodeCaseAlias, directory.Path+"/"+name, 0, entry.Name)
		}
	}
	return match, found, nil
}

func checkDestination(snapshot Snapshot, changes Directory, destinationName string) error {
	archive, err := descend(snapshot, changes, archiveName)
	if err != nil {
		return err
	}
	destinationPath := archivePath + "/" + destinationName
	if archive.Presence == PresencePresent {
		_, listed, err := findEntry(archive, destinationName)
		if err != nil {
			return err
		}
		if listed {
			return invalid(CodeDestinationExists, destinationPath, 0, "")
		}
	}
	if record, recorded := snapshot.Directory(destinationPath); recorded && record.Presence == PresencePresent {
		return invalid(CodeInconsistent, destinationPath, 0, "directory record is not listed by its parent")
	}
	if file, recorded := snapshot.File(destinationPath); recorded && file.Presence == PresencePresent {
		return invalid(CodeInconsistent, destinationPath, 0, "file record is not listed by its parent")
	}
	return nil
}

func collectTree(snapshot Snapshot, source Directory) ([]File, error) {
	visited := map[string]bool{}
	var files []File
	var walk func(Directory) error
	walk = func(directory Directory) error {
		visited[directory.Path] = true
		if err := checkEntries(directory); err != nil {
			return err
		}
		for _, entry := range directory.Entries {
			path := directory.Path + "/" + entry.Name
			if entry.Mode == ModeTree {
				child, err := presentDirectory(snapshot, path)
				if err != nil {
					return err
				}
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			file, err := listedFile(snapshot, path, entry.Mode)
			if err != nil {
				return err
			}
			visited[path] = true
			files = append(files, file)
		}
		return nil
	}
	if err := walk(source); err != nil {
		return nil, err
	}
	if err := checkUnlistedRecords(snapshot, source.Path, visited); err != nil {
		return nil, err
	}
	return files, nil
}

func listedFile(snapshot Snapshot, path string, mode Mode) (File, error) {
	file, recorded := snapshot.File(path)
	if !recorded || file.Presence == PresenceUnavailable {
		return File{}, invalid(CodeUnavailable, path, 0, "file content")
	}
	if file.Presence == PresenceAbsent {
		return File{}, invalid(CodeInconsistent, path, 0, "listed file is recorded as absent")
	}
	if file.Mode != mode {
		return File{}, invalid(CodeInconsistent, path, 0, "file mode "+string(file.Mode)+" differs from tree mode "+string(mode))
	}
	return file, nil
}

func checkUnlistedRecords(snapshot Snapshot, root string, visited map[string]bool) error {
	prefix := root + "/"
	for _, directory := range snapshot.Directories() {
		if strings.HasPrefix(directory.Path, prefix) && directory.Presence == PresencePresent && !visited[directory.Path] {
			return invalid(CodeInconsistent, directory.Path, 0, "directory record is not listed by its parent")
		}
	}
	for _, file := range snapshot.Files() {
		if strings.HasPrefix(file.Path, prefix) && file.Presence == PresencePresent && !visited[file.Path] {
			return invalid(CodeInconsistent, file.Path, 0, "file record is not listed by its parent")
		}
	}
	return nil
}

func checkEntries(directory Directory) error {
	if len(directory.Entries) == 0 {
		return invalid(CodeEmptyTree, directory.Path, 0, "")
	}
	folded := map[string]string{}
	for _, entry := range directory.Entries {
		path := directory.Path + "/" + entry.Name
		if err := checkComponent(path, entry.Name); err != nil {
			return err
		}
		if err := checkMode(path, entry.Mode); err != nil {
			return err
		}
		key := strings.ToLower(entry.Name)
		if existing, seen := folded[key]; seen {
			if existing == entry.Name {
				return invalid(CodeDuplicateEntry, path, 0, "")
			}
			return invalid(CodeCaseAlias, path, 0, existing)
		}
		folded[key] = entry.Name
	}
	return nil
}

func checkMode(path string, mode Mode) error {
	switch mode {
	case ModeTree, ModeRegular, ModeExecutable:
		return nil
	default:
		return invalid(CodeUnsafeMode, path, 0, string(mode))
	}
}

func checkComponent(path, name string) error {
	if name == "" || name == "." || name == ".." || len(name) > maxComponentLength || strings.HasSuffix(name, ".") {
		return invalid(CodeUnsafePath, path, 0, name)
	}
	for i := 0; i < len(name); i++ {
		if !portableByte(name[i]) {
			return invalid(CodeUnsafePath, path, 0, name)
		}
	}
	for _, protected := range protectedComponents {
		if strings.EqualFold(name, protected) {
			return invalid(CodeUnsafePath, path, 0, name)
		}
	}
	if reservedDeviceName(name) {
		return invalid(CodeUnsafePath, path, 0, name)
	}
	return nil
}

func portableByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-'
}

func reservedDeviceName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(base)
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		return base[3] >= '0' && base[3] <= '9'
	}
	return false
}

func uncheckedTasks(path string, content []byte) ([]Diagnostic, error) {
	scanned, err := scanMarkdown(path, content)
	if err != nil {
		return nil, err
	}
	var notices []Diagnostic
	for _, current := range scanned.lines {
		if current.kind != lineText {
			continue
		}
		if task, ok := uncheckedTask(current.text); ok {
			notices = append(notices, Diagnostic{Class: ClassNotice, Code: CodeUncheckedTask, Path: path, Line: current.number, Detail: task})
		}
	}
	return notices, nil
}

func uncheckedTask(text string) (string, bool) {
	for _, marker := range uncheckedTaskMarkers {
		rest, ok := strings.CutPrefix(text, marker)
		if !ok {
			continue
		}
		if rest == "" || rest[0] == ' ' || rest[0] == '\t' {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

func invalid(code Code, path string, line int, detail string) Diagnostic {
	return Diagnostic{Class: ClassInvalid, Code: code, Path: path, Line: line, Detail: detail}
}

func diagnosticOf(err error) Diagnostic {
	var diagnostic Diagnostic
	if errors.As(err, &diagnostic) {
		return diagnostic
	}
	return invalid(CodeInconsistent, "", 0, err.Error())
}
