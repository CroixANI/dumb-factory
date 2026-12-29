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

const fixturePath = "openspec/specs/sample-capability/spec.md"

func readFixture(t *testing.T) []byte {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("testdata", "main-spec.md"))
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func document(lines ...string) []byte {
	return []byte(strings.Join(lines, "\n") + "\n")
}

func minimalSpec(requirements ...string) []string {
	return append([]string{"# x Specification", "", "## Purpose", "", "Purpose text.", "", "## Requirements", ""}, requirements...)
}

func mustParse(t *testing.T, source []byte) MainSpec {
	t.Helper()
	spec, err := ParseMainSpec(fixturePath, source)
	if err != nil {
		t.Fatalf("ParseMainSpec: %v", err)
	}
	return spec
}

func requirementNames(spec MainSpec) []string {
	var names []string
	for _, requirement := range spec.Requirements {
		names = append(names, requirement.Name)
	}
	return names
}

func scenarioNames(requirement Requirement) []string {
	var names []string
	for _, scenario := range requirement.Scenarios {
		names = append(names, scenario.Name)
	}
	return names
}

func TestParseMainSpecFixture(t *testing.T) {
	source := readFixture(t)
	spec := mustParse(t, source)

	if spec.Path != fixturePath || spec.Title != "sample-capability Specification" {
		t.Fatalf("path %q title %q", spec.Path, spec.Title)
	}
	if spec.LineEnding != LineEndingLF || !spec.FinalNewline {
		t.Fatalf("line ending %q final newline %t", spec.LineEnding, spec.FinalNewline)
	}
	if got := string(spec.Bytes(spec.TitleHeading)); got != "# sample-capability Specification\n" {
		t.Fatalf("title heading %q", got)
	}
	if got := string(spec.Bytes(spec.Preamble)); got != "# sample-capability Specification\n\n" {
		t.Fatalf("preamble %q", got)
	}

	var titles []string
	var kinds []SectionKind
	for _, section := range spec.Sections {
		titles = append(titles, section.Title)
		kinds = append(kinds, section.Kind)
	}
	if want := []string{"Purpose", "Design rationale", "Requirements", "Notes"}; !slices.Equal(titles, want) {
		t.Fatalf("sections %q, want %q", titles, want)
	}
	if want := []SectionKind{SectionPurpose, SectionOther, SectionRequirements, SectionOther}; !slices.Equal(kinds, want) {
		t.Fatalf("section kinds %v, want %v", kinds, want)
	}
	if spec.PurposeSection != 0 || spec.RequirementsSection != 2 {
		t.Fatalf("purpose %d requirements %d", spec.PurposeSection, spec.RequirementsSection)
	}

	rebuilt := spec.Bytes(spec.Preamble)
	for _, section := range spec.Sections {
		rebuilt = append(rebuilt, spec.Bytes(section.Span())...)
	}
	if !bytes.Equal(rebuilt, source) {
		t.Fatal("preamble and sections do not cover the source")
	}

	rationale := spec.Sections[1]
	start := bytes.Index(source, []byte("## Design rationale\n"))
	end := bytes.Index(source, []byte("## Requirements\n"))
	if !bytes.Equal(spec.Bytes(rationale.Span()), source[start:end]) {
		t.Fatalf("rationale span %q", spec.Bytes(rationale.Span()))
	}
	if got := string(spec.Bytes(spec.Sections[3].Body)); got != "\nUnrelated trailing section.\n" {
		t.Fatalf("notes body %q", got)
	}

	if want := []string{"First requirement", "Second requirement"}; !slices.Equal(requirementNames(spec), want) {
		t.Fatalf("requirements %q, want %q", requirementNames(spec), want)
	}
	first, second := spec.Requirements[0], spec.Requirements[1]
	if want := []string{"First scenario", "Second scenario"}; !slices.Equal(scenarioNames(first), want) {
		t.Fatalf("first scenarios %q, want %q", scenarioNames(first), want)
	}
	if want := []string{"Compact scenario"}; !slices.Equal(scenarioNames(second), want) {
		t.Fatalf("second scenarios %q, want %q", scenarioNames(second), want)
	}
	if got := string(spec.Bytes(first.Heading)); got != "### Requirement: First requirement\n" {
		t.Fatalf("first heading %q", got)
	}
	if got := string(spec.Bytes(first.Scenarios[0].Heading)); got != "#### Scenario: First scenario\n" {
		t.Fatalf("first scenario heading %q", got)
	}
	if first.Block.End != second.Heading.Start {
		t.Fatalf("first block ends at %d, second starts at %d", first.Block.End, second.Heading.Start)
	}
	if got := string(spec.Bytes(Span{Start: first.Text.End, End: first.Block.End})); got != "\n\n" {
		t.Fatalf("first trailing blank lines %q", got)
	}
	if !strings.HasSuffix(string(spec.Bytes(first.Text)), "- **THEN** both are recognized\n") {
		t.Fatalf("first text %q", spec.Bytes(first.Text))
	}
	if second.Block.End != spec.Sections[3].Heading.Start || second.Text.End != second.Block.End-1 {
		t.Fatalf("second block %v text %v", second.Block, second.Text)
	}
	lineStart := bytes.Index(source, []byte("### Requirement: First requirement"))
	if first.Line != lineAt(source, lineStart) {
		t.Fatalf("first line %d", first.Line)
	}
}

func TestParseMainSpecPreservesCRLFAndMissingFinalNewline(t *testing.T) {
	lf := readFixture(t)
	for _, tc := range []struct {
		name         string
		source       []byte
		ending       LineEnding
		finalNewline bool
	}{
		{"lf without final newline", bytes.TrimSuffix(lf, []byte("\n")), LineEndingLF, false},
		{"crlf", bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n")), LineEndingCRLF, true},
		{"crlf without final newline", bytes.TrimSuffix(bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n")), []byte("\r\n")), LineEndingCRLF, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := mustParse(t, tc.source)
			if spec.LineEnding != tc.ending || spec.FinalNewline != tc.finalNewline {
				t.Fatalf("line ending %q final newline %t", spec.LineEnding, spec.FinalNewline)
			}
			if !bytes.Equal(spec.Source(), tc.source) {
				t.Fatal("source changed")
			}
			if want := []string{"First requirement", "Second requirement"}; !slices.Equal(requirementNames(spec), want) {
				t.Fatalf("requirements %q", requirementNames(spec))
			}
			first := spec.Requirements[0]
			if got := string(spec.Bytes(first.Heading)); got != "### Requirement: First requirement"+string(tc.ending) {
				t.Fatalf("heading %q", got)
			}
			notes := spec.Sections[len(spec.Sections)-1]
			if notes.Body.End != len(tc.source) || !bytes.HasSuffix(bytes.TrimRight(spec.Bytes(notes.Body), "\r\n"), []byte("Unrelated trailing section.")) {
				t.Fatalf("notes body %q", spec.Bytes(notes.Body))
			}
		})
	}
}

func TestParseMainSpecLastRequirementWithoutFinalNewline(t *testing.T) {
	source := bytes.TrimSuffix(document(minimalSpec("### Requirement: Only", "Text.", "", "#### Scenario: One", "- step")...), []byte("\n"))
	spec := mustParse(t, source)
	only := spec.Requirements[0]
	if only.Text.End != len(source) || only.Block.End != len(source) {
		t.Fatalf("text %v block %v source %d", only.Text, only.Block, len(source))
	}
}

func TestParseMainSpecRequirementNames(t *testing.T) {
	spec := mustParse(t, document(minimalSpec(
		"### Requirement: Alpha \t",
		"#### Scenario:  First  ",
		"",
		"### Requirement:Beta",
		"#### Scenario: Second",
	)...))
	if want := []string{"Alpha", "Beta"}; !slices.Equal(requirementNames(spec), want) {
		t.Fatalf("requirements %q", requirementNames(spec))
	}
	if want := []string{"First"}; !slices.Equal(scenarioNames(spec.Requirements[0]), want) {
		t.Fatalf("scenarios %q", scenarioNames(spec.Requirements[0]))
	}
	beta, ok := spec.Requirement("Beta")
	if !ok || beta.Line != 12 {
		t.Fatalf("lookup Beta: %v %+v", ok, beta)
	}
	if _, ok := spec.Requirement("Gamma"); ok {
		t.Fatal("lookup Gamma succeeded")
	}
}

func TestParseMainSpecScenarioRecognition(t *testing.T) {
	spec := mustParse(t, document(minimalSpec(
		"### Requirement: Alpha",
		"#### Scenario: Real",
		"#### scenario: lower case is raw",
		"##### Scenario: deeper heading is raw",
		"#### Example",
		"```",
		"#### Scenario: fenced",
		"```",
		"- #### Scenario: list text",
	)...))
	if want := []string{"Real"}; !slices.Equal(scenarioNames(spec.Requirements[0]), want) {
		t.Fatalf("scenarios %q", scenarioNames(spec.Requirements[0]))
	}
}

func TestParseMainSpecFenceMarkers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"backtick fence hides headings", []string{"```", "### Requirement: Hidden", "```"}, []string{"Alpha"}},
		{"tilde fence hides headings", []string{"~~~ text", "## Notes", "~~~"}, []string{"Alpha"}},
		{"longer closer closes", []string{"```", "### Requirement: Hidden", "``````"}, []string{"Alpha"}},
		{"shorter marker stays inside", []string{"````", "```", "### Requirement: Hidden", "````"}, []string{"Alpha"}},
		{"other marker stays inside", []string{"~~~", "```", "### Requirement: Hidden", "~~~"}, []string{"Alpha"}},
		{"closer with info stays inside", []string{"```", "``` go", "### Requirement: Hidden", "```"}, []string{"Alpha"}},
		{"indented fence", []string{"   ```", "### Requirement: Hidden", "   ```"}, []string{"Alpha"}},
		{"backtick info with backtick is text", []string{"```a`b", "### Requirement: Beta", "#### Scenario: B"}, []string{"Alpha", "Beta"}},
		{"two markers are text", []string{"``", "### Requirement: Beta", "#### Scenario: B"}, []string{"Alpha", "Beta"}},
		{"four spaces are not a fence", []string{"    ```", "### Requirement: Beta", "#### Scenario: B"}, []string{"Alpha", "Beta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := minimalSpec("### Requirement: Alpha", "#### Scenario: A")
			spec := mustParse(t, document(append(lines, tc.lines...)...))
			if !slices.Equal(requirementNames(spec), tc.want) {
				t.Fatalf("requirements %q, want %q", requirementNames(spec), tc.want)
			}
		})
	}
}

func TestParseMainSpecRejectsUnsupportedSyntax(t *testing.T) {
	valid := minimalSpec("### Requirement: Alpha", "#### Scenario: A")
	withLine := func(index int, text string) []byte {
		lines := slices.Clone(valid)
		lines = slices.Insert(lines, index, text)
		return document(lines...)
	}
	for _, tc := range []struct {
		name   string
		source []byte
		code   Code
		line   int
	}{
		{"byte order mark", append([]byte{0xEF, 0xBB, 0xBF}, document(valid...)...), CodeEncoding, 1},
		{"NUL byte", withLine(5, "bad\x00byte"), CodeEncoding, 6},
		{"invalid UTF-8", withLine(5, "bad\xffbyte"), CodeEncoding, 6},
		{"mixed line endings", []byte("# x Specification\r\n\n## Purpose\n"), CodeLineEnding, 2},
		{"bare carriage return", withLine(5, "bad\rline"), CodeLineEnding, 6},
		{"unclosed fence", withLine(5, "```"), CodeUnclosedFence, 6},
		{"unclosed tilde fence", document(append(slices.Clone(valid), "~~~~", "~~~")...), CodeUnclosedFence, 11},
		{"indented heading", withLine(6, "  ## Notes"), CodeHeadingSyntax, 7},
		{"closing hashes", withLine(6, "## Notes ##"), CodeHeadingSyntax, 7},
		{"tab after hashes", withLine(6, "##\tNotes"), CodeHeadingSyntax, 7},
		{"empty heading", withLine(6, "##"), CodeHeadingSyntax, 7},
		{"setext heading", withLine(5, "==="), CodeHeadingSyntax, 6},
		{"setext dash heading", withLine(5, "---"), CodeHeadingSyntax, 6},
		{"empty document", nil, CodeTitle, 1},
		{"missing title", document(valid[2:]...), CodeTitle, 1},
		{"blank line before title", document(append([]string{""}, valid...)...), CodeTitle, 1},
		{"H2 first", document(append([]string{"## Purpose"}, valid...)...), CodeTitle, 1},
		{"repeated title", withLine(6, "# Again"), CodeTitle, 7},
		{"text before first section", withLine(1, "Intro."), CodeUnexpectedContent, 2},
		{"duplicate section", withLine(6, "## Purpose"), CodeDuplicateSection, 7},
		{"duplicate section case", withLine(6, "## PURPOSE"), CodeDuplicateSection, 7},
		{"ambiguous purpose case", document("# x Specification", "## purpose", "Text.", "## Requirements", "### Requirement: A", "#### Scenario: A"), CodeHeadingSyntax, 2},
		{"delta heading", withLine(6, "## ADDED Requirements"), CodeDeltaHeading, 7},
		{"delta heading case", document(append(slices.Clone(valid), "## Removed requirements")...), CodeDeltaHeading, 11},
		{"missing purpose", document("# x Specification", "## Requirements", "### Requirement: A", "#### Scenario: A"), CodeMissingSection, 0},
		{"missing requirements", document("# x Specification", "## Purpose", "Text."), CodeMissingSection, 0},
		{"empty purpose", document("# x Specification", "## Purpose", "", "  ", "## Requirements", "### Requirement: A", "#### Scenario: A"), CodeEmptyPurpose, 2},
		{"requirement in purpose", withLine(5, "### Requirement: Early"), CodeMisplacedHeading, 6},
		{"scenario in other section", document(append(slices.Clone(valid), "## Notes", "#### Scenario: Late")...), CodeMisplacedHeading, 12},
		{"text before first requirement", withLine(8, "Intro."), CodeUnexpectedContent, 9},
		{"scenario before first requirement", withLine(8, "#### Scenario: Early"), CodeUnexpectedContent, 9},
		{"other H3 in requirements", withLine(10, "### Notes"), CodeMisplacedHeading, 11},
		{"lower case requirement", withLine(10, "### requirement: Beta"), CodeMisplacedHeading, 11},
		{"empty requirement name", withLine(10, "### Requirement:  "), CodeEmptyName, 11},
		{"empty scenario name", withLine(10, "#### Scenario:"), CodeEmptyName, 11},
		{"duplicate requirement", document(append(slices.Clone(valid), "", "### Requirement:  Alpha ", "#### Scenario: B")...), CodeDuplicateRequirement, 12},
		{"missing scenario", document(append(slices.Clone(valid), "### Requirement: Beta", "Text only.")...), CodeMissingScenario, 11},
		{"fenced scenario only", document(append(slices.Clone(valid), "### Requirement: Beta", "```", "#### Scenario: B", "```")...), CodeMissingScenario, 11},
		{"empty requirements", document("# x Specification", "## Purpose", "Text.", "## Requirements", ""), CodeEmptyRequirements, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseMainSpec(fixturePath, tc.source)
			var diagnostic Diagnostic
			if !errors.As(err, &diagnostic) {
				t.Fatalf("error %v is not a diagnostic", err)
			}
			if diagnostic.Class != ClassUnsupported || diagnostic.Code != tc.code || diagnostic.Line != tc.line || diagnostic.Path != fixturePath {
				t.Fatalf("diagnostic %+v, want code %s line %d", diagnostic, tc.code, tc.line)
			}
		})
	}
}

func TestParseMainSpecCopiesSource(t *testing.T) {
	source := readFixture(t)
	spec := mustParse(t, source)
	source[0] = 'X'
	if spec.Source()[0] != '#' {
		t.Fatal("spec shares the caller's buffer")
	}
	returned := spec.Source()
	returned[0] = 'Y'
	if spec.Bytes(spec.TitleHeading)[0] != '#' {
		t.Fatal("Source exposes the internal buffer")
	}
	requirement, _ := spec.Requirement("First requirement")
	requirement.Scenarios[0].Name = "changed"
	if spec.Requirements[0].Scenarios[0].Name != "First scenario" {
		t.Fatal("Requirement exposes internal scenarios")
	}
}
