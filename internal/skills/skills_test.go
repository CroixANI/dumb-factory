package skills

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func writeFile(t *testing.T, root, path, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
}

func chdir(t *testing.T, dir string) {
	t.Helper()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Error(err)
		}
	})
}

func tree(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(rel)+" "+info.Mode().String()+" "+info.ModTime().String())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func bundledContent(t *testing.T, name Name) string {
	t.Helper()
	data, err := bundled.ReadFile(string(name) + ".md")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBundledSkillsMatchNames(t *testing.T) {
	entries, err := fs.ReadDir(bundled, ".")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		files = append(files, entry.Name())
	}
	var want []string
	for _, name := range Names() {
		want = append(want, string(name)+".md")
	}
	slices.Sort(files)
	slices.Sort(want)
	if !slices.Equal(files, want) {
		t.Fatalf("bundled files = %v, want %v", files, want)
	}
	for _, name := range Names() {
		content := bundledContent(t, name)
		if !strings.HasPrefix(content, "# ") || !strings.HasSuffix(content, "\n") {
			t.Errorf("%s: want a Markdown heading and a final newline", name)
		}
	}
}

func TestBundledSkillsStayGeneric(t *testing.T) {
	for _, name := range Names() {
		content := bundledContent(t, name)
		for _, specific := range []string{"dumb-factory", "golangci-lint", "go test", "gofmt", "\"status\"", "prUrl"} {
			if strings.Contains(content, specific) {
				t.Errorf("%s mentions %q", name, specific)
			}
		}
		if name != ArchiveMilestone && strings.Contains(strings.ToLower(content), "openspec") {
			t.Errorf("%s mentions OpenSpec", name)
		}
	}
}

func TestResolveEmbeddedLeavesRepositoryUnchanged(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "README.md", "readme\n")
	before := tree(t, root)
	for launch := 0; launch < 2; launch++ {
		for _, name := range Names() {
			skill, err := Resolve(discard(), root, name, "")
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if skill.Origin != Embedded || skill.Path != "" || skill.Content != bundledContent(t, name) {
				t.Fatalf("%s: got origin %q path %q", name, skill.Origin, skill.Path)
			}
		}
	}
	if after := tree(t, root); !slices.Equal(before, after) {
		t.Fatalf("repository changed:\nbefore %v\nafter  %v", before, after)
	}
}

func TestResolvePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		files      []string
		explicit   string
		wantOrigin Origin
		wantPath   string
	}{
		{"explicit wins", []string{"custom/review.md", OverridePath(ReviewPR), LegacyPath(ReviewPR)}, "custom/review.md", Explicit, "custom/review.md"},
		{"explicit legacy default", []string{OverridePath(ReviewPR), LegacyPath(ReviewPR)}, LegacyPath(ReviewPR), Explicit, LegacyPath(ReviewPR)},
		{"explicit trimmed", []string{"custom/review.md"}, "  custom/review.md\n", Explicit, "custom/review.md"},
		{"override before legacy", []string{OverridePath(ReviewPR), LegacyPath(ReviewPR)}, "", Override, OverridePath(ReviewPR)},
		{"override alone", []string{OverridePath(ReviewPR)}, "", Override, OverridePath(ReviewPR)},
		{"legacy fallback", []string{LegacyPath(ReviewPR)}, "", Legacy, LegacyPath(ReviewPR)},
		{"blank explicit is omitted", []string{LegacyPath(ReviewPR)}, "   ", Legacy, LegacyPath(ReviewPR)},
		{"other skills ignored", []string{OverridePath(FixReview), LegacyPath(ImplementIssue)}, "", Embedded, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, path := range tc.files {
				writeFile(t, root, path, "content of "+path+"\n")
			}
			var logs bytes.Buffer
			skill, err := Resolve(slog.New(slog.NewTextHandler(&logs, nil)), root, ReviewPR, tc.explicit)
			if err != nil {
				t.Fatal(err)
			}
			if skill.Name != ReviewPR || skill.Origin != tc.wantOrigin || skill.Path != tc.wantPath {
				t.Fatalf("got %q %q %q, want %q %q", skill.Name, skill.Origin, skill.Path, tc.wantOrigin, tc.wantPath)
			}
			wantContent := bundledContent(t, ReviewPR)
			if tc.wantPath != "" {
				wantContent = "content of " + tc.wantPath + "\n"
			}
			if skill.Content != wantContent {
				t.Fatalf("content = %q, want %q", skill.Content, wantContent)
			}
			line := logs.String()
			for _, want := range []string{"skill resolved", "skill=review-pr", "source=" + string(tc.wantOrigin)} {
				if !strings.Contains(line, want) {
					t.Errorf("log %q lacks %q", line, want)
				}
			}
			if tc.wantPath != "" && !strings.Contains(line, "path="+tc.wantPath) {
				t.Errorf("log %q lacks the path", line)
			}
			if strings.Contains(line, "content of") || strings.Contains(line, "# Review") {
				t.Errorf("log %q contains the skill", line)
			}
		})
	}
}

func TestResolveSymlinksInsideRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	writeFile(t, root, "shared/review.md", "shared\n")
	symlink(t, filepath.Join(root, "shared", "review.md"), filepath.Join(root, filepath.FromSlash(OverridePath(ReviewPR))))
	link := filepath.Join(base, "link")
	symlink(t, root, link)
	skill, err := Resolve(discard(), link, ReviewPR, "")
	if err != nil {
		t.Fatal(err)
	}
	if skill.Origin != Override || skill.Content != "shared\n" {
		t.Fatalf("got %q %q", skill.Origin, skill.Content)
	}
}

func TestResolveRelativeRootWithAbsoluteSymlinkInsideRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	writeFile(t, root, "shared/review.md", "shared\n")
	symlink(t, filepath.Join(root, "shared", "review.md"), filepath.Join(root, filepath.FromSlash(OverridePath(ReviewPR))))
	symlink(t, filepath.Join(root, "shared", "review.md"), filepath.Join(root, "custom", "review.md"))
	chdir(t, root)
	for _, tc := range []struct {
		root       string
		explicit   string
		wantOrigin Origin
	}{
		{".", "", Override},
		{".", "custom/review.md", Explicit},
		{filepath.Join("..", "repo"), "", Override},
	} {
		skill, err := Resolve(discard(), tc.root, ReviewPR, tc.explicit)
		if err != nil {
			t.Fatalf("root %q explicit %q: %v", tc.root, tc.explicit, err)
		}
		if skill.Origin != tc.wantOrigin || skill.Content != "shared\n" {
			t.Fatalf("root %q explicit %q: got %q %q", tc.root, tc.explicit, skill.Origin, skill.Content)
		}
	}
}

func TestResolveRejectsEmptyRoot(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, OverridePath(ReviewPR), "override\n")
	chdir(t, root)
	if _, err := Resolve(discard(), "", ReviewPR, ""); !errors.Is(err, ErrNoRoot) {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveBrokenOverrides(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit string
		absolute bool
		setup    func(t *testing.T, root, outside string)
		want     error
		path     string
	}{
		{
			name:     "missing explicit file",
			explicit: "custom/missing.md",
			setup:    func(*testing.T, string, string) {},
			want:     fs.ErrNotExist,
			path:     "custom/missing.md",
		},
		{
			name:     "missing explicit file with legacy present",
			explicit: "custom/missing.md",
			setup: func(t *testing.T, root, _ string) {
				writeFile(t, root, LegacyPath(ReviewPR), "legacy\n")
			},
			want: fs.ErrNotExist,
			path: "custom/missing.md",
		},
		{
			name:     "explicit parent escape",
			explicit: "../outside.md",
			setup:    func(*testing.T, string, string) {},
			want:     ErrEscapesRoot,
			path:     "../outside.md",
		},
		{
			name:     "explicit nested escape",
			explicit: "custom/../../outside.md",
			setup:    func(*testing.T, string, string) {},
			want:     ErrEscapesRoot,
			path:     "custom/../../outside.md",
		},
		{
			name:     "explicit absolute path",
			absolute: true,
			setup:    func(*testing.T, string, string) {},
			want:     ErrEscapesRoot,
		},
		{
			name:     "explicit empty file",
			explicit: "custom/empty.md",
			setup: func(t *testing.T, root, _ string) {
				writeFile(t, root, "custom/empty.md", "")
			},
			want: ErrEmpty,
			path: "custom/empty.md",
		},
		{
			name:     "explicit directory",
			explicit: "custom",
			setup: func(t *testing.T, root, _ string) {
				writeFile(t, root, "custom/review.md", "review\n")
			},
			want: ErrNotRegular,
			path: "custom",
		},
		{
			name: "empty override",
			setup: func(t *testing.T, root, _ string) {
				writeFile(t, root, OverridePath(ReviewPR), "")
				writeFile(t, root, LegacyPath(ReviewPR), "legacy\n")
			},
			want: ErrEmpty,
			path: OverridePath(ReviewPR),
		},
		{
			name: "blank override",
			setup: func(t *testing.T, root, _ string) {
				writeFile(t, root, OverridePath(ReviewPR), " \n\t\r\n")
			},
			want: ErrEmpty,
			path: OverridePath(ReviewPR),
		},
		{
			name: "empty legacy skill",
			setup: func(t *testing.T, root, _ string) {
				writeFile(t, root, LegacyPath(ReviewPR), "")
			},
			want: ErrEmpty,
			path: LegacyPath(ReviewPR),
		},
		{
			name: "override directory",
			setup: func(t *testing.T, root, _ string) {
				writeFile(t, root, OverridePath(ReviewPR)+"/inner.md", "inner\n")
			},
			want: ErrNotRegular,
			path: OverridePath(ReviewPR),
		},
		{
			name: "override symlink outside root",
			setup: func(t *testing.T, root, outside string) {
				symlink(t, outside, filepath.Join(root, filepath.FromSlash(OverridePath(ReviewPR))))
			},
			want: ErrEscapesRoot,
			path: OverridePath(ReviewPR),
		},
		{
			name: "legacy directory symlink outside root",
			setup: func(t *testing.T, root, outside string) {
				dir := filepath.Join(filepath.Dir(outside), "skills", "review-pr")
				writeFile(t, dir, "SKILL.md", "outside\n")
				symlink(t, filepath.Dir(filepath.Dir(dir)), filepath.Join(root, ".agents"))
			},
			want: ErrEscapesRoot,
			path: LegacyPath(ReviewPR),
		},
		{
			name:     "explicit symlink outside root",
			explicit: "custom/review.md",
			setup: func(t *testing.T, root, outside string) {
				symlink(t, outside, filepath.Join(root, "custom", "review.md"))
			},
			want: ErrEscapesRoot,
			path: "custom/review.md",
		},
		{
			name: "dangling override symlink",
			setup: func(t *testing.T, root, _ string) {
				writeFile(t, root, LegacyPath(ReviewPR), "legacy\n")
				symlink(t, filepath.Join(root, "missing.md"), filepath.Join(root, filepath.FromSlash(OverridePath(ReviewPR))))
			},
			want: fs.ErrNotExist,
			path: OverridePath(ReviewPR),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "repo")
			if err := os.Mkdir(root, 0o755); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(base, "outside.md")
			writeFile(t, base, "outside.md", "outside\n")
			tc.setup(t, root, outside)
			explicit, path := tc.explicit, tc.path
			if tc.absolute {
				explicit, path = outside, outside
			}
			var logs bytes.Buffer
			skill, err := Resolve(slog.New(slog.NewTextHandler(&logs, nil)), root, ReviewPR, explicit)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v (skill %q %q)", err, tc.want, skill.Origin, skill.Path)
			}
			if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "review-pr") {
				t.Fatalf("diagnostic %q does not identify %s", err, path)
			}
			if skill != (Skill{}) || logs.Len() != 0 {
				t.Fatalf("got skill %+v and log %q", skill, logs.String())
			}
		})
	}
}

func TestResolveUnreadableOverride(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes do not deny reads on Windows")
	}
	root := t.TempDir()
	writeFile(t, root, OverridePath(ReviewPR), "override\n")
	full := filepath.Join(root, filepath.FromSlash(OverridePath(ReviewPR)))
	if err := os.Chmod(full, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(full, 0o644) })
	if _, err := os.ReadFile(full); err == nil {
		t.Skip("the current user can read files without permission")
	}
	_, err := Resolve(discard(), root, ReviewPR, "")
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), OverridePath(ReviewPR)) {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveFileInPlaceOfDirectoryIsAbsent(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".dumb-factory", "not a directory\n")
	writeFile(t, root, LegacyPath(ReviewPR), "legacy\n")
	skill, err := Resolve(discard(), root, ReviewPR, "")
	if err != nil {
		t.Fatal(err)
	}
	if skill.Origin != Legacy {
		t.Fatalf("origin = %q", skill.Origin)
	}
}

func TestResolveRejectsUnknownSkill(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, OverridePath("deploy"), "deploy\n")
	for _, name := range []Name{"deploy", "", "../review-pr", "review-pr/../fix-review"} {
		if _, err := Resolve(discard(), root, name, ""); !errors.Is(err, ErrUnknown) {
			t.Errorf("%q: err = %v", name, err)
		}
	}
}

func TestResolveMissingRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	_, err := Resolve(discard(), root, ReviewPR, "")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveNilLoggerUsesDefault(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	if _, err := Resolve(nil, t.TempDir(), FixReview, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "source=embedded") {
		t.Fatalf("log = %q", logs.String())
	}
}
