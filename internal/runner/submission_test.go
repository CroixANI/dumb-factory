package runner

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const approval = `{"verdict":"approve","summary":"ok","comments":[]}`
const finding = `{"verdict":"request_changes","summary":"fix","comments":[{"file":"main.go","line":2,"severity":"major","comment":"handle error"}]}`
const coded = `{"status":"success","prUrl":null,"summary":"done"}`

func submissionTool(t *testing.T, role string) SubmissionTool {
	t.Helper()
	tool, err := SubmissionToolForRole(role)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func TestSubmissionContracts(t *testing.T) {
	coder := submissionTool(t, "coder")
	reviewer := submissionTool(t, "reviewer")
	if coder.Name() != "submit_result" || reviewer.Name() != "submit_review" {
		t.Fatal("unexpected submission tool names")
	}
	if _, err := SubmissionToolForRole("archive"); err == nil {
		t.Fatal("unexpected archive tool")
	}
	type schema struct {
		Properties           map[string]*schema
		Items                *schema
		AdditionalProperties *bool
		Required             []string
		Enum                 []string
		Type                 json.RawMessage
	}
	read := func(tool SubmissionTool) schema {
		t.Helper()
		var s schema
		if err := json.Unmarshal(tool.InputSchema(), &s); err != nil {
			t.Fatal(err)
		}
		if s.AdditionalProperties == nil || *s.AdditionalProperties {
			t.Fatal("tool schema must be closed")
		}
		return s
	}
	c := read(coder)
	if !reflect.DeepEqual(c.Required, []string{"status", "prUrl", "summary"}) {
		t.Fatal(c.Required)
	}
	for _, name := range []string{"prUrl", "branch", "prTitle", "prBody"} {
		var types []string
		if err := json.Unmarshal(c.Properties[name].Type, &types); err != nil || !reflect.DeepEqual(types, []string{"string", "null"}) {
			t.Errorf("%s must be nullable", name)
		}
	}
	comment := read(reviewer).Properties["comments"].Items
	severities := []string{"critical", "major", "minor", "suggestion"}
	if comment.AdditionalProperties == nil || *comment.AdditionalProperties || !reflect.DeepEqual(comment.Properties["severity"].Enum, severities) {
		t.Fatal("invalid review comment schema")
	}
	for _, severity := range severities {
		got, err := reviewer.Parse(reviewer.Name(), []byte(strings.Replace(finding, "major", severity, 1)))
		if err != nil || got.Coder != nil || len(got.Review.Comments) != 1 || got.Review.Comments[0].Severity != severity {
			t.Fatalf("severity %s: %+v, %v", severity, got, err)
		}
	}
	for _, severity := range []string{" Nit ", "nit", "Suggestion"} {
		got, err := reviewer.Parse(reviewer.Name(), []byte(strings.Replace(finding, "major", severity, 1)))
		if err != nil || got.Review.Comments[0].Severity != SeveritySuggestion {
			t.Fatalf("severity %s: %+v, %v", severity, got, err)
		}
	}
}

func TestNullableCoderSubmission(t *testing.T) {
	tool := submissionTool(t, "coder")
	for _, raw := range []string{coded, `{"status":"failed","summary":"failed","prUrl":null,"branch":null,"prTitle":null,"prBody":null}`} {
		got, err := tool.Parse(tool.Name(), []byte(raw))
		if err != nil || got.Review != nil || got.Coder == nil || got.Coder.PRUrl != nil || got.Coder.Branch != nil || got.Coder.PRTitle != nil || got.Coder.PRBody != nil {
			t.Fatalf("unexpected result %+v, %v", got, err)
		}
	}
	raw := `{"status":"success","prUrl":"url","branch":"branch","prTitle":"title","prBody":"body","summary":"done"}`
	got, err := tool.Parse(tool.Name(), []byte(raw))
	if err != nil || *got.Coder.PRUrl != "url" || *got.Coder.Branch != "branch" || *got.Coder.PRTitle != "title" || *got.Coder.PRBody != "body" {
		t.Fatalf("unexpected result %+v, %v", got, err)
	}
}

func TestInvalidSubmissions(t *testing.T) {
	for _, tc := range []struct {
		role, tool, raw string
	}{
		{"coder", "submit_review", approval},
		{"reviewer", "submit_result", coded},
		{"coder", "submit_result", approval},
		{"reviewer", "submit_review", coded},
		{"coder", "submit_result", coded + coded},
		{"coder", "submit_result", coded[:len(coded)-1]},
		{"coder", "submit_result", strings.Replace(coded, "done", "\xff", 1)},
		{"coder", "submit_result", `null`},
		{"coder", "submit_result", `[]`},
		{"coder", "submit_result", strings.Replace(coded, `"prUrl":null,`, "", 1)},
		{"coder", "submit_result", strings.Replace(coded, "success", "unknown", 1)},
		{"coder", "submit_result", strings.Replace(coded, "null", "42", 1)},
		{"coder", "submit_result", strings.Replace(coded, "done", "  ", 1)},
		{"coder", "submit_result", strings.Replace(coded, "null", `null,"attempt":"x"`, 1)},
		{"coder", "submit_result", strings.Replace(coded, "null", `null,"pr\u0055rl":null`, 1)},
		{"reviewer", "submit_review", strings.Replace(finding, "major", "high", 1)},
		{"reviewer", "submit_review", strings.Replace(finding, "request_changes", "approve", 1)},
		{"reviewer", "submit_review", strings.Replace(finding, `"line":2`, `"line":2,"line":3`, 1)},
		{"reviewer", "submit_review", strings.Replace(finding, `"line":2`, `"line":2,"session":"test"`, 1)},
		{"reviewer", "submit_review", strings.Replace(finding, `"line":2,`, "", 1)},
		{"reviewer", "submit_review", strings.Replace(approval, "[]", "null", 1)},
		{"reviewer", "submit_review", `{"structured_output":` + approval + `}`},
	} {
		got, err := submissionTool(t, tc.role).Parse(tc.tool, []byte(tc.raw))
		if err == nil || got != (Submission{}) {
			t.Errorf("%s accepted %s %q", tc.role, tc.tool, tc.raw)
		}
	}
}

func TestSubmissionHeadlessCompatibility(t *testing.T) {
	raw := strings.Replace(finding, "major", "high", 1)
	got, err := ParseReviewOutput([]byte(`{"structured_output":` + raw + `}`))
	if err != nil || got.Comments[0].Severity != "high" {
		t.Fatalf("legacy review: %+v, %v", got, err)
	}
	c, err := ParseCoderOutput([]byte(`{"structured_output":` + coded + `}`))
	if err != nil || c.Status != "success" {
		t.Fatalf("legacy coder: %+v, %v", c, err)
	}
}
