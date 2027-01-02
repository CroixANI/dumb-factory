package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/hostcmd"
)

func workFolderSandbox(t *testing.T) (base, factoryRoot string) {
	t.Helper()
	gittest.Isolate(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", base)
	return base, filepath.Join(base, "cache", appDirName)
}

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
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

func initRepository(t *testing.T, dir string, remotes ...string) {
	t.Helper()
	mkdirs(t, dir)
	gittest.Git(t, dir, false, "init", "-q", "-b", "main")
	for i, remote := range remotes {
		if i == 0 {
			gittest.Git(t, dir, false, "remote", "add", "origin", remote)
			continue
		}
		gittest.Git(t, dir, false, "remote", "set-url", "--add", "origin", remote)
	}
}

func rawPath(parts ...string) string {
	return strings.Join(parts, string(filepath.Separator))
}

func noGit(t *testing.T) Runner {
	return func(context.Context, string, ...string) (string, error) {
		t.Helper()
		t.Fatal("git must not run for this folder")
		return "", nil
	}
}

func TestResolveWorkFolderRepositories(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	plain := filepath.Join(base, "plain")
	noRemote := filepath.Join(base, "no-remote")
	other := filepath.Join(base, "other-host")
	mixed := filepath.Join(base, "mixed")
	main := filepath.Join(base, "project")
	linked := filepath.Join(base, "tasks", "issue-1")
	mkdirs(t, plain)
	initRepository(t, noRemote)
	initRepository(t, other, "https://gitlab.com/example/project.git")
	initRepository(t, mixed, "https://github.com/example/project.git", "https://github.com/example/fork.git")
	initRepository(t, main, "git@github.com:Example/Project.git")
	gittest.WriteFile(t, main, "src/README.md", "hello\n")
	gittest.CommitAll(t, main, "initial")
	gittest.Git(t, main, false, "worktree", "add", "-q", "--detach", linked)

	cases := map[string]string{
		plain:                        "",
		noRemote:                     "",
		other:                        "",
		mixed:                        "",
		main:                         "Example/Project",
		filepath.Join(main, "src"):   "Example/Project",
		linked:                       "Example/Project",
		filepath.Join(linked, "src"): "Example/Project",
	}
	for dir, want := range cases {
		got, err := resolveWorkFolder(context.Background(), dir, []string{factoryRoot}, hostcmd.Git)
		if err != nil {
			t.Fatalf("resolveWorkFolder(%s): %v", dir, err)
		}
		if got != (WorkFolder{Path: filepath.Clean(dir), Exists: true, Repo: want}) {
			t.Errorf("resolveWorkFolder(%s) = %+v, want repository %q", dir, got, want)
		}
	}
}

func TestResolveWorkFolderRelativeAndLinkedPaths(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	project := filepath.Join(base, "project")
	initRepository(t, project, "https://github.com/example/project")
	mkdirs(t, filepath.Join(project, "sub"))
	link := filepath.Join(base, "link")
	symlinkOrSkip(t, project, link)
	subLink := filepath.Join(base, "sub-link")
	symlinkOrSkip(t, rawPath("project", "sub"), subLink)
	chdir(t, base)

	want := WorkFolder{Path: project, Exists: true, Repo: "example/project"}
	for _, dir := range []string{"project", "./project/sub/..", "link", link, rawPath("link", "sub", ".."), rawPath("sub-link", ".."), rawPath(subLink, "..")} {
		got, err := resolveWorkFolder(context.Background(), dir, []string{factoryRoot}, hostcmd.Git)
		if err != nil || got != want {
			t.Errorf("resolveWorkFolder(%q) = %+v, %v; want %+v", dir, got, err, want)
		}
	}
	got, err := resolveWorkFolder(context.Background(), filepath.Join("link", "sub"), []string{factoryRoot}, hostcmd.Git)
	if err != nil || got.Path != filepath.Join(project, "sub") {
		t.Errorf("resolveWorkFolder(link/sub) = %+v, %v", got, err)
	}
}

func TestResolveWorkFolderDeletedFolder(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	parent := filepath.Join(base, "worktrees")
	removed := filepath.Join(parent, "issue-2")
	initRepository(t, removed, "https://github.com/example/project")
	if err := os.RemoveAll(removed); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	symlinkOrSkip(t, parent, link)
	alias := filepath.Join(base, "alias")
	symlinkOrSkip(t, removed, alias)
	relativeAlias := filepath.Join(base, "relative-alias")
	symlinkOrSkip(t, rawPath("worktrees", "issue-2"), relativeAlias)

	for _, dir := range []string{
		removed,
		filepath.Join(link, "issue-2"),
		rawPath(link, "issue-2", "deep", ".."),
		alias,
		relativeAlias,
		rawPath(alias, "deep", ".."),
	} {
		got, err := resolveWorkFolder(context.Background(), dir, []string{factoryRoot}, noGit(t))
		if err != nil || got != (WorkFolder{Path: removed}) {
			t.Errorf("resolveWorkFolder(%s) = %+v, %v; want missing %s", dir, got, err, removed)
		}
	}
	nested := filepath.Join(base, "gone", "a", "b")
	if got, err := resolveWorkFolder(context.Background(), nested, []string{factoryRoot}, noGit(t)); err != nil || got != (WorkFolder{Path: nested}) {
		t.Errorf("resolveWorkFolder(%s) = %+v, %v", nested, got, err)
	}
	if got, err := resolveWorkFolder(context.Background(), rawPath(base, "gone", "..", "worktrees"), []string{factoryRoot}, hostcmd.Git); err != nil || got != (WorkFolder{Path: parent, Exists: true}) {
		t.Errorf("resolveWorkFolder(gone/../worktrees) = %+v, %v", got, err)
	}
}

func TestResolveWorkFolderRejectsFactoryPaths(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	tempRoot := filepath.Join(base, "tmp", appDirName)
	worktree := filepath.Join(factoryRoot, "example-project", "20270101-000000-pid-1", "worktrees", "issue-3")
	retained := filepath.Join(tempRoot, "example-project", "retained-issue-4")
	initRepository(t, worktree, "https://github.com/example/project")
	mkdirs(t, retained)
	roots := []string{factoryRoot, tempRoot}

	for _, dir := range []string{
		factoryRoot,
		worktree,
		filepath.Join(worktree, "sub"),
		retained,
		filepath.Join(tempRoot, "example-project", "20270101-000000-pid-2", "worktrees", "issue-5"),
	} {
		got, err := resolveWorkFolder(context.Background(), dir, roots, noGit(t))
		if !errors.Is(err, ErrFactoryFolder) {
			t.Errorf("resolveWorkFolder(%s) = %+v, %v; want ErrFactoryFolder", dir, got, err)
		}
	}

	allowed := []string{filepath.Join(base, "outside"), filepath.Join(base, "cache", appDirName+"-notes"), filepath.Join(base, "tmp")}
	mkdirs(t, allowed...)
	for _, dir := range allowed {
		if _, err := resolveWorkFolder(context.Background(), dir, roots, hostcmd.Git); err != nil {
			t.Errorf("resolveWorkFolder(%s): %v", dir, err)
		}
	}
}

func TestResolveWorkFolderRejectsLinksIntoFactory(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	worktree := filepath.Join(factoryRoot, "example-project", "20270101-000000-pid-1", "worktrees", "issue-3")
	deleted := filepath.Join(filepath.Dir(worktree), "issue-4")
	outside := filepath.Join(base, "outside")
	mkdirs(t, filepath.Join(worktree, "sub"), outside)
	symlinkOrSkip(t, worktree, filepath.Join(outside, "into-factory"))
	symlinkOrSkip(t, filepath.Join(worktree, "sub"), filepath.Join(outside, "into-factory-sub"))
	symlinkOrSkip(t, deleted, filepath.Join(outside, "into-deleted"))
	symlinkOrSkip(t, outside, filepath.Join(factoryRoot, "to-outside"))
	rootLink := filepath.Join(base, "cache-link")
	symlinkOrSkip(t, filepath.Dir(factoryRoot), rootLink)

	cases := []struct {
		dir  string
		root string
	}{
		{filepath.Join(outside, "into-factory"), factoryRoot},
		{filepath.Join(outside, "into-factory", "removed"), factoryRoot},
		{rawPath(outside, "into-factory-sub", ".."), factoryRoot},
		{filepath.Join(outside, "into-deleted"), factoryRoot},
		{filepath.Join(outside, "into-deleted", "sub"), factoryRoot},
		{filepath.Join(factoryRoot, "to-outside"), factoryRoot},
		{worktree, filepath.Join(rootLink, appDirName)},
		{filepath.Join(rootLink, appDirName, "example-project"), factoryRoot},
	}
	for _, tc := range cases {
		got, err := resolveWorkFolder(context.Background(), tc.dir, []string{tc.root}, noGit(t))
		if !errors.Is(err, ErrFactoryFolder) {
			t.Errorf("resolveWorkFolder(%s) with root %s = %+v, %v; want ErrFactoryFolder", tc.dir, tc.root, got, err)
		}
	}
}

func TestResolveWorkFolderAllowsDistinctCaseSibling(t *testing.T) {
	_, factoryRoot := workFolderSandbox(t)
	sibling := filepath.Join(filepath.Dir(factoryRoot), "Dumb-Factory")
	initRepository(t, sibling, "https://github.com/example/project")
	if _, err := os.Stat(factoryRoot); err == nil {
		t.Skip("the temporary directory is case-insensitive")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	roots := []string{factoryRoot}
	got, err := resolveWorkFolder(context.Background(), sibling, roots, hostcmd.Git)
	if err != nil || got != (WorkFolder{Path: sibling, Exists: true, Repo: "example/project"}) {
		t.Errorf("existing sibling = %+v, %v", got, err)
	}
	if err := os.RemoveAll(sibling); err != nil {
		t.Fatal(err)
	}
	got, err = resolveWorkFolder(context.Background(), sibling, roots, noGit(t))
	if err != nil || got != (WorkFolder{Path: sibling}) {
		t.Errorf("deleted sibling = %+v, %v", got, err)
	}
	if _, err := resolveWorkFolder(context.Background(), factoryRoot, roots, noGit(t)); !errors.Is(err, ErrFactoryFolder) {
		t.Errorf("missing factory root = %v, want ErrFactoryFolder", err)
	}
}

func TestResolveWorkFolderRejectsFactoryPathsInOtherCase(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	worktree := filepath.Join(factoryRoot, "example-project", "worktrees", "issue-3")
	mkdirs(t, worktree)
	otherCase := filepath.Join(base, "CACHE", strings.ToUpper(appDirName))
	if _, err := os.Stat(otherCase); err != nil {
		t.Skipf("the temporary directory is case-sensitive: %v", err)
	}
	missingRoot := filepath.Join(base, "tmp", appDirName)

	cases := []struct {
		dir  string
		root string
	}{
		{filepath.Join(otherCase, "example-project", "worktrees", "issue-3"), factoryRoot},
		{filepath.Join(otherCase, "EXAMPLE-PROJECT", "worktrees", "issue-4"), factoryRoot},
		{filepath.Join(base, "Cache", appDirName, "gone", "issue-5"), factoryRoot},
		{worktree, filepath.Join(base, "CACHE", strings.ToUpper(appDirName))},
		{filepath.Join(base, "TMP", strings.ToUpper(appDirName), "issue-6"), missingRoot},
	}
	for _, tc := range cases {
		got, err := resolveWorkFolder(context.Background(), tc.dir, []string{tc.root}, noGit(t))
		if !errors.Is(err, ErrFactoryFolder) {
			t.Errorf("resolveWorkFolder(%s) with root %s = %+v, %v; want ErrFactoryFolder", tc.dir, tc.root, got, err)
		}
	}
	outside := filepath.Join(base, "CACHE", "outside")
	mkdirs(t, outside)
	if _, err := resolveWorkFolder(context.Background(), outside, []string{factoryRoot}, hostcmd.Git); err != nil {
		t.Errorf("resolveWorkFolder(%s): %v", outside, err)
	}
}

func TestWithinComparesFileIdentity(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	mkdirs(t, filepath.Join(factoryRoot, "example-project"), filepath.Join(base, "outside"))
	cacheAlias := filepath.Join(base, "cache-alias")
	symlinkOrSkip(t, filepath.Dir(factoryRoot), cacheAlias)
	baseAlias := filepath.Join(base, "base-alias")
	symlinkOrSkip(t, base, baseAlias)
	missingRoot := filepath.Join(base, "tmp", appDirName)

	cases := []struct {
		root string
		path string
		want bool
	}{
		{factoryRoot, filepath.Join(cacheAlias, appDirName), true},
		{factoryRoot, filepath.Join(cacheAlias, appDirName, "example-project"), true},
		{factoryRoot, filepath.Join(cacheAlias, appDirName, "gone", "issue-1"), true},
		{missingRoot, filepath.Join(baseAlias, "tmp", appDirName, "issue-2"), true},
		{factoryRoot, filepath.Join(cacheAlias, appDirName+"-notes"), false},
		{factoryRoot, filepath.Join(baseAlias, "outside"), false},
		{missingRoot, filepath.Join(baseAlias, "tmp"), false},
		{missingRoot, filepath.Join(baseAlias, "temp", appDirName), false},
	}
	for _, tc := range cases {
		if got := within(tc.root, tc.path); got != tc.want {
			t.Errorf("within(%s, %s) = %t, want %t", tc.root, tc.path, got, tc.want)
		}
	}
}

func TestResolveWorkFolderUsesRuntimeRoots(t *testing.T) {
	t.Parallel()
	roots := FactoryRuntimeRoots()
	want := []string{filepath.Join(os.TempDir(), appDirName)}
	if cache, err := os.UserCacheDir(); err == nil {
		want = append(want, filepath.Join(cache, appDirName))
	}
	if !slices.Equal(roots, want) {
		t.Fatalf("FactoryRuntimeRoots() = %q, want %q", roots, want)
	}
	for _, root := range roots {
		dir := filepath.Join(root, "example-project", "20270101-000000-pid-9", "worktrees", "issue-6")
		if _, err := ResolveWorkFolder(context.Background(), dir); !errors.Is(err, ErrFactoryFolder) {
			t.Errorf("ResolveWorkFolder(%s) = %v, want ErrFactoryFolder", dir, err)
		}
	}
}

func TestResolveWorkFolderErrors(t *testing.T) {
	base, factoryRoot := workFolderSandbox(t)
	roots := []string{factoryRoot}
	for _, dir := range []string{"", "  "} {
		if _, err := resolveWorkFolder(context.Background(), dir, roots, noGit(t)); err == nil {
			t.Errorf("resolveWorkFolder(%q) succeeded", dir)
		}
	}
	gittest.WriteFile(t, base, "file", "x\n")
	if _, err := resolveWorkFolder(context.Background(), filepath.Join(base, "file"), roots, noGit(t)); err == nil {
		t.Error("resolveWorkFolder(file) succeeded")
	}
	loop := filepath.Join(base, "loop")
	symlinkOrSkip(t, loop, loop)
	if _, err := resolveWorkFolder(context.Background(), filepath.Join(loop, "sub"), roots, noGit(t)); err == nil {
		t.Error("resolveWorkFolder(loop) succeeded")
	}
	project := filepath.Join(base, "project")
	initRepository(t, project, "https://github.com/example/project")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := resolveWorkFolder(ctx, project, roots, hostcmd.Git); !errors.Is(err, context.Canceled) {
		t.Errorf("resolveWorkFolder with a canceled context = %v", err)
	}
	failing := func(context.Context, string, ...string) (string, error) {
		return "", errors.New("git not found")
	}
	if _, err := resolveWorkFolder(context.Background(), project, roots, failing); err == nil {
		t.Error("resolveWorkFolder succeeded although git could not start")
	}
}
