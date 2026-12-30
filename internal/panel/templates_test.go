package panel

import (
	"io/fs"
	"testing"
)

func TestTemplatesParseEveryEmbeddedFile(t *testing.T) {
	parsed := templates()
	if templates() != parsed {
		t.Fatal("the templates were parsed more than once")
	}
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no embedded template files")
	}
	for _, entry := range entries {
		if parsed.Lookup(entry.Name()) == nil {
			t.Errorf("template %q is missing", entry.Name())
		}
	}
}
