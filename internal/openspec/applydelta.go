package openspec

import (
	"bytes"
	"embed"
	"slices"
	"text/template"
)

//go:embed templates/new-spec.md.tmpl
var newSpecFiles embed.FS

var newSpecTemplate = template.Must(template.New("new-spec.md.tmpl").Option("missingkey=error").ParseFS(newSpecFiles, "templates/new-spec.md.tmpl"))

const (
	specsPath         = "openspec/specs"
	specFileName      = "spec.md"
	titleSuffix       = " Specification"
	requirementMarker = "### " + requirementPrefix + " "
)

var operationOrder = []OperationKind{OperationRenamed, OperationRemoved, OperationModified, OperationAdded}

type newSpecData struct {
	Capability   string
	Purpose      string
	Requirements []string
}

type requirementEntry struct {
	name       string
	text       []byte
	headingEnd int
	before     []byte
}

type specUpdate struct {
	current     MainSpec
	delta       DeltaSpec
	entries     []requirementEntry
	diagnostics []Diagnostic
}

func MainSpecPath(capability string) string {
	return specsPath + "/" + capability + "/" + specFileName
}

func ApplyDelta(capability string, current *MainSpec, delta DeltaSpec) ([]byte, []Diagnostic) {
	if !changeNamePattern.MatchString(capability) {
		return nil, []Diagnostic{unsupported(CodeCapabilityName, delta.Path, 0, capability)}
	}
	if diagnostics := conflictingOperations(delta); len(diagnostics) > 0 {
		return nil, diagnostics
	}
	path := MainSpecPath(capability)
	var result []byte
	var diagnostics []Diagnostic
	if current == nil {
		result, diagnostics = createSpec(capability, delta)
	} else {
		path = current.Path
		result, diagnostics = updateSpec(*current, delta)
	}
	if len(diagnostics) > 0 {
		return nil, diagnostics
	}
	if err := verifySpec(path, capability, result); err != nil {
		return nil, []Diagnostic{diagnosticOf(err)}
	}
	return result, nil
}

func conflictingOperations(delta DeltaSpec) []Diagnostic {
	renameTargets := map[string]bool{}
	for _, operation := range delta.Operations {
		if operation.Kind == OperationRenamed {
			renameTargets[operation.NewName] = true
		}
	}
	touched := map[string]bool{}
	var diagnostics []Diagnostic
	touch := func(name string, line int) {
		if touched[name] {
			diagnostics = append(diagnostics, unsupported(CodeOperationConflict, delta.Path, line, name))
			return
		}
		touched[name] = true
	}
	for _, operation := range delta.Operations {
		if operation.Kind == OperationRenamed {
			touch(operation.Name, operation.Line)
			touch(operation.NewName, operation.NewLine)
		} else if operation.Kind != OperationModified || !renameTargets[operation.Name] {
			touch(operation.Name, operation.Line)
		}
	}
	return diagnostics
}

func createSpec(capability string, delta DeltaSpec) ([]byte, []Diagnostic) {
	var diagnostics []Diagnostic
	if delta.PurposeSection < 0 {
		diagnostics = append(diagnostics, unsupported(CodeMissingSection, delta.Path, 0, purposeTitle))
	}
	data := newSpecData{Capability: capability}
	for _, operation := range delta.Operations {
		if operation.Kind != OperationAdded {
			diagnostics = append(diagnostics, unsupported(CodeMissingTarget, delta.Path, operation.Line, operation.Name))
			continue
		}
		data.Requirements = append(data.Requirements, templateContent(delta.Bytes(operation.Text), delta.LineEnding))
	}
	if len(diagnostics) > 0 {
		return nil, diagnostics
	}
	data.Purpose = templateContent(delta.Bytes(delta.Sections[delta.PurposeSection].Body), delta.LineEnding)
	var rendered bytes.Buffer
	if err := newSpecTemplate.Execute(&rendered, data); err != nil {
		panic(err)
	}
	return convertLineEndings(rendered.Bytes(), LineEndingLF, delta.LineEnding), nil
}

func templateContent(content []byte, ending LineEnding) string {
	normalized := convertLineEndings(trimBlankLines(content), ending, LineEndingLF)
	return string(bytes.TrimSuffix(normalized, []byte(LineEndingLF)))
}

func updateSpec(current MainSpec, delta DeltaSpec) ([]byte, []Diagnostic) {
	update := specUpdate{current: current, delta: delta, entries: currentEntries(current)}
	update.checkPurpose()
	for _, kind := range operationOrder {
		for _, operation := range delta.Operations {
			if operation.Kind == kind {
				update.apply(operation)
			}
		}
	}
	if len(update.diagnostics) > 0 {
		return nil, update.diagnostics
	}
	return update.assemble(), nil
}

func currentEntries(current MainSpec) []requirementEntry {
	entries := make([]requirementEntry, len(current.Requirements))
	for i, requirement := range current.Requirements {
		entries[i] = requirementEntry{
			name:       requirement.Name,
			text:       current.Bytes(requirement.Text),
			headingEnd: requirement.Heading.End - requirement.Heading.Start,
		}
		if i > 0 {
			entries[i].before = current.Bytes(Span{Start: current.Requirements[i-1].Text.End, End: requirement.Block.Start})
		}
	}
	return entries
}

func (u *specUpdate) checkPurpose() {
	if u.delta.PurposeSection < 0 {
		return
	}
	section := u.delta.Sections[u.delta.PurposeSection]
	proposed := templateContent(u.delta.Bytes(section.Body), u.delta.LineEnding)
	existing := templateContent(u.current.Bytes(u.current.Sections[u.current.PurposeSection].Body), u.current.LineEnding)
	if proposed != existing {
		u.fail(CodePurposeMismatch, section.Line, purposeTitle)
	}
}

func (u *specUpdate) apply(operation Operation) {
	index := u.find(operation.Name)
	if operation.Kind == OperationAdded {
		if index >= 0 {
			u.fail(CodeDuplicateAddition, operation.Line, operation.Name)
			return
		}
		u.entries = append(u.entries, requirementEntry{
			name:   operation.Name,
			text:   u.incoming(operation),
			before: []byte(u.current.LineEnding),
		})
		return
	}
	if index < 0 {
		u.fail(CodeMissingTarget, operation.Line, operation.Name)
		return
	}
	entry := &u.entries[index]
	switch operation.Kind {
	case OperationRenamed:
		if u.find(operation.NewName) >= 0 {
			u.fail(CodeRenameCollision, operation.NewLine, operation.NewName)
			return
		}
		heading := []byte(requirementMarker + operation.NewName + string(u.current.LineEnding))
		entry.text = append(heading, entry.text[entry.headingEnd:]...)
		entry.headingEnd = len(heading)
		entry.name = operation.NewName
	case OperationModified:
		entry.text = u.incoming(operation)
	case OperationRemoved:
		if index+1 < len(u.entries) {
			u.entries[index+1].before = entry.before
		}
		u.entries = slices.Delete(u.entries, index, index+1)
	}
}

func (u *specUpdate) find(name string) int {
	return slices.IndexFunc(u.entries, func(entry requirementEntry) bool { return entry.name == name })
}

func (u *specUpdate) incoming(operation Operation) []byte {
	return convertLineEndings(u.delta.Bytes(operation.Text), u.delta.LineEnding, u.current.LineEnding)
}

func (u *specUpdate) fail(code Code, line int, detail string) {
	u.diagnostics = append(u.diagnostics, unsupported(code, u.delta.Path, line, detail))
}

func (u *specUpdate) assemble() []byte {
	current := u.current
	ending := []byte(current.LineEnding)
	section := current.Sections[current.RequirementsSection]
	first := current.Requirements[0]
	last := current.Requirements[len(current.Requirements)-1]
	result := current.Bytes(Span{Start: 0, End: first.Block.Start})
	for i, entry := range u.entries {
		if i > 0 {
			result = withTerminator(result, ending)
			result = append(result, entry.before...)
		}
		result = append(result, entry.text...)
	}
	result = withTerminator(result, ending)
	result = append(result, current.Bytes(Span{Start: last.Text.End, End: last.Block.End})...)
	result = append(result, current.Bytes(Span{Start: section.Body.End, End: len(current.source)})...)
	if current.FinalNewline {
		return withTerminator(result, ending)
	}
	return bytes.TrimSuffix(result, ending)
}

func withTerminator(content, ending []byte) []byte {
	if len(content) == 0 || bytes.HasSuffix(content, []byte(LineEndingLF)) {
		return content
	}
	return append(content, ending...)
}

func trimBlankLines(content []byte) []byte {
	lines := bytes.SplitAfter(content, []byte(LineEndingLF))
	isBlank := func(text []byte) bool { return len(bytes.Trim(text, " \t\r\n")) == 0 }
	start, end := 0, len(lines)
	for start < end && isBlank(lines[start]) {
		start++
	}
	for end > start && isBlank(lines[end-1]) {
		end--
	}
	return bytes.Join(lines[start:end], nil)
}

func convertLineEndings(content []byte, from, to LineEnding) []byte {
	if from == to {
		return slices.Clone(content)
	}
	return bytes.ReplaceAll(content, []byte(from), []byte(to))
}

func verifySpec(path, capability string, source []byte) error {
	spec, err := ParseMainSpec(path, source)
	if err != nil {
		return err
	}
	if spec.Title != capability+titleSuffix {
		return unsupported(CodeTitle, path, 1, spec.Title)
	}
	return nil
}
