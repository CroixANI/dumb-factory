package openspec

import "strings"

type requirementCollector struct {
	path         string
	scenarios    bool
	requirements []Requirement
	open         bool
	lastContent  int
}

func newRequirementCollector(path string, scenarios bool) *requirementCollector {
	return &requirementCollector{path: path, scenarios: scenarios}
}

func (c *requirementCollector) consume(current line) error {
	if current.kind == lineHeading && current.level == requirementHeading {
		name, ok := strings.CutPrefix(current.heading, requirementPrefix)
		if !ok {
			return unsupported(CodeMisplacedHeading, c.path, current.number, current.heading)
		}
		return c.openRequirement(current, strings.TrimSpace(name))
	}
	if !c.open {
		if current.kind != lineBlank {
			return unsupported(CodeUnexpectedContent, c.path, current.number, "content before the first requirement")
		}
		return nil
	}
	if current.kind != lineBlank {
		c.lastContent = current.span.End
	}
	if c.scenarios && current.kind == lineHeading && current.level == scenarioHeading {
		if name, ok := strings.CutPrefix(current.heading, scenarioPrefix); ok {
			name = strings.TrimSpace(name)
			if name == "" {
				return unsupported(CodeEmptyName, c.path, current.number, "scenario")
			}
			last := &c.requirements[len(c.requirements)-1]
			last.Scenarios = append(last.Scenarios, Scenario{Name: name, Line: current.number, Heading: current.span})
		}
	}
	return nil
}

func (c *requirementCollector) openRequirement(current line, name string) error {
	if name == "" {
		return unsupported(CodeEmptyName, c.path, current.number, "requirement")
	}
	for _, existing := range c.requirements {
		if existing.Name == name {
			return unsupported(CodeDuplicateRequirement, c.path, current.number, name)
		}
	}
	c.close(current.span.Start)
	c.requirements = append(c.requirements, Requirement{Name: name, Line: current.number, Heading: current.span})
	c.open = true
	c.lastContent = current.span.End
	return nil
}

func (c *requirementCollector) close(end int) {
	if !c.open {
		return
	}
	last := &c.requirements[len(c.requirements)-1]
	last.Text = Span{Start: last.Heading.Start, End: c.lastContent}
	last.Block = Span{Start: last.Heading.Start, End: end}
	c.open = false
}

func (c *requirementCollector) requireScenarios() error {
	for _, requirement := range c.requirements {
		if len(requirement.Scenarios) == 0 {
			return unsupported(CodeMissingScenario, c.path, requirement.Line, requirement.Name)
		}
	}
	return nil
}

func hasContent(lines []line, span Span) bool {
	for _, current := range lines {
		if current.span.Start >= span.Start && current.span.End <= span.End && current.kind != lineBlank {
			return true
		}
	}
	return false
}
