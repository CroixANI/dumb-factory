package git

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/hostcmd"
)

func TestResolveWorkFolderWindowsRootedAndDriveRelativePaths(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	volume := filepath.VolumeName(base)
	if len(volume) != 2 || !strings.HasSuffix(volume, ":") {
		t.Skipf("the temporary directory %s is not on a drive letter", base)
	}
	rooted := base[len(volume):]
	project := filepath.Join(base, "project")
	initRepository(t, project, "https://github.com/example/project")
	mkdirs(t, filepath.Join(project, "sub"))
	want := WorkFolder{Path: project, Exists: true, Repo: "example/project"}
	roots := []string{factoryRoot}

	chdir(t, filepath.Join(project, "sub"))
	for _, dir := range []string{
		rawPath(rooted, "project"),
		rawPath(rooted, "project", "sub", ".."),
		volume + "..",
		volume + rawPath("..", "sub", ".."),
	} {
		got, err := resolveWorkFolder(context.Background(), dir, roots, hostcmd.Git)
		if err != nil || got != want {
			t.Errorf("resolveWorkFolder(%q) = %+v, %v; want %+v", dir, got, err, want)
		}
	}

	symlinkOrSkip(t, project, filepath.Join(base, "link"))
	symlinkOrSkip(t, rawPath(rooted, "project", "sub"), filepath.Join(base, "rooted-link"))
	chdir(t, base)
	for _, dir := range []string{
		rawPath(rooted, "link", "sub", ".."),
		volume + rawPath("link", "sub", ".."),
		volume + rawPath("rooted-link", ".."),
		rawPath(rooted, "rooted-link", ".."),
	} {
		got, err := resolveWorkFolder(context.Background(), dir, roots, hostcmd.Git)
		if err != nil || got != want {
			t.Errorf("resolveWorkFolder(%q) = %+v, %v; want %+v", dir, got, err, want)
		}
	}
}
