package openspec

import (
	"cmp"
	"fmt"
	"slices"
)

type Class string

const (
	ClassNotice      Class = "notice"
	ClassUnsupported Class = "unsupported"
	ClassInvalid     Class = "invalid"
)

type Code string

const (
	CodeEncoding             Code = "unsupported-encoding"
	CodeLineEnding           Code = "ambiguous-line-ending"
	CodeUnclosedFence        Code = "unclosed-fence"
	CodeHeadingSyntax        Code = "ambiguous-heading"
	CodeTitle                Code = "title"
	CodeDuplicateSection     Code = "duplicate-section"
	CodeMissingSection       Code = "missing-section"
	CodeEmptyPurpose         Code = "empty-purpose"
	CodeDeltaHeading         Code = "delta-heading"
	CodeMisplacedHeading     Code = "misplaced-heading"
	CodeUnexpectedContent    Code = "unexpected-content"
	CodeEmptyName            Code = "empty-name"
	CodeDuplicateRequirement Code = "duplicate-requirement"
	CodeEmptyRequirements    Code = "empty-requirements"
	CodeMissingScenario      Code = "missing-scenario"
	CodeUnknownSection       Code = "unknown-section"
	CodeEmptyDelta           Code = "empty-delta"
	CodeMalformedRename      Code = "malformed-rename"
	CodeCapabilityName       Code = "capability-name"
	CodeOperationConflict    Code = "conflicting-operations"
	CodeMissingTarget        Code = "missing-target"
	CodeRenameCollision      Code = "rename-collision"
	CodeDuplicateAddition    Code = "duplicate-addition"
	CodePurposeMismatch      Code = "purpose-mismatch"
	CodeRevision             Code = "revision"
	CodeDate                 Code = "date"
	CodeChangeName           Code = "change-name"
	CodeUnavailable          Code = "unavailable"
	CodeInconsistent         Code = "inconsistent-inventory"
	CodeDuplicateRecord      Code = "duplicate-record"
	CodeDuplicateEntry       Code = "duplicate-entry"
	CodeCaseAlias            Code = "case-alias"
	CodeUnsafePath           Code = "unsafe-path"
	CodeUnsafeMode           Code = "unsafe-mode"
	CodePathConflict         Code = "path-conflict"
	CodeDestinationExists    Code = "destination-exists"
	CodeEmptyTree            Code = "empty-tree"
	CodeAbsentChange         Code = "absent-change"
	CodeUncheckedTask        Code = "unchecked-task"
	CodeMissingDelta         Code = "missing-delta"
	CodeOverlappingChanges   Code = "overlapping-changes"
	CodeCompetingCreation    Code = "competing-creation"
	CodeIdenticalSpec        Code = "identical-spec"
	CodeWorkLimit            Code = "work-limit"
	CodeEditBudget           Code = "edit-budget"
	CodeDuplicateEdit        Code = "duplicate-edit"
	CodeUnexpectedEdit       Code = "unexpected-edit"
	CodeMoveMismatch         Code = "move-mismatch"
	CodeStaleContent         Code = "stale-content"
)

type Diagnostic struct {
	Class  Class
	Code   Code
	Path   string
	Line   int
	Detail string
}

func (d Diagnostic) Error() string {
	location := d.Path
	if d.Line > 0 {
		location = fmt.Sprintf("%s:%d", d.Path, d.Line)
	}
	if d.Detail == "" {
		return fmt.Sprintf("%s: %s %s", location, d.Class, d.Code)
	}
	return fmt.Sprintf("%s: %s %s: %s", location, d.Class, d.Code, d.Detail)
}

func (d Diagnostic) Blocking() bool {
	return d.Class == ClassUnsupported || d.Class == ClassInvalid
}

func compareDiagnostics(a, b Diagnostic) int {
	if c := cmp.Compare(a.Path, b.Path); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Line, b.Line); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Class, b.Class); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Code, b.Code); c != 0 {
		return c
	}
	return cmp.Compare(a.Detail, b.Detail)
}

func sortedDiagnostics(diagnostics []Diagnostic) []Diagnostic {
	sorted := slices.Clone(diagnostics)
	slices.SortStableFunc(sorted, compareDiagnostics)
	return sorted
}
