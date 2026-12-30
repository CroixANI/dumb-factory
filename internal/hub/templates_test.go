package hub

import (
	"io/fs"
	"testing"

	"dumb-factory/internal/panel"
)

func TestPageTemplatesParseEveryEmbeddedFile(t *testing.T) {
	parsed := pageTemplates()
	if pageTemplates() != parsed {
		t.Fatal("the templates were parsed more than once")
	}
	for _, files := range []fs.FS{panel.Files, pageFiles} {
		entries, err := fs.ReadDir(files, ".")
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
}
