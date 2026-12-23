package runner

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"text/template"
)

//go:embed schemas/*.json schemas/*.tmpl
var schemaFiles embed.FS

var (
	coderJSONSchema        = mustSchema("coder.json")
	coderStrictJSONSchema  = mustSchema("coder-strict.json")
	editSchema             = mustSchema("edit.json")
	turnEditSchema         = turnSchema()
	reviewJSONSchema       = mustSchema("reviewer.json")
	coderSubmissionSchema  = mustSchema("submit-result.json")
	reviewSubmissionSchema = mustSchema("submit-review.json")
)

func mustSchema(name string) string {
	raw, err := schemaFiles.ReadFile("schemas/" + name)
	if err != nil {
		panic(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		panic(fmt.Errorf("invalid schema %s: %w", name, err))
	}
	return compact.String()
}

func turnSchema() string {
	t := template.Must(template.ParseFS(schemaFiles, "schemas/turn-result.json.tmpl"))
	var buf bytes.Buffer
	if err := t.Execute(&buf, editSchema); err != nil {
		panic(err)
	}
	return buf.String()
}
