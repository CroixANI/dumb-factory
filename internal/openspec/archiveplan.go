package openspec

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
)

const specsName = "specs"

type changeDelta struct {
	change string
	delta  DeltaSpec
}

type capabilityDeltas struct {
	name   string
	deltas []changeDelta
}

type specEdit struct {
	edit    *Edit
	notices []Diagnostic
}

func PlanArchive(snapshot Snapshot) Result {
	moves, blocking := planArchiveMoves(snapshot)
	if len(blocking) > 0 {
		return Rejected(blocking)
	}
	capabilities, blocking := collectCapabilityDeltas(moves.edits)
	if len(blocking) > 0 {
		return Rejected(blocking)
	}
	edits := moves.edits
	notices := moves.notices
	for _, capability := range capabilities {
		planned, diagnostics := planSpecEdit(snapshot, capability)
		if len(diagnostics) > 0 {
			blocking = append(blocking, diagnostics...)
			continue
		}
		if planned.edit != nil {
			edits = append(edits, *planned.edit)
		}
		notices = append(notices, planned.notices...)
	}
	if len(blocking) > 0 {
		return Rejected(blocking)
	}
	return Planned(NewPlan(snapshot.Revision(), snapshot.Date(), edits, notices))
}

func collectCapabilityDeltas(moves []Edit) ([]capabilityDeltas, []Diagnostic) {
	byName := map[string]*capabilityDeltas{}
	directories := map[string]bool{}
	deltaFiles := map[string]bool{}
	var blocking []Diagnostic
	for _, edit := range moves {
		if edit.Before == nil {
			continue
		}
		change, capability, rest, ok := deltaLocation(edit.Path)
		if !ok {
			continue
		}
		directory := changesPath + "/" + change + "/" + specsName + "/" + capability
		directories[directory] = true
		if rest != specFileName {
			continue
		}
		deltaFiles[directory] = true
		if !changeNamePattern.MatchString(capability) {
			blocking = append(blocking, unsupported(CodeCapabilityName, edit.Path, 0, capability))
			continue
		}
		delta, err := ParseDeltaSpec(edit.Path, edit.Before.Bytes)
		if err != nil {
			blocking = append(blocking, diagnosticOf(err))
			continue
		}
		entry := byName[capability]
		if entry == nil {
			entry = &capabilityDeltas{name: capability}
			byName[capability] = entry
		}
		entry.deltas = append(entry.deltas, changeDelta{change: change, delta: delta})
	}
	for directory := range directories {
		if !deltaFiles[directory] {
			blocking = append(blocking, unsupported(CodeMissingDelta, directory, 0, specFileName))
		}
	}
	capabilities := make([]capabilityDeltas, 0, len(byName))
	for _, entry := range byName {
		slices.SortStableFunc(entry.deltas, func(a, b changeDelta) int { return cmp.Compare(a.change, b.change) })
		capabilities = append(capabilities, *entry)
	}
	slices.SortFunc(capabilities, func(a, b capabilityDeltas) int { return cmp.Compare(a.name, b.name) })
	return capabilities, blocking
}

func deltaLocation(path string) (change, capability, rest string, ok bool) {
	relative, found := strings.CutPrefix(path, changesPath+"/")
	if !found {
		return "", "", "", false
	}
	parts := strings.SplitN(relative, "/", 4)
	if len(parts) < 4 || parts[1] != specsName {
		return "", "", "", false
	}
	return parts[0], parts[2], parts[3], true
}

func planSpecEdit(snapshot Snapshot, capability capabilityDeltas) (specEdit, []Diagnostic) {
	if overlaps := overlappingChanges(capability.deltas); len(overlaps) > 0 {
		return specEdit{}, overlaps
	}
	path := MainSpecPath(capability.name)
	current, err := locateMainSpec(snapshot, capability.name)
	if err != nil {
		return specEdit{}, []Diagnostic{diagnosticOf(err)}
	}
	if current == nil && len(capability.deltas) > 1 {
		var competing []Diagnostic
		for _, entry := range capability.deltas {
			competing = append(competing, unsupported(CodeCompetingCreation, entry.delta.Path, 0, capability.name))
		}
		return specEdit{}, competing
	}
	var spec *MainSpec
	if current != nil {
		parsed, err := ParseMainSpec(path, current.Content)
		if err != nil {
			return specEdit{}, []Diagnostic{diagnosticOf(err)}
		}
		spec = &parsed
	}
	var result []byte
	for _, entry := range capability.deltas {
		applied, diagnostics := ApplyDelta(capability.name, spec, entry.delta)
		if len(diagnostics) > 0 {
			return specEdit{}, diagnostics
		}
		parsed, err := ParseMainSpec(path, applied)
		if err != nil {
			return specEdit{}, []Diagnostic{diagnosticOf(err)}
		}
		spec = &parsed
		result = applied
	}
	if current == nil {
		return specEdit{edit: &Edit{Path: path, After: &Content{Mode: ModeRegular, Bytes: result}}}, nil
	}
	if bytes.Equal(result, current.Content) {
		return specEdit{notices: []Diagnostic{{Class: ClassNotice, Code: CodeIdenticalSpec, Path: path}}}, nil
	}
	return specEdit{edit: &Edit{
		Path:   path,
		Before: &Content{Mode: current.Mode, Bytes: current.Content},
		After:  &Content{Mode: current.Mode, Bytes: result},
	}}, nil
}

func overlappingChanges(deltas []changeDelta) []Diagnostic {
	owners := map[string]string{}
	var diagnostics []Diagnostic
	for _, entry := range deltas {
		reported := map[string]bool{}
		reserve := func(name string, line int) {
			owner, taken := owners[name]
			switch {
			case !taken:
				owners[name] = entry.change
			case owner != entry.change && !reported[name]:
				reported[name] = true
				diagnostics = append(diagnostics, unsupported(CodeOverlappingChanges, entry.delta.Path, line, name))
			}
		}
		for _, operation := range entry.delta.Operations {
			reserve(operation.Name, operation.Line)
			if operation.Kind == OperationRenamed {
				reserve(operation.NewName, operation.NewLine)
			}
		}
	}
	return diagnostics
}

func locateMainSpec(snapshot Snapshot, capability string) (*File, error) {
	path := MainSpecPath(capability)
	root, err := presentDirectory(snapshot, openspecPath)
	if err != nil {
		return nil, err
	}
	specs, err := descend(snapshot, root, specsName)
	if err != nil || specs.Presence == PresenceAbsent {
		return nil, absentMainSpec(snapshot, path, err)
	}
	directory, err := descend(snapshot, specs, capability)
	if err != nil || directory.Presence == PresenceAbsent {
		return nil, absentMainSpec(snapshot, path, err)
	}
	entry, listed, err := findEntry(directory, specFileName)
	if err != nil || !listed {
		return nil, absentMainSpec(snapshot, path, err)
	}
	if err := checkMode(path, entry.Mode); err != nil {
		return nil, err
	}
	if entry.Mode == ModeTree {
		return nil, invalid(CodePathConflict, path, 0, "expected a file, found a tree")
	}
	file, err := listedFile(snapshot, path, entry.Mode)
	if err != nil {
		return nil, err
	}
	return &file, nil
}

func absentMainSpec(snapshot Snapshot, path string, err error) error {
	if err != nil {
		return err
	}
	if file, recorded := snapshot.File(path); recorded && file.Presence == PresencePresent {
		return invalid(CodeInconsistent, path, 0, "file record is not listed by its parent")
	}
	return nil
}
