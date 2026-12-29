package openspec

import (
	"cmp"
	"slices"
)

type Content struct {
	Mode  Mode
	Bytes []byte
}

type Edit struct {
	Path   string
	Before *Content
	After  *Content
}

type Plan struct {
	revision string
	date     string
	edits    []Edit
	notices  []Diagnostic
}

func NewPlan(revision, date string, edits []Edit, notices []Diagnostic) Plan {
	cloned := make([]Edit, len(edits))
	for i, edit := range edits {
		cloned[i] = cloneEdit(edit)
	}
	slices.SortStableFunc(cloned, func(a, b Edit) int { return cmp.Compare(a.Path, b.Path) })
	return Plan{revision: revision, date: date, edits: cloned, notices: sortedDiagnostics(notices)}
}

func (p Plan) Revision() string {
	return p.revision
}

func (p Plan) Date() string {
	return p.date
}

func (p Plan) Edits() []Edit {
	edits := make([]Edit, len(p.edits))
	for i, edit := range p.edits {
		edits[i] = cloneEdit(edit)
	}
	return edits
}

func (p Plan) Notices() []Diagnostic {
	return slices.Clone(p.notices)
}

func cloneEdit(edit Edit) Edit {
	edit.Before = cloneContent(edit.Before)
	edit.After = cloneContent(edit.After)
	return edit
}

func cloneContent(content *Content) *Content {
	if content == nil {
		return nil
	}
	return &Content{Mode: content.Mode, Bytes: slices.Clone(content.Bytes)}
}

type Outcome string

const (
	OutcomePlanned     Outcome = "planned"
	OutcomeNoWork      Outcome = "no-work"
	OutcomeUnsupported Outcome = "unsupported"
	OutcomeInvalid     Outcome = "invalid"
)

type Result struct {
	outcome     Outcome
	plan        Plan
	diagnostics []Diagnostic
}

func Planned(plan Plan) Result {
	outcome := OutcomePlanned
	if len(plan.edits) == 0 {
		outcome = OutcomeNoWork
	}
	return Result{outcome: outcome, plan: plan}
}

func Rejected(diagnostics []Diagnostic) Result {
	outcome := OutcomeUnsupported
	for _, diagnostic := range diagnostics {
		if diagnostic.Class == ClassInvalid {
			outcome = OutcomeInvalid
		}
	}
	return Result{outcome: outcome, diagnostics: sortedDiagnostics(diagnostics)}
}

func (r Result) Outcome() Outcome {
	return r.outcome
}

func (r Result) Plan() (Plan, bool) {
	if r.outcome != OutcomePlanned && r.outcome != OutcomeNoWork {
		return Plan{}, false
	}
	return r.plan, true
}

func (r Result) Diagnostics() []Diagnostic {
	return slices.Clone(r.diagnostics)
}
