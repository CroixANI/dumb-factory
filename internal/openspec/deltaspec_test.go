package openspec

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const deltaFixturePath = "openspec/changes/sample-change/specs/sample-capability/spec.md"

func readDeltaFixture(t *testing.T) []byte {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("testdata", "delta-spec.md"))
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func mustParseDelta(t *testing.T, source []byte) DeltaSpec {
	t.Helper()
	delta, err := ParseDeltaSpec(deltaFixturePath, source)
	if err != nil {
		t.Fatalf("ParseDeltaSpec: %v", err)
	}
	return delta
}

type operationSummary struct {
	kind    OperationKind
	name    string
	newName string
	line    int
	newLine int
}

func summarize(operations []Operation) []operationSummary {
	var summaries []operationSummary
	for _, operation := range operations {
		summaries = append(summaries, operationSummary{operation.Kind, operation.Name, operation.NewName, operation.Line, operation.NewLine})
	}
	return summaries
}

func operationScenarios(operation Operation) []string {
	var names []string
	for _, scenario := range operation.Scenarios {
		names = append(names, scenario.Name)
	}
	return names
}

func TestParseDeltaSpecFixture(t *testing.T) {
	source := readDeltaFixture(t)
	delta := mustParseDelta(t, source)

	if delta.Path != deltaFixturePath || delta.Title != "Spec Delta" {
		t.Fatalf("path %q title %q", delta.Path, delta.Title)
	}
	if got := string(delta.Bytes(delta.TitleHeading)); got != "# Spec Delta\n" {
		t.Fatalf("title heading %q", got)
	}
	if delta.LineEnding != LineEndingLF || !delta.FinalNewline {
		t.Fatalf("line ending %q final newline %t", delta.LineEnding, delta.FinalNewline)
	}

	var titles []string
	var kinds []SectionKind
	for _, section := range delta.Sections {
		titles = append(titles, section.Title)
		kinds = append(kinds, section.Kind)
	}
	if want := []string{"Purpose", "ADDED Requirements", "MODIFIED Requirements", "REMOVED Requirements", "RENAMED Requirements"}; !slices.Equal(titles, want) {
		t.Fatalf("sections %q, want %q", titles, want)
	}
	if want := []SectionKind{SectionPurpose, SectionAdded, SectionModified, SectionRemoved, SectionRenamed}; !slices.Equal(kinds, want) {
		t.Fatalf("section kinds %v, want %v", kinds, want)
	}
	if delta.PurposeSection != 0 {
		t.Fatalf("purpose section %d", delta.PurposeSection)
	}
	if got := string(delta.Bytes(delta.Sections[0].Body)); got != "\nDefines a sample capability used to exercise the delta parser.\n\n" {
		t.Fatalf("purpose body %q", got)
	}
	last := delta.Sections[len(delta.Sections)-1]
	if last.Body.End != len(source) {
		t.Fatalf("last section ends at %d of %d", last.Body.End, len(source))
	}

	want := []operationSummary{
		{OperationAdded, "Added requirement", "", 9, 0},
		{OperationAdded, "Second addition", "", 23, 0},
		{OperationModified, "Modified requirement", "", 32, 0},
		{OperationRemoved, "Removed requirement", "", 47, 0},
		{OperationRemoved, "Removed without reason", "", 53, 0},
		{OperationRenamed, "Old name", "New name", 57, 58},
		{OperationRenamed, "Spaced old", "Spaced new", 60, 61},
	}
	if got := summarize(delta.Operations); !slices.Equal(got, want) {
		t.Fatalf("operations %+v, want %+v", got, want)
	}

	added, second, modified := delta.Operations[0], delta.Operations[1], delta.Operations[2]
	if got := operationScenarios(added); !slices.Equal(got, []string{"Added scenario"}) {
		t.Fatalf("added scenarios %q", got)
	}
	if got := operationScenarios(second); !slices.Equal(got, []string{"Compact scenario"}) {
		t.Fatalf("second scenarios %q", got)
	}
	if got := operationScenarios(modified); !slices.Equal(got, []string{"Replacement scenario"}) {
		t.Fatalf("modified scenarios %q", got)
	}
	if got := string(delta.Bytes(added.Heading)); got != "### Requirement: Added requirement\n" {
		t.Fatalf("added heading %q", got)
	}
	if added.Block.End != second.Heading.Start {
		t.Fatalf("added block ends at %d, second starts at %d", added.Block.End, second.Heading.Start)
	}
	if got := string(delta.Bytes(Span{Start: added.Text.End, End: added.Block.End})); got != "\n\n" {
		t.Fatalf("added trailing blank lines %q", got)
	}
	if !strings.HasSuffix(string(delta.Bytes(added.Text)), "- **THEN** the parser ignores them\n") {
		t.Fatalf("added text %q", delta.Bytes(added.Text))
	}
	if second.Block.End != delta.Sections[2].Heading.Start {
		t.Fatalf("second block %v", second.Block)
	}
	if !strings.HasSuffix(string(delta.Bytes(modified.Text)), "- **THEN** its scenarios come with it\n") {
		t.Fatalf("modified text %q", delta.Bytes(modified.Text))
	}

	removed, bare := delta.Operations[3], delta.Operations[4]
	if removed.Scenarios != nil || bare.Scenarios != nil {
		t.Fatal("removed operations carry scenarios")
	}
	if got := string(delta.Bytes(bare.Text)); got != "### Requirement: Removed without reason\n" {
		t.Fatalf("bare removal text %q", got)
	}

	rename := delta.Operations[5]
	if got := string(delta.Bytes(rename.Block)); got != "- FROM: `### Requirement: Old name`\n- TO: `### Requirement: New name`\n" {
		t.Fatalf("rename block %q", got)
	}
	if rename.Heading != (Span{}) || rename.Scenarios != nil {
		t.Fatalf("rename heading %v scenarios %v", rename.Heading, rename.Scenarios)
	}
}

func TestParseDeltaSpecLineEndings(t *testing.T) {
	lf := readDeltaFixture(t)
	crlf := bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))
	for _, tc := range []struct {
		name         string
		source       []byte
		ending       LineEnding
		finalNewline bool
	}{
		{"lf without final newline", bytes.TrimSuffix(lf, []byte("\n")), LineEndingLF, false},
		{"crlf", crlf, LineEndingCRLF, true},
		{"crlf without final newline", bytes.TrimSuffix(crlf, []byte("\r\n")), LineEndingCRLF, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delta := mustParseDelta(t, tc.source)
			if delta.LineEnding != tc.ending || delta.FinalNewline != tc.finalNewline {
				t.Fatalf("line ending %q final newline %t", delta.LineEnding, delta.FinalNewline)
			}
			if !bytes.Equal(delta.Source(), tc.source) {
				t.Fatal("source changed")
			}
			if len(delta.Operations) != 7 {
				t.Fatalf("operations %+v", summarize(delta.Operations))
			}
			rename := delta.Operations[len(delta.Operations)-1]
			if rename.Name != "Spaced old" || rename.NewName != "Spaced new" || rename.Block.End != len(tc.source) {
				t.Fatalf("rename %+v source %d", rename, len(tc.source))
			}
		})
	}
}

func TestParseDeltaSpecOperations(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  []operationSummary
	}{
		{
			"added only",
			[]string{"## ADDED Requirements", "### Requirement: A", "#### Scenario: S"},
			[]operationSummary{{OperationAdded, "A", "", 2, 0}},
		},
		{
			"modified only",
			[]string{"## MODIFIED Requirements", "", "### Requirement: A", "Text.", "#### Scenario: S"},
			[]operationSummary{{OperationModified, "A", "", 3, 0}},
		},
		{
			"removed only",
			[]string{"## REMOVED Requirements", "### Requirement: A", "**Reason**: gone."},
			[]operationSummary{{OperationRemoved, "A", "", 2, 0}},
		},
		{
			"renamed only",
			[]string{"## RENAMED Requirements", "- FROM: `### Requirement: A`", "- TO: `### Requirement: B`"},
			[]operationSummary{{OperationRenamed, "A", "B", 2, 3}},
		},
		{
			"rename with trailing whitespace",
			[]string{"## RENAMED Requirements", "- FROM: `### Requirement: A` ", "- TO: `### Requirement:B`\t"},
			[]operationSummary{{OperationRenamed, "A", "B", 2, 3}},
		},
		{
			"sections in any order",
			[]string{"## RENAMED Requirements", "- FROM: `### Requirement: A`", "- TO: `### Requirement: B`", "## MODIFIED Requirements", "### Requirement: B", "#### Scenario: S", "## Purpose", "Text."},
			[]operationSummary{{OperationRenamed, "A", "B", 2, 3}, {OperationModified, "B", "", 5, 0}},
		},
		{
			"same name in different sections",
			[]string{"## ADDED Requirements", "### Requirement: A", "#### Scenario: S", "## REMOVED Requirements", "### Requirement: A"},
			[]operationSummary{{OperationAdded, "A", "", 2, 0}, {OperationRemoved, "A", "", 5, 0}},
		},
		{
			"removed body ignores scenario headings",
			[]string{"## REMOVED Requirements", "### Requirement: A", "#### Scenario:", "##### Notes"},
			[]operationSummary{{OperationRemoved, "A", "", 2, 0}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delta := mustParseDelta(t, document(tc.lines...))
			if delta.Title != "" || delta.TitleHeading != (Span{}) {
				t.Fatalf("title %q heading %v", delta.Title, delta.TitleHeading)
			}
			if got := summarize(delta.Operations); !slices.Equal(got, tc.want) {
				t.Fatalf("operations %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseDeltaSpecHeadingsInsideFences(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"fenced section heading", []string{"```", "## Unknown section", "```"}},
		{"fenced requirement heading", []string{"~~~", "### Requirement: Hidden", "~~~"}},
		{"fenced title", []string{"````", "# Another title", "```", "````"}},
		{"fenced delta heading", []string{"```", "## ADDED Requirements", "```"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := append([]string{"## ADDED Requirements", "### Requirement: A"}, tc.lines...)
			lines = append(lines, "#### Scenario: S")
			delta := mustParseDelta(t, document(lines...))
			if want := []operationSummary{{OperationAdded, "A", "", 2, 0}}; !slices.Equal(summarize(delta.Operations), want) {
				t.Fatalf("operations %+v", summarize(delta.Operations))
			}
			if len(delta.Sections) != 1 {
				t.Fatalf("sections %+v", delta.Sections)
			}
		})
	}
}

func TestParseDeltaSpecRejectsUnsupportedStructures(t *testing.T) {
	added := []string{"## ADDED Requirements", "### Requirement: A", "#### Scenario: S"}
	with := func(lines ...string) []byte {
		return document(append(slices.Clone(added), lines...)...)
	}
	for _, tc := range []struct {
		name   string
		source []byte
		code   Code
		line   int
	}{
		{"byte order mark", append([]byte{0xEF, 0xBB, 0xBF}, document(added...)...), CodeEncoding, 1},
		{"unclosed fence", with("```"), CodeUnclosedFence, 4},
		{"indented heading", with(" ## MODIFIED Requirements"), CodeHeadingSyntax, 4},
		{"empty document", nil, CodeEmptyDelta, 0},
		{"title only", document("# Spec Delta"), CodeEmptyDelta, 0},
		{"purpose only", document("# Spec Delta", "## Purpose", "Text."), CodeEmptyDelta, 0},
		{"late title", document(append([]string{"", "# Spec Delta"}, added...)...), CodeTitle, 2},
		{"repeated title", document(append([]string{"# Spec Delta", "# Again"}, added...)...), CodeTitle, 2},
		{"text before first section", document(append([]string{"# Spec Delta", "Intro."}, added...)...), CodeUnexpectedContent, 2},
		{"duplicate added section", with("## ADDED Requirements", "### Requirement: B", "#### Scenario: S"), CodeDuplicateSection, 4},
		{"duplicate section case", with("## added requirements"), CodeDuplicateSection, 4},
		{"duplicate purpose", document(append([]string{"## Purpose", "Text.", "## Purpose", "Again."}, added...)...), CodeDuplicateSection, 3},
		{"lower case delta section", with("## Modified Requirements"), CodeHeadingSyntax, 4},
		{"lower case purpose", with("## purpose", "Text."), CodeHeadingSyntax, 4},
		{"main requirements section", with("## Requirements"), CodeUnknownSection, 4},
		{"unknown section", with("## Notes"), CodeUnknownSection, 4},
		{"empty purpose", document(append([]string{"## Purpose", "", "  "}, added...)...), CodeEmptyPurpose, 1},
		{"requirement in purpose", document(append([]string{"## Purpose", "Text.", "### Requirement: Early"}, added...)...), CodeMisplacedHeading, 3},
		{"empty added section", document("## ADDED Requirements", "", "## MODIFIED Requirements", "### Requirement: A", "#### Scenario: S"), CodeEmptyRequirements, 1},
		{"empty removed section", with("## REMOVED Requirements"), CodeEmptyRequirements, 4},
		{"empty renamed section", with("## RENAMED Requirements", ""), CodeEmptyRequirements, 4},
		{"text before first requirement", document("## ADDED Requirements", "Intro.", "### Requirement: A", "#### Scenario: S"), CodeUnexpectedContent, 2},
		{"removed list item", with("## REMOVED Requirements", "- `### Requirement: A`"), CodeUnexpectedContent, 5},
		{"other H3 in added", with("### Notes"), CodeMisplacedHeading, 4},
		{"other H3 in removed", with("## REMOVED Requirements", "### Requirement: B", "### Reason"), CodeMisplacedHeading, 6},
		{"empty requirement name", with("### Requirement: "), CodeEmptyName, 4},
		{"empty scenario name", with("#### Scenario:  "), CodeEmptyName, 4},
		{"duplicate added requirement", with("", "### Requirement:  A ", "#### Scenario: T"), CodeDuplicateRequirement, 5},
		{"duplicate removed requirement", with("## REMOVED Requirements", "### Requirement: B", "### Requirement: B"), CodeDuplicateRequirement, 6},
		{"added without scenario", with("### Requirement: B", "Text only."), CodeMissingScenario, 4},
		{"modified without scenario", document("## MODIFIED Requirements", "### Requirement: A", "```", "#### Scenario: Hidden", "```"), CodeMissingScenario, 2},
		{"rename FROM without TO", with("## RENAMED Requirements", "- FROM: `### Requirement: A`"), CodeMalformedRename, 5},
		{"rename blank between FROM and TO", with("## RENAMED Requirements", "- FROM: `### Requirement: A`", "", "- TO: `### Requirement: B`"), CodeMalformedRename, 5},
		{"rename FROM followed by FROM", with("## RENAMED Requirements", "- FROM: `### Requirement: A`", "- FROM: `### Requirement: B`", "- TO: `### Requirement: C`"), CodeMalformedRename, 5},
		{"rename FROM before next section", with("## RENAMED Requirements", "- FROM: `### Requirement: A`", "## REMOVED Requirements", "### Requirement: A"), CodeMalformedRename, 5},
		{"rename TO without FROM", with("## RENAMED Requirements", "- TO: `### Requirement: B`"), CodeMalformedRename, 5},
		{"rename TO before FROM", with("## RENAMED Requirements", "- TO: `### Requirement: B`", "- FROM: `### Requirement: A`"), CodeMalformedRename, 5},
		{"rename without backticks", with("## RENAMED Requirements", "- FROM: ### Requirement: A", "- TO: ### Requirement: B"), CodeMalformedRename, 5},
		{"rename without heading prefix", with("## RENAMED Requirements", "- FROM: `A`", "- TO: `B`"), CodeMalformedRename, 5},
		{"rename with wrong heading level", with("## RENAMED Requirements", "- FROM: `#### Requirement: A`", "- TO: `#### Requirement: B`"), CodeMalformedRename, 5},
		{"rename lower case label", with("## RENAMED Requirements", "- from: `### Requirement: A`", "- to: `### Requirement: B`"), CodeMalformedRename, 5},
		{"rename missing list marker", with("## RENAMED Requirements", "FROM: `### Requirement: A`", "TO: `### Requirement: B`"), CodeMalformedRename, 5},
		{"rename unterminated quote", with("## RENAMED Requirements", "- FROM: `### Requirement: A`", "- TO: `### Requirement: B"), CodeMalformedRename, 6},
		{"rename backtick in name", with("## RENAMED Requirements", "- FROM: `### Requirement: A`", "- TO: `### Requirement: B` and `C`"), CodeMalformedRename, 6},
		{"rename to same name", with("## RENAMED Requirements", "- FROM: `### Requirement: A`", "- TO: `### Requirement:  A `"), CodeMalformedRename, 6},
		{"rename empty name", with("## RENAMED Requirements", "- FROM: `### Requirement: `", "- TO: `### Requirement: B`"), CodeEmptyName, 5},
		{"rename text line", with("## RENAMED Requirements", "Renames follow."), CodeMalformedRename, 5},
		{"rename heading", with("## RENAMED Requirements", "### Requirement: A"), CodeMalformedRename, 5},
		{"rename fenced pair", with("## RENAMED Requirements", "```", "- FROM: `### Requirement: A`", "- TO: `### Requirement: B`", "```"), CodeMalformedRename, 5},
		{"rename duplicate FROM", with("## RENAMED Requirements", "- FROM: `### Requirement: A`", "- TO: `### Requirement: B`", "- FROM: `### Requirement: A`", "- TO: `### Requirement: C`"), CodeDuplicateRequirement, 7},
		{"rename duplicate TO", with("## RENAMED Requirements", "- FROM: `### Requirement: A`", "- TO: `### Requirement: C`", "- FROM: `### Requirement: B`", "- TO: `### Requirement: C`"), CodeDuplicateRequirement, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseDeltaSpec(deltaFixturePath, tc.source)
			var diagnostic Diagnostic
			if !errors.As(err, &diagnostic) {
				t.Fatalf("error %v is not a diagnostic", err)
			}
			if diagnostic.Class != ClassUnsupported || diagnostic.Code != tc.code || diagnostic.Line != tc.line || diagnostic.Path != deltaFixturePath {
				t.Fatalf("diagnostic %+v, want code %s line %d", diagnostic, tc.code, tc.line)
			}
		})
	}
}

func TestParseDeltaSpecCopiesSource(t *testing.T) {
	source := readDeltaFixture(t)
	delta := mustParseDelta(t, source)
	source[0] = 'X'
	if delta.Source()[0] != '#' {
		t.Fatal("delta shares the caller's buffer")
	}
	returned := delta.Source()
	returned[0] = 'Y'
	if delta.Bytes(delta.TitleHeading)[0] != '#' {
		t.Fatal("Source exposes the internal buffer")
	}
}
