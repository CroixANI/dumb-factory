package openspec

import (
	"bytes"
	"slices"
	"testing"
)

func crlf(source []byte) []byte {
	return bytes.ReplaceAll(source, []byte("\n"), []byte("\r\n"))
}

func withoutFinalNewline(source []byte) []byte {
	return bytes.TrimSuffix(bytes.TrimSuffix(source, []byte("\n")), []byte("\r"))
}

func joinLines(parts ...[]string) []string {
	var lines []string
	for _, part := range parts {
		lines = append(lines, part...)
	}
	return lines
}

func applyToMain(t *testing.T, capability string, main, delta []byte) ([]byte, []Diagnostic) {
	t.Helper()
	current := mustParse(t, main)
	return ApplyDelta(capability, &current, mustParseDelta(t, delta))
}

func mustApply(t *testing.T, capability string, main, delta []byte) []byte {
	t.Helper()
	result, diagnostics := applyToMain(t, capability, main, delta)
	if len(diagnostics) > 0 {
		t.Fatalf("ApplyDelta: %v", diagnostics)
	}
	return result
}

func diagnosticCodes(diagnostics []Diagnostic) []Code {
	var codes []Code
	for _, diagnostic := range diagnostics {
		codes = append(codes, diagnostic.Code)
	}
	return codes
}

func expectRejected(t *testing.T, result []byte, diagnostics []Diagnostic, want ...Code) {
	t.Helper()
	if result != nil {
		t.Fatalf("result %q, want none", result)
	}
	if got := diagnosticCodes(diagnostics); !slices.Equal(got, want) {
		t.Fatalf("codes %q, want %q: %v", got, want, diagnostics)
	}
	for _, diagnostic := range diagnostics {
		if diagnostic.Class != ClassUnsupported {
			t.Fatalf("class %q in %v", diagnostic.Class, diagnostic)
		}
	}
}

func requirementBlock(name string) []string {
	return []string{"### Requirement: " + name, name + " text.", "", "#### Scenario: " + name + " works", "- **WHEN** " + name, "- **THEN** done"}
}

func threeRequirementSpec(trailing ...string) []byte {
	lines := joinLines(minimalSpec(requirementBlock("One")...), []string{""}, requirementBlock("Two"), []string{"", ""}, requirementBlock("Three"))
	return document(append(lines, trailing...)...)
}

func TestApplyDeltaCreatesCanonicalSpec(t *testing.T) {
	delta := document(joinLines(
		[]string{"# Delta title", "", "## Purpose", "", "", "Purpose line one.", "Purpose line two.", "", "", "## ADDED Requirements", ""},
		requirementBlock("Alpha"), []string{"", "", ""}, requirementBlock("Beta"), []string{""},
	)...)
	want := document(joinLines(
		[]string{"# new-capability Specification", "", "## Purpose", "", "Purpose line one.", "Purpose line two.", "", "## Requirements", ""},
		requirementBlock("Alpha"), []string{""}, requirementBlock("Beta"),
	)...)

	result, diagnostics := ApplyDelta("new-capability", nil, mustParseDelta(t, delta))
	if len(diagnostics) > 0 {
		t.Fatalf("ApplyDelta: %v", diagnostics)
	}
	if !bytes.Equal(result, want) {
		t.Fatalf("result\n%q\nwant\n%q", result, want)
	}

	result, diagnostics = ApplyDelta("new-capability", nil, mustParseDelta(t, withoutFinalNewline(crlf(delta))))
	if len(diagnostics) > 0 {
		t.Fatalf("ApplyDelta CRLF: %v", diagnostics)
	}
	if !bytes.Equal(result, crlf(want)) {
		t.Fatalf("CRLF result\n%q\nwant\n%q", result, crlf(want))
	}
}

func TestApplyDeltaRejectsNewCapabilityWithoutExplicitContent(t *testing.T) {
	added := joinLines([]string{"## ADDED Requirements", ""}, requirementBlock("Alpha"))
	cases := map[string]struct {
		delta []byte
		want  []Code
	}{
		"missing purpose": {document(added...), []Code{CodeMissingSection}},
		"modified": {
			document(joinLines([]string{"## Purpose", "", "Text.", "", "## MODIFIED Requirements", ""}, requirementBlock("Alpha"))...),
			[]Code{CodeMissingTarget},
		},
		"removed and renamed": {
			document(joinLines(
				[]string{"## Purpose", "", "Text.", ""}, added,
				[]string{"", "## REMOVED Requirements", "", "### Requirement: Gone", "", "## RENAMED Requirements", "", "- FROM: `### Requirement: Old`", "- TO: `### Requirement: New`"},
			)...),
			[]Code{CodeMissingTarget, CodeMissingTarget},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result, diagnostics := ApplyDelta("new-capability", nil, mustParseDelta(t, tc.delta))
			expectRejected(t, result, diagnostics, tc.want...)
		})
	}
}

func TestApplyDeltaRenamesThenModifies(t *testing.T) {
	delta := document(joinLines(
		[]string{"## MODIFIED Requirements", ""}, requirementBlock("Second"),
		[]string{"", "## RENAMED Requirements", "", "- FROM: `### Requirement: Two`", "- TO: `### Requirement: Second`"},
	)...)
	want := document(joinLines(minimalSpec(requirementBlock("One")...), []string{""}, requirementBlock("Second"), []string{"", ""}, requirementBlock("Three"), []string{"", "## Notes", "", "Notes."})...)

	result := mustApply(t, "x", threeRequirementSpec("", "## Notes", "", "Notes."), delta)
	if !bytes.Equal(result, want) {
		t.Fatalf("result\n%q\nwant\n%q", result, want)
	}
}

func TestApplyDeltaRenamesOnlyTheHeading(t *testing.T) {
	source := readFixture(t)
	delta := document("## RENAMED Requirements", "", "- FROM: `### Requirement: Second requirement`", "- TO: `### Requirement: Renamed requirement`")
	want := bytes.Replace(source, []byte("### Requirement:   Second requirement\n"), []byte("### Requirement: Renamed requirement\n"), 1)

	result := mustApply(t, "sample-capability", source, delta)
	if !bytes.Equal(result, want) {
		t.Fatalf("result\n%q\nwant\n%q", result, want)
	}
}

func TestApplyDeltaPreservesUntouchedBytes(t *testing.T) {
	source := readFixture(t)
	spec := mustParse(t, source)
	first, second := spec.Requirements[0], spec.Requirements[1]
	modified := requirementBlock("First requirement")
	added := requirementBlock("Third requirement")
	delta := document(joinLines([]string{"## ADDED Requirements", ""}, added, []string{"", "## MODIFIED Requirements", ""}, modified)...)

	want := bytes.Join([][]byte{
		source[:first.Block.Start],
		document(modified...),
		source[first.Text.End:second.Text.End],
		[]byte("\n"),
		document(added...),
		source[second.Text.End:],
	}, nil)
	result := mustApply(t, "sample-capability", source, delta)
	if !bytes.Equal(result, want) {
		t.Fatalf("result\n%q\nwant\n%q", result, want)
	}
}

func TestApplyDeltaRemovesRequirements(t *testing.T) {
	main := threeRequirementSpec("", "## Notes", "", "Notes.")
	notes := []string{"", "## Notes", "", "Notes."}
	cases := map[string]struct {
		name string
		want []byte
	}{
		"first":  {"One", document(joinLines(minimalSpec(requirementBlock("Two")...), []string{"", ""}, requirementBlock("Three"), notes)...)},
		"middle": {"Two", document(joinLines(minimalSpec(requirementBlock("One")...), []string{""}, requirementBlock("Three"), notes)...)},
		"last":   {"Three", document(joinLines(minimalSpec(requirementBlock("One")...), []string{""}, requirementBlock("Two"), notes)...)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			delta := document("## REMOVED Requirements", "", "### Requirement: "+tc.name, "**Reason**: Obsolete.")
			result := mustApply(t, "x", main, delta)
			if !bytes.Equal(result, tc.want) {
				t.Fatalf("result\n%q\nwant\n%q", result, tc.want)
			}
		})
	}
}

func TestApplyDeltaComparesPurpose(t *testing.T) {
	main := threeRequirementSpec()
	added := joinLines([]string{"## ADDED Requirements", ""}, requirementBlock("Four"))

	equivalent := crlf(document(joinLines([]string{"# Delta", "", "## Purpose", "", "", "Purpose text.", "", "", ""}, added)...))
	want := document(joinLines(minimalSpec(requirementBlock("One")...), []string{""}, requirementBlock("Two"), []string{"", ""}, requirementBlock("Three"), []string{""}, requirementBlock("Four"))...)
	if result := mustApply(t, "x", main, equivalent); !bytes.Equal(result, want) {
		t.Fatalf("result\n%q\nwant\n%q", result, want)
	}

	different := document(joinLines([]string{"## Purpose", "", "Another purpose.", ""}, added)...)
	result, diagnostics := applyToMain(t, "x", main, different)
	expectRejected(t, result, diagnostics, CodePurposeMismatch)
	if diagnostics[0].Path != deltaFixturePath || diagnostics[0].Line != 1 {
		t.Fatalf("diagnostic %v", diagnostics[0])
	}
}

func TestApplyDeltaRejectsTargetsAndCollisions(t *testing.T) {
	cases := map[string]struct {
		delta []byte
		want  []Code
		lines []int
	}{
		"duplicate addition": {
			document(joinLines([]string{"## ADDED Requirements", ""}, requirementBlock("Two"))...),
			[]Code{CodeDuplicateAddition}, []int{3},
		},
		"missing targets": {
			document(joinLines(
				[]string{"## MODIFIED Requirements", ""}, requirementBlock("Missing"),
				[]string{"", "## REMOVED Requirements", "", "### Requirement: Absent", "", "## RENAMED Requirements", "", "- FROM: `### Requirement: Unknown`", "- TO: `### Requirement: Known`"},
			)...),
			[]Code{CodeMissingTarget, CodeMissingTarget, CodeMissingTarget}, []int{16, 12, 3},
		},
		"rename collision": {
			document("## RENAMED Requirements", "", "- FROM: `### Requirement: One`", "- TO: `### Requirement: Three`"),
			[]Code{CodeRenameCollision}, []int{4},
		},
		"removal and addition": {
			document(joinLines([]string{"## REMOVED Requirements", "", "### Requirement: Two", "", "## ADDED Requirements", ""}, requirementBlock("Two"))...),
			[]Code{CodeOperationConflict}, []int{7},
		},
		"modify the old name of a rename": {
			document(joinLines(
				[]string{"## RENAMED Requirements", "", "- FROM: `### Requirement: One`", "- TO: `### Requirement: First`", "", "## MODIFIED Requirements", ""},
				requirementBlock("One"),
			)...),
			[]Code{CodeOperationConflict}, []int{8},
		},
		"rename chain": {
			document("## RENAMED Requirements", "", "- FROM: `### Requirement: One`", "- TO: `### Requirement: Four`", "", "- FROM: `### Requirement: Four`", "- TO: `### Requirement: Five`"),
			[]Code{CodeOperationConflict}, []int{6},
		},
		"remove a rename target": {
			document("## RENAMED Requirements", "", "- FROM: `### Requirement: One`", "- TO: `### Requirement: Four`", "", "## REMOVED Requirements", "", "### Requirement: Four"),
			[]Code{CodeOperationConflict}, []int{8},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result, diagnostics := applyToMain(t, "x", threeRequirementSpec(), tc.delta)
			expectRejected(t, result, diagnostics, tc.want...)
			var lines []int
			for _, diagnostic := range diagnostics {
				if diagnostic.Path != deltaFixturePath {
					t.Fatalf("path %q", diagnostic.Path)
				}
				lines = append(lines, diagnostic.Line)
			}
			if !slices.Equal(lines, tc.lines) {
				t.Fatalf("lines %v, want %v", lines, tc.lines)
			}
		})
	}
}

func TestApplyDeltaKeepsDestinationFormat(t *testing.T) {
	modifyLast := document(joinLines([]string{"## MODIFIED Requirements", ""}, requirementBlock("Three"), []string{"Extra line."})...)
	addFour := document(joinLines([]string{"## ADDED Requirements", ""}, requirementBlock("Four"))...)
	modifiedSpec := document(joinLines(minimalSpec(requirementBlock("One")...), []string{""}, requirementBlock("Two"), []string{"", ""}, requirementBlock("Three"), []string{"Extra line."})...)
	addedSpec := document(joinLines(minimalSpec(requirementBlock("One")...), []string{""}, requirementBlock("Two"), []string{"", ""}, requirementBlock("Three"), []string{""}, requirementBlock("Four"))...)
	cases := map[string]struct {
		main, delta, want []byte
	}{
		"CRLF without final newline": {withoutFinalNewline(crlf(threeRequirementSpec())), modifyLast, withoutFinalNewline(crlf(modifiedSpec))},
		"CRLF addition":              {crlf(threeRequirementSpec()), crlf(addFour), crlf(addedSpec)},
		"LF from CRLF delta":         {threeRequirementSpec(), withoutFinalNewline(crlf(addFour)), addedSpec},
		"addition at EOF":            {withoutFinalNewline(threeRequirementSpec()), addFour, withoutFinalNewline(addedSpec)},
		"trailing blank lines":       {threeRequirementSpec("", ""), addFour, append(slices.Clone(addedSpec), "\n\n"...)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result := mustApply(t, "x", tc.main, tc.delta)
			if !bytes.Equal(result, tc.want) {
				t.Fatalf("result\n%q\nwant\n%q", result, tc.want)
			}
		})
	}
}

func TestApplyDeltaVerifiesResult(t *testing.T) {
	removeAll := document("## REMOVED Requirements", "", "### Requirement: One", "", "### Requirement: Two", "", "### Requirement: Three")
	result, diagnostics := applyToMain(t, "x", threeRequirementSpec(), removeAll)
	expectRejected(t, result, diagnostics, CodeEmptyRequirements)
	if diagnostics[0].Path != fixturePath {
		t.Fatalf("path %q", diagnostics[0].Path)
	}

	addFour := document(joinLines([]string{"## ADDED Requirements", ""}, requirementBlock("Four"))...)
	result, diagnostics = applyToMain(t, "other", threeRequirementSpec(), addFour)
	expectRejected(t, result, diagnostics, CodeTitle)

	result, diagnostics = applyToMain(t, "Bad_Name", threeRequirementSpec(), addFour)
	expectRejected(t, result, diagnostics, CodeCapabilityName)
}

func TestMainSpecPath(t *testing.T) {
	if got := MainSpecPath("openspec-archive-planner"); got != "openspec/specs/openspec-archive-planner/spec.md" {
		t.Fatalf("path %q", got)
	}
}
