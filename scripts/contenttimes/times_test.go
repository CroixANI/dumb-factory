package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func sampleTree() map[string]string {
	return map[string]string{
		"go.mod":              "module sample\n",
		"pkg/a.go":            "package pkg\n",
		"pkg/testdata/one":    "same",
		"pkg/testdata/two":    "same",
		"pkg/testdata/number": "1111",
		"other/deep/file":     "other",
	}
}

func writeTree(t *testing.T, tree map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range tree {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func appliedTimes(t *testing.T, tree map[string]string) map[string]time.Time {
	t.Helper()
	root := writeTree(t, tree)
	var files []string
	for name := range tree {
		files = append(files, name)
	}
	if _, err := setTimes(root, files); err != nil {
		t.Fatal(err)
	}
	return readTimes(t, root)
}

func readTimes(t *testing.T, root string) map[string]time.Time {
	t.Helper()
	times := make(map[string]time.Time)
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		times[filepath.ToSlash(name)] = info.ModTime()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return times
}

func changedPaths(before, after map[string]time.Time) []string {
	var changed []string
	for name, modified := range after {
		if !before[name].Equal(modified) {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

func TestEqualTreesGetEqualTimes(t *testing.T) {
	first, second := appliedTimes(t, sampleTree()), appliedTimes(t, sampleTree())
	if len(first) != 11 {
		t.Fatalf("tree has %d paths: %v", len(first), first)
	}
	if changed := changedPaths(first, second); len(changed) != 0 {
		t.Errorf("equal trees differ at %q", changed)
	}
	if !first["pkg/testdata/one"].Equal(first["pkg/testdata/two"]) {
		t.Error("equal files have different times")
	}
	newest := time.Now().Add(-24 * time.Hour)
	for name, modified := range first {
		if modified.Year() < 2000 || modified.After(newest) {
			t.Errorf("%s has time %s, want a time between 2000 and yesterday", name, modified)
		}
	}
}

func TestChangedContentChangesTimes(t *testing.T) {
	before := appliedTimes(t, sampleTree())
	for _, tc := range []struct {
		name string
		edit func(map[string]string)
		want []string
	}{
		{"same size", func(tree map[string]string) { tree["pkg/testdata/number"] = "1112" },
			[]string{".", "pkg", "pkg/testdata", "pkg/testdata/number"}},
		{"added file", func(tree map[string]string) { tree["other/new"] = "new" },
			[]string{".", "other", "other/new"}},
		{"removed file", func(tree map[string]string) { delete(tree, "pkg/testdata/two") },
			[]string{".", "pkg", "pkg/testdata"}},
		{"swapped names", func(tree map[string]string) {
			tree["pkg/testdata/one"], tree["pkg/testdata/number"] = tree["pkg/testdata/number"], tree["pkg/testdata/one"]
		}, []string{".", "pkg", "pkg/testdata", "pkg/testdata/number", "pkg/testdata/one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := sampleTree()
			tc.edit(tree)
			if got := changedPaths(before, appliedTimes(t, tree)); !slices.Equal(got, tc.want) {
				t.Errorf("changed times at %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSymlinkTargetChangesOnlyParentDirectories(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(outside, old, old); err != nil {
		t.Fatal(err)
	}
	var roots []time.Time
	for _, target := range []string{outside, "missing"} {
		root := writeTree(t, sampleTree())
		if err := os.Symlink(target, filepath.Join(root, "link")); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
		if _, err := setTimes(root, []string{"go.mod", "link"}); err != nil {
			t.Fatal(err)
		}
		roots = append(roots, readTimes(t, root)["."])
	}
	if roots[0].Equal(roots[1]) {
		t.Error("a changed symlink target kept the time of its directory")
	}
	if info, err := os.Stat(outside); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("the symlink target changed: %v, %v", info, err)
	}
}

func TestSetTimesRejectsUnusableLists(t *testing.T) {
	root := writeTree(t, sampleTree())
	for _, tc := range []struct {
		files []string
		want  string
	}{
		{nil, "no tracked files"},
		{[]string{"go.mod", "absent"}, "absent"},
		{[]string{"pkg"}, "neither a regular file nor a symlink"},
	} {
		if _, err := setTimes(root, tc.files); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("setTimes(%q) = %v, want an error with %q", tc.files, err, tc.want)
		}
	}
}

func TestTrackedFiles(t *testing.T) {
	root := t.TempDir()
	if _, err := trackedFiles(root); err == nil {
		t.Error("a directory without a Git repository was accepted")
	}
	root = writeTree(t, map[string]string{"dir/é name": "x", "plain": "y", "untracked": "z"})
	for _, args := range [][]string{{"init", "-q"}, {"add", "plain", "dir"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
	}
	got, err := trackedFiles(root)
	if want := []string{"dir/é name", "plain"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("trackedFiles = %q, %v, want %q", got, err, want)
	}
}
