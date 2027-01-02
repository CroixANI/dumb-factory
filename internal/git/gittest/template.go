package gittest

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type Origin struct {
	Repo, URL string
}

type template struct {
	once    sync.Once
	dir     string
	value   any
	origins []Origin
	ready   bool
}

var (
	templateMu   sync.Mutex
	templateRoot string
	templates    = map[string]*template{}
)

func UseTemplates(root string) {
	templateMu.Lock()
	defer templateMu.Unlock()
	templateRoot = root
}

func FromTemplate[V any](t *testing.T, name string, build func(t *testing.T, root string) (V, []Origin)) (string, V) {
	t.Helper()
	key := name
	if format := os.Getenv("GIT_DEFAULT_REF_FORMAT"); format != "" {
		key += "@" + format
	}
	templateMu.Lock()
	base := templateRoot
	tmpl := templates[key]
	if tmpl == nil && base != "" {
		tmpl = &template{}
		templates[key] = tmpl
	}
	templateMu.Unlock()
	if base == "" {
		root := t.TempDir()
		value, _ := build(t, root)
		return root, value
	}
	tmpl.once.Do(func() {
		dir, err := os.MkdirTemp(base, name+"-")
		if err != nil {
			t.Fatal(err)
		}
		tmpl.value, tmpl.origins = build(t, dir)
		tmpl.dir, tmpl.ready = dir, true
	})
	if !tmpl.ready {
		t.Fatalf("repository template %s is unavailable", name)
	}
	root := t.TempDir()
	if err := copyTree(tmpl.dir, root); err != nil {
		t.Fatal(err)
	}
	for _, o := range tmpl.origins {
		setOriginURL(t, filepath.Join(root, o.Repo), filepath.Join(root, o.URL))
	}
	value, ok := tmpl.value.(V)
	if !ok {
		t.Fatalf("repository template %s holds %T", name, tmpl.value)
	}
	return root, value
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, 0o750)
		case entry.Type().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(target, data, info.Mode().Perm()|0o200)
		default:
			return fmt.Errorf("unexpected file type in repository template: %s", path)
		}
	})
}

func setOriginURL(t *testing.T, gitDir, url string) {
	t.Helper()
	config := filepath.Join(gitDir, "config")
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	section, replaced := "", 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			section = trimmed
			continue
		}
		key, _, ok := strings.Cut(trimmed, "=")
		if section == `[remote "origin"]` && ok && strings.TrimSpace(key) == "url" {
			lines[i] = "\turl = " + quoteConfigValue(url)
			replaced++
		}
	}
	if replaced != 1 {
		t.Fatalf("%s has %d origin URLs, want 1", config, replaced)
	}
	if err := os.WriteFile(config, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func quoteConfigValue(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}
