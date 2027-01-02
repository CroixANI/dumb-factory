package delivery

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func isolateUserCache(t *testing.T) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"XDG_CACHE_HOME", "LocalAppData", "HOME"} {
		t.Setenv(key, dir)
	}
}

func namesPath(err error, path string) bool {
	return err != nil && strings.Contains(err.Error(), strconv.Quote(path))
}

func TestIsolatedUserCacheIsPrivateToTheTest(t *testing.T) {
	isolateUserCache(t)
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("XDG_CACHE_HOME")
	if resolved, err := filepath.EvalSymlinks(home); err != nil || resolved != home {
		t.Fatalf("isolated cache root %q resolves to %q, %v", home, resolved, err)
	}
	if rel, err := filepath.Rel(home, cache); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("user cache %q is outside the test directory %q", cache, home)
	}
}

func TestNamesPathMatchesTheQuotedPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktrees", "resume-pr-116")
	err := errors.Join(errors.New("other"), errors.New("worktree "+strconv.Quote(path)+" is kept unchanged for inspection"))
	if !namesPath(err, path) {
		t.Fatalf("%v does not name %q", err, path)
	}
	if namesPath(nil, path) || namesPath(errors.New("worktree elsewhere"), path) {
		t.Fatal("an error without the path names it")
	}
}
