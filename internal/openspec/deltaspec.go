package openspec

import (
	"slices"
	"strings"
)

type OperationKind string

const (
	OperationAdded    OperationKind = "ADDED"
	OperationModified OperationKind = "MODIFIED"
	OperationRemoved  OperationKind = "REMOVED"
	OperationRenamed  OperationKind = "RENAMED"
)

type deltaSectionType struct {
	title     string
	kind      SectionKind
	operation OperationKind
}

var deltaSectionTypes = []deltaSectionType{
	{title: purposeTitle, kind: SectionPurpose},
	{title: addedTitle, kind: SectionAdded, operation: OperationAdded},
	{title: modifiedTitle, kind: SectionModified, operation: OperationModified},
	{title: removedTitle, kind: SectionRemoved, operation: OperationRemoved},
	{title: renamedTitle, kind: SectionRenamed, operation: OperationRenamed},
}

const (
	renameFromLabel = "- FROM: "
	renameToLabel   = "- TO: "
	renameHeading   = "`### " + requirementPrefix
)

type Operation struct {
	Kind      OperationKind
	Name      string
	NewName   string
	Line      int
	NewLine   int
	Heading   Span
	Text      Span
	Block     Span
	Scenarios []Scenario
}

type DeltaSpec struct {
	Path           string
	Title          string
	TitleHeading   Span
	LineEnding     LineEnding
	FinalNewline   bool
	Sections       []Section
	PurposeSection int
	Operations     []Operation
	source         []byte
}

func (d DeltaSpec) Source() []byte {
	return slices.Clone(d.source)
}

func (d DeltaSpec) Bytes(span Span) []byte {
	return slices.Clone(d.source[span.Start:span.End])
}

type deltaSpecParser struct {
	path         string
	spec         DeltaSpec
	lines        []line
	sourceEnd    int
	requirements *requirementCollector
	renames      *renameCollector
}

func ParseDeltaSpec(path string, source []byte) (DeltaSpec, error) {
	scanned, err := scanMarkdown(path, source)
	if err != nil {
		return DeltaSpec{}, err
	}
	parser := deltaSpecParser{
		path:      path,
		lines:     scanned.lines,
		sourceEnd: len(source),
		spec: DeltaSpec{
			Path:           path,
			LineEnding:     scanned.lineEnding,
			FinalNewline:   scanned.finalNewline,
			PurposeSection: -1,
			source:         slices.Clone(source),
		},
	}
	if err := parser.parse(); err != nil {
		return DeltaSpec{}, err
	}
	return parser.spec, nil
}

func (p *deltaSpecParser) parse() error {
	body := p.lines
	if len(body) > 0 && body[0].kind == lineHeading && body[0].level == 1 {
		p.spec.Title = body[0].heading
		p.spec.TitleHeading = body[0].span
		body = body[1:]
	}
	for _, current := range body {
		if err := p.consume(current); err != nil {
			return err
		}
	}
	if err := p.closeSection(p.sourceEnd); err != nil {
		return err
	}
	return p.validate()
}

func (p *deltaSpecParser) consume(current line) error {
	if current.kind == lineHeading && current.level == 1 {
		return unsupported(CodeTitle, p.path, current.number, "H1 title after the first line")
	}
	if current.kind == lineHeading && current.level == 2 {
		return p.openSection(current)
	}
	if len(p.spec.Sections) == 0 {
		if current.kind != lineBlank {
			return unsupported(CodeUnexpectedContent, p.path, current.number, "content before the first section")
		}
		return nil
	}
	switch {
	case p.requirements != nil:
		return p.requirements.consume(current)
	case p.renames != nil:
		return p.renames.consume(current)
	case current.kind == lineHeading && isStructuralHeading(current):
		return unsupported(CodeMisplacedHeading, p.path, current.number, current.heading)
	}
	return nil
}

func (p *deltaSpecParser) openSection(current line) error {
	title := current.heading
	for _, existing := range p.spec.Sections {
		if strings.EqualFold(existing.Title, title) {
			return unsupported(CodeDuplicateSection, p.path, current.number, title)
		}
	}
	sectionType, err := p.sectionType(current)
	if err != nil {
		return err
	}
	if err := p.closeSection(current.span.Start); err != nil {
		return err
	}
	switch sectionType.kind {
	case SectionPurpose:
		p.spec.PurposeSection = len(p.spec.Sections)
	case SectionAdded, SectionModified:
		p.requirements = newRequirementCollector(p.path, true)
	case SectionRemoved:
		p.requirements = newRequirementCollector(p.path, false)
	case SectionRenamed:
		p.renames = &renameCollector{path: p.path}
	}
	p.spec.Sections = append(p.spec.Sections, Section{
		Title:   title,
		Kind:    sectionType.kind,
		Line:    current.number,
		Heading: current.span,
		Body:    Span{Start: current.span.End, End: p.sourceEnd},
	})
	return nil
}

func (p *deltaSpecParser) sectionType(current line) (deltaSectionType, error) {
	for _, candidate := range deltaSectionTypes {
		if current.heading == candidate.title {
			return candidate, nil
		}
		if strings.EqualFold(current.heading, candidate.title) {
			return deltaSectionType{}, unsupported(CodeHeadingSyntax, p.path, current.number, current.heading)
		}
	}
	return deltaSectionType{}, unsupported(CodeUnknownSection, p.path, current.number, current.heading)
}

func (p *deltaSpecParser) closeSection(end int) error {
	if len(p.spec.Sections) == 0 {
		return nil
	}
	section := &p.spec.Sections[len(p.spec.Sections)-1]
	section.Body.End = end
	if p.requirements != nil {
		p.requirements.close(end)
		if err := p.closeRequirementSection(*section); err != nil {
			return err
		}
		p.requirements = nil
	}
	if p.renames != nil {
		if err := p.renames.close(); err != nil {
			return err
		}
		if len(p.renames.operations) == 0 {
			return unsupported(CodeEmptyRequirements, p.path, section.Line, section.Title)
		}
		p.spec.Operations = append(p.spec.Operations, p.renames.operations...)
		p.renames = nil
	}
	return nil
}

func (p *deltaSpecParser) closeRequirementSection(section Section) error {
	collected := p.requirements.requirements
	if len(collected) == 0 {
		return unsupported(CodeEmptyRequirements, p.path, section.Line, section.Title)
	}
	if p.requirements.scenarios {
		if err := p.requirements.requireScenarios(); err != nil {
			return err
		}
	}
	kind := operationKind(section.Kind)
	for _, requirement := range collected {
		p.spec.Operations = append(p.spec.Operations, Operation{
			Kind:      kind,
			Name:      requirement.Name,
			Line:      requirement.Line,
			Heading:   requirement.Heading,
			Text:      requirement.Text,
			Block:     requirement.Block,
			Scenarios: requirement.Scenarios,
		})
	}
	return nil
}

func operationKind(kind SectionKind) OperationKind {
	for _, candidate := range deltaSectionTypes {
		if candidate.kind == kind {
			return candidate.operation
		}
	}
	return ""
}

func (p *deltaSpecParser) validate() error {
	if len(p.spec.Operations) == 0 {
		return unsupported(CodeEmptyDelta, p.path, 0, "no delta operations")
	}
	if p.spec.PurposeSection >= 0 {
		purpose := p.spec.Sections[p.spec.PurposeSection]
		if !hasContent(p.lines, purpose.Body) {
			return unsupported(CodeEmptyPurpose, p.path, purpose.Line, "")
		}
	}
	return nil
}

type pendingRename struct {
	name string
	line line
}

type renameCollector struct {
	path       string
	pending    *pendingRename
	operations []Operation
}

func (c *renameCollector) consume(current line) error {
	if c.pending != nil {
		return c.completeRename(current)
	}
	if current.kind == lineBlank {
		return nil
	}
	if current.kind != lineText {
		return unsupported(CodeMalformedRename, c.path, current.number, "expected a FROM line")
	}
	if strings.HasPrefix(current.text, renameToLabel) {
		return unsupported(CodeMalformedRename, c.path, current.number, "TO without FROM")
	}
	name, err := c.renameTarget(current, renameFromLabel)
	if err != nil {
		return err
	}
	for _, existing := range c.operations {
		if existing.Name == name {
			return unsupported(CodeDuplicateRequirement, c.path, current.number, name)
		}
	}
	c.pending = &pendingRename{name: name, line: current}
	return nil
}

func (c *renameCollector) completeRename(current line) error {
	from := *c.pending
	c.pending = nil
	if current.kind != lineText || !strings.HasPrefix(current.text, renameToLabel) {
		return unsupported(CodeMalformedRename, c.path, from.line.number, "FROM without an adjacent TO")
	}
	name, err := c.renameTarget(current, renameToLabel)
	if err != nil {
		return err
	}
	if name == from.name {
		return unsupported(CodeMalformedRename, c.path, current.number, "TO repeats the FROM name")
	}
	for _, existing := range c.operations {
		if existing.NewName == name {
			return unsupported(CodeDuplicateRequirement, c.path, current.number, name)
		}
	}
	pair := Span{Start: from.line.span.Start, End: current.span.End}
	c.operations = append(c.operations, Operation{
		Kind:    OperationRenamed,
		Name:    from.name,
		NewName: name,
		Line:    from.line.number,
		NewLine: current.number,
		Text:    pair,
		Block:   pair,
	})
	return nil
}

func (c *renameCollector) renameTarget(current line, label string) (string, error) {
	text := strings.TrimRight(current.text, " \t")
	quoted, ok := strings.CutPrefix(text, label)
	if !ok {
		return "", unsupported(CodeMalformedRename, c.path, current.number, "expected "+strings.TrimSpace(label))
	}
	inner, ok := strings.CutPrefix(quoted, renameHeading)
	if !ok || !strings.HasSuffix(inner, "`") {
		return "", unsupported(CodeMalformedRename, c.path, current.number, "expected a quoted requirement heading")
	}
	name := strings.TrimSpace(strings.TrimSuffix(inner, "`"))
	if strings.Contains(name, "`") {
		return "", unsupported(CodeMalformedRename, c.path, current.number, "backtick in requirement name")
	}
	if name == "" {
		return "", unsupported(CodeEmptyName, c.path, current.number, "requirement")
	}
	return name, nil
}

func (c *renameCollector) close() error {
	if c.pending != nil {
		return unsupported(CodeMalformedRename, c.path, c.pending.line.number, "FROM without an adjacent TO")
	}
	return nil
}
