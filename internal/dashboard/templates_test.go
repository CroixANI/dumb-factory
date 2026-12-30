package dashboard

import (
	"io/fs"
	"testing"

	"dumb-factory/internal/panel"
)

func TestPageTemplateParsesEveryEmbeddedFile(t *testing.T) {
	parsed := pageTemplate()
	if pageTemplate() != parsed {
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
