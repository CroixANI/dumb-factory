package openspec

import (
	"bytes"
	"strings"
)

type editRole int

const (
	roleUnexpected editRole = iota
	roleMoveSource
	roleMoveDestination
	roleSpec
)

type directoryState int

const (
	directoryBroken directoryState = iota
	directoryExisting
	directoryNew
)

type planVerifier struct {
	snapshot    Snapshot
	changes     map[string]bool
	edits       map[string]Edit
	directories map[string]directoryState
	diagnostics []Diagnostic
}

func finishPlan(snapshot Snapshot, edits []Edit, notices []Diagnostic) Result {
	if blocking := verifyPlan(snapshot, edits); len(blocking) > 0 {
		return Rejected(blocking)
	}
	return Planned(NewPlan(snapshot.Revision(), snapshot.Date(), edits, notices))
}

func verifyPlan(snapshot Snapshot, edits []Edit) []Diagnostic {
	verifier := planVerifier{
		snapshot:    snapshot,
		changes:     map[string]bool{},
		edits:       map[string]Edit{},
		directories: map[string]directoryState{},
		diagnostics: checkEditBudget(edits),
	}
	for _, name := range snapshot.changes {
		verifier.changes[name] = true
	}
	verifier.index(edits)
	for _, edit := range edits {
		verifier.check(edit)
	}
	return verifier.diagnostics
}

func (v *planVerifier) report(diagnostic Diagnostic) {
	v.diagnostics = append(v.diagnostics, diagnostic)
}

func (v *planVerifier) index(edits []Edit) {
	folded := map[string]string{}
	for _, edit := range edits {
		if _, duplicate := v.edits[edit.Path]; duplicate {
			v.report(invalid(CodeDuplicateEdit, edit.Path, 0, ""))
			continue
		}
		v.edits[edit.Path] = edit
		components := strings.Split(edit.Path, "/")
		for k := 1; k <= len(components); k++ {
			prefix := strings.Join(components[:k], "/")
			key := strings.ToLower(prefix)
			existing, seen := folded[key]
			if seen && existing != prefix {
				v.report(invalid(CodeCaseAlias, prefix, 0, existing))
				break
			}
			folded[key] = prefix
		}
	}
}

func (v *planVerifier) check(edit Edit) {
	if edit.Before == nil && edit.After == nil {
		v.report(invalid(CodeUnexpectedEdit, edit.Path, 0, "edit has no content"))
		return
	}
	if !v.checkPath(edit.Path) || !v.checkModes(edit) {
		return
	}
	role, counterpart := v.classify(edit.Path)
	switch {
	case role == roleMoveSource && edit.Before != nil && edit.After == nil:
		v.checkRecorded(edit)
		v.checkMoveSource(edit, counterpart)
	case role == roleMoveDestination && edit.Before == nil && edit.After != nil:
		v.checkAddition(edit.Path)
		v.checkMoveDestination(edit, counterpart)
	case role == roleSpec && edit.After != nil:
		if edit.Before == nil {
			v.checkAddition(edit.Path)
		} else {
			v.checkRecorded(edit)
		}
		if err := verifySpec(edit.Path, counterpart, edit.After.Bytes); err != nil {
			v.report(diagnosticOf(err))
		}
	default:
		v.report(invalid(CodeUnexpectedEdit, edit.Path, 0, "edit is outside the archive scope"))
	}
}

func (v *planVerifier) checkPath(path string) bool {
	components := strings.Split(path, "/")
	if components[0] != openspecPath {
		v.report(invalid(CodeUnsafePath, path, 0, components[0]))
		return false
	}
	for _, component := range components[1:] {
		if err := checkComponent(path, component); err != nil {
			v.report(diagnosticOf(err))
			return false
		}
	}
	for k := 1; k < len(components); k++ {
		ancestor := strings.Join(components[:k], "/")
		if _, planned := v.edits[ancestor]; planned {
			v.report(invalid(CodePathConflict, path, 0, "planned edit at ancestor "+ancestor))
			return false
		}
	}
	return true
}

func (v *planVerifier) checkModes(edit Edit) bool {
	valid := true
	for _, content := range []*Content{edit.Before, edit.After} {
		if content != nil && content.Mode != ModeRegular && content.Mode != ModeExecutable {
			v.report(invalid(CodeUnsafeMode, edit.Path, 0, string(content.Mode)))
			valid = false
		}
	}
	return valid
}

func (v *planVerifier) classify(path string) (editRole, string) {
	if relative, ok := strings.CutPrefix(path, archivePath+"/"+v.snapshot.date+"-"); ok {
		name, rest, found := strings.Cut(relative, "/")
		if found && v.changes[name] {
			return roleMoveDestination, changesPath + "/" + name + "/" + rest
		}
		return roleUnexpected, ""
	}
	if relative, ok := strings.CutPrefix(path, changesPath+"/"); ok {
		name, rest, found := strings.Cut(relative, "/")
		if found && name != archiveName && v.changes[name] {
			return roleMoveSource, archivePath + "/" + v.snapshot.date + "-" + name + "/" + rest
		}
		return roleUnexpected, ""
	}
	if relative, ok := strings.CutPrefix(path, specsPath+"/"); ok {
		capability, rest, found := strings.Cut(relative, "/")
		if found && rest == specFileName && changeNamePattern.MatchString(capability) {
			return roleSpec, capability
		}
	}
	return roleUnexpected, ""
}

func (v *planVerifier) checkMoveSource(edit Edit, destination string) {
	moved, planned := v.edits[destination]
	switch {
	case !planned || moved.Before != nil || moved.After == nil:
		v.report(invalid(CodeMoveMismatch, edit.Path, 0, "no planned addition at "+destination))
	case moved.After.Mode != edit.Before.Mode || !bytes.Equal(moved.After.Bytes, edit.Before.Bytes):
		v.report(invalid(CodeMoveMismatch, edit.Path, 0, "archived copy differs at "+destination))
	}
}

func (v *planVerifier) checkMoveDestination(edit Edit, source string) {
	removed, planned := v.edits[source]
	if !planned || removed.Before == nil || removed.After != nil {
		v.report(invalid(CodeMoveMismatch, edit.Path, 0, "no planned removal at "+source))
	}
}

func (v *planVerifier) checkRecorded(edit Edit) {
	file, recorded := v.snapshot.lookupFile(edit.Path)
	if !recorded || file.Presence != PresencePresent {
		v.report(invalid(CodeStaleContent, edit.Path, 0, "edited file is not recorded as present"))
		return
	}
	if file.Mode != edit.Before.Mode || !bytes.Equal(file.Content, edit.Before.Bytes) {
		v.report(invalid(CodeStaleContent, edit.Path, 0, "expected content differs from the snapshot"))
		return
	}
	parentPath, name := splitPath(edit.Path)
	parent, recorded := v.snapshot.lookupDirectory(parentPath)
	if !recorded || parent.Presence != PresencePresent {
		v.report(invalid(CodeInconsistent, edit.Path, 0, "parent directory is not recorded as present"))
		return
	}
	entry, listed, err := findEntry(parent, name)
	switch {
	case err != nil:
		v.report(diagnosticOf(err))
	case !listed || entry.Mode != file.Mode:
		v.report(invalid(CodeInconsistent, edit.Path, 0, "file record is not listed by its parent"))
	}
}

func (v *planVerifier) checkAddition(path string) {
	parentPath, name := splitPath(path)
	switch v.directory(parentPath) {
	case directoryExisting:
		parent, _ := v.snapshot.lookupDirectory(parentPath)
		_, listed, err := findEntry(parent, name)
		switch {
		case err != nil:
			v.report(diagnosticOf(err))
		case listed:
			v.report(invalid(CodeDestinationExists, path, 0, ""))
		default:
			v.checkUnlisted(path)
		}
	case directoryNew, directoryBroken:
	}
}

func (v *planVerifier) directory(path string) directoryState {
	if state, known := v.directories[path]; known {
		return state
	}
	state := v.inspectDirectory(path)
	v.directories[path] = state
	return state
}

func (v *planVerifier) inspectDirectory(path string) directoryState {
	if path == openspecPath {
		if _, err := presentDirectory(v.snapshot, path); err != nil {
			v.report(diagnosticOf(err))
			return directoryBroken
		}
		return directoryExisting
	}
	parentPath, name := splitPath(path)
	switch v.directory(parentPath) {
	case directoryNew:
		return directoryNew
	case directoryBroken:
		return directoryBroken
	}
	parent, _ := v.snapshot.lookupDirectory(parentPath)
	entry, listed, err := findEntry(parent, name)
	if err != nil {
		v.report(diagnosticOf(err))
		return directoryBroken
	}
	if !listed {
		if !v.checkUnlisted(path) {
			return directoryBroken
		}
		return directoryNew
	}
	if entry.Mode != ModeTree {
		v.report(invalid(CodePathConflict, path, 0, "expected a tree, found mode "+string(entry.Mode)))
		return directoryBroken
	}
	if _, err := presentDirectory(v.snapshot, path); err != nil {
		v.report(diagnosticOf(err))
		return directoryBroken
	}
	return directoryExisting
}

func (v *planVerifier) checkUnlisted(path string) bool {
	if recorded, found := v.snapshot.presentRecordWithin(path); found {
		v.report(invalid(CodeInconsistent, recorded, 0, "record is not listed by its parent"))
		return false
	}
	return true
}

func splitPath(path string) (string, string) {
	cut := strings.LastIndex(path, "/")
	return path[:cut], path[cut+1:]
}
