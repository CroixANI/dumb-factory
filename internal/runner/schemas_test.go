package runner

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/jsonwire"
)

type schemaNode struct {
	Type                 json.RawMessage
	AdditionalProperties *bool
	Properties           map[string]*schemaNode
	Items                *schemaNode
	Enum                 []string
	Required             []string
}

func readSchema(t *testing.T, raw string) *schemaNode {
	t.Helper()
	if !jsonwire.UniqueKeys(json.NewDecoder(strings.NewReader(raw)), false) {
		t.Fatal("invalid schema or duplicate key")
	}
	var root schemaNode
	if err := json.Unmarshal([]byte(raw), &root); err != nil {
		t.Fatal(err)
	}
	if string(root.Type) != `"object"` || len(root.Properties) == 0 {
		t.Fatal("expected object schema with properties")
	}
	return &root
}

func TestCoderSchemaVariants(t *testing.T) {
	coder := readSchema(t, coderJSONSchema)
	strict := readSchema(t, coderStrictJSONSchema)
	edit := readSchema(t, editSchema)
	submit := readSchema(t, coderSubmissionSchema)
	if coder.AdditionalProperties != nil || !slices.Equal(coder.Required, []string{"status", "prUrl", "summary"}) {
		t.Fatal("unexpected default coder restrictions")
	}
	if submit.AdditionalProperties == nil || *submit.AdditionalProperties {
		t.Fatal("submit_result must reject extra properties")
	}
	submit.AdditionalProperties = nil
	if !reflect.DeepEqual(submit, coder) {
		t.Error("submit_result must otherwise match the default coder schema")
	}
	if !reflect.DeepEqual(strict.Properties, coder.Properties) {
		t.Error("strict and default coder properties differ")
	}
	files := edit.Properties["files"]
	if files == nil || string(files.Type) != `"array"` || files.Items == nil || string(files.Items.Type) != `"string"` || !slices.Contains(edit.Required, "files") {
		t.Fatal("edit schema must require a list of file names")
	}
	delete(edit.Properties, "files")
	edit.Required = slices.DeleteFunc(edit.Required, func(key string) bool { return key == "files" })
	if !reflect.DeepEqual(edit, strict) {
		t.Error("edit schema must otherwise match the strict coder schema")
	}
}

func TestReviewSchemaVariants(t *testing.T) {
	reviewer := readSchema(t, reviewJSONSchema)
	submit := readSchema(t, reviewSubmissionSchema)
	comments := submit.Properties["comments"]
	if comments == nil || comments.Items == nil {
		t.Fatal("missing review comments")
	}
	severity := comments.Items.Properties["severity"]
	if severity == nil || string(severity.Type) != `"string"` || !slices.Equal(severity.Enum, []string{"critical", "major", "minor", "suggestion"}) {
		t.Fatal("unexpected submit_review severity contract")
	}
	severity.Enum = nil
	if !reflect.DeepEqual(submit, reviewer) {
		t.Error("submit_review must otherwise match the reviewer schema")
	}
}
