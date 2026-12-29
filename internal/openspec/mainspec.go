package openspec

import (
	"slices"
	"strings"
)

type SectionKind int

const (
	SectionOther SectionKind = iota
	SectionPurpose
	SectionRequirements
	SectionAdded
	SectionModified
	SectionRemoved
	SectionRenamed
)

const (
	purposeTitle       = "Purpose"
	requirementsTitle  = "Requirements"
	requirementPrefix  = "Requirement:"
	scenarioPrefix     = "Scenario:"
	requirementHeading = 3
	scenarioHeading    = 4
	addedTitle         = "ADDED Requirements"
	modifiedTitle      = "MODIFIED Requirements"
	removedTitle       = "REMOVED Requirements"
	renamedTitle       = "RENAMED Requirements"
)

var deltaSectionTitles = []string{addedTitle, modifiedTitle, removedTitle, renamedTitle}

type Section struct {
	Title   string
	Kind    SectionKind
	Line    int
	Heading Span
	Body    Span
}

func (s Section) Span() Span {
	return Span{Start: s.Heading.Start, End: s.Body.End}
}

type Scenario struct {
	Name    string
	Line    int
	Heading Span
}

type Requirement struct {
	Name      string
	Line      int
	Heading   Span
	Text      Span
	Block     Span
	Scenarios []Scenario
}

type MainSpec struct {
	Path                string
	Title               string
	TitleHeading        Span
	Preamble            Span
	LineEnding          LineEnding
	FinalNewline        bool
	Sections            []Section
	PurposeSection      int
	RequirementsSection int
	Requirements        []Requirement
	source              []byte
}

func (m MainSpec) Source() []byte {
	return slices.Clone(m.source)
}

func (m MainSpec) Bytes(span Span) []byte {
	return slices.Clone(m.source[span.Start:span.End])
}

func (m MainSpec) Requirement(name string) (Requirement, bool) {
	for _, requirement := range m.Requirements {
		if requirement.Name == name {
			return cloneRequirement(requirement), true
		}
	}
	return Requirement{}, false
}

func cloneRequirement(requirement Requirement) Requirement {
	requirement.Scenarios = slices.Clone(requirement.Scenarios)
	return requirement
}

type mainSpecParser struct {
	path         string
	spec         MainSpec
	lines        []line
	sourceEnd    int
	requirements *requirementCollector
}

func ParseMainSpec(path string, source []byte) (MainSpec, error) {
	scanned, err := scanMarkdown(path, source)
	if err != nil {
		return MainSpec{}, err
	}
	parser := mainSpecParser{
		path:         path,
		lines:        scanned.lines,
		sourceEnd:    len(source),
		requirements: newRequirementCollector(path, true),
		spec: MainSpec{
			Path:                path,
			LineEnding:          scanned.lineEnding,
			FinalNewline:        scanned.finalNewline,
			PurposeSection:      -1,
			RequirementsSection: -1,
			source:              slices.Clone(source),
		},
	}
	if err := parser.parse(); err != nil {
		return MainSpec{}, err
	}
	return parser.spec, nil
}

func (p *mainSpecParser) parse() error {
	if len(p.lines) == 0 || p.lines[0].kind != lineHeading || p.lines[0].level != 1 {
		return unsupported(CodeTitle, p.path, 1, "missing H1 title")
	}
	title := p.lines[0]
	p.spec.Title = title.heading
	p.spec.TitleHeading = title.span
	p.spec.Preamble = Span{Start: 0, End: p.sourceEnd}
	for _, current := range p.lines[1:] {
		if err := p.consume(current); err != nil {
			return err
		}
	}
	p.closeSection(p.sourceEnd)
	p.spec.Requirements = p.requirements.requirements
	return p.validate()
}

func (p *mainSpecParser) consume(current line) error {
	if current.kind == lineHeading && current.level == 1 {
		return unsupported(CodeTitle, p.path, current.number, "repeated H1 title")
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
	section := p.spec.Sections[len(p.spec.Sections)-1]
	if section.Kind == SectionRequirements {
		return p.requirements.consume(current)
	}
	if current.kind == lineHeading && isStructuralHeading(current) {
		return unsupported(CodeMisplacedHeading, p.path, current.number, current.heading)
	}
	return nil
}

func isStructuralHeading(current line) bool {
	return (current.level == requirementHeading && strings.HasPrefix(current.heading, requirementPrefix)) ||
		(current.level == scenarioHeading && strings.HasPrefix(current.heading, scenarioPrefix))
}

func (p *mainSpecParser) openSection(current line) error {
	title := current.heading
	for _, delta := range deltaSectionTitles {
		if strings.EqualFold(title, delta) {
			return unsupported(CodeDeltaHeading, p.path, current.number, title)
		}
	}
	for _, existing := range p.spec.Sections {
		if strings.EqualFold(existing.Title, title) {
			return unsupported(CodeDuplicateSection, p.path, current.number, title)
		}
	}
	kind := SectionOther
	switch {
	case title == purposeTitle:
		kind = SectionPurpose
		p.spec.PurposeSection = len(p.spec.Sections)
	case title == requirementsTitle:
		kind = SectionRequirements
		p.spec.RequirementsSection = len(p.spec.Sections)
	case strings.EqualFold(title, purposeTitle), strings.EqualFold(title, requirementsTitle):
		return unsupported(CodeHeadingSyntax, p.path, current.number, title)
	}
	p.closeSection(current.span.Start)
	p.spec.Sections = append(p.spec.Sections, Section{
		Title:   title,
		Kind:    kind,
		Line:    current.number,
		Heading: current.span,
		Body:    Span{Start: current.span.End, End: p.sourceEnd},
	})
	return nil
}

func (p *mainSpecParser) closeSection(end int) {
	p.requirements.close(end)
	if len(p.spec.Sections) == 0 {
		p.spec.Preamble.End = end
		return
	}
	p.spec.Sections[len(p.spec.Sections)-1].Body.End = end
}

func (p *mainSpecParser) validate() error {
	if p.spec.PurposeSection < 0 {
		return unsupported(CodeMissingSection, p.path, 0, purposeTitle)
	}
	if p.spec.RequirementsSection < 0 {
		return unsupported(CodeMissingSection, p.path, 0, requirementsTitle)
	}
	purpose := p.spec.Sections[p.spec.PurposeSection]
	if !hasContent(p.lines, purpose.Body) {
		return unsupported(CodeEmptyPurpose, p.path, purpose.Line, "")
	}
	if len(p.spec.Requirements) == 0 {
		return unsupported(CodeEmptyRequirements, p.path, p.spec.Sections[p.spec.RequirementsSection].Line, "")
	}
	return p.requirements.requireScenarios()
}
