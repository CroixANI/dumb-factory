package git

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/hostcmd"
)

// Git launches a private copy of the running executable, which is the
// package test binary during integration tests.
func TestMain(m *testing.M) {
	if code, hook := RunPreservedPushHook(); hook {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func TestNativePreservedPushHook(t *testing.T) {
	p := newOfflinePreservedPush(t)
	gitCmd := func(args ...string) string { return gittest.Git(t, p.dir, false, args...) }
	gitCmd("commit", "--allow-empty", "-m", "reviewed")
	p.before = gitCmd("rev-parse", "HEAD")
	gitCmd("commit", "--allow-empty", "-m", "fix")
	p.fix = gitCmd("rev-parse", "HEAD")
	p.ref = "refs/dumb-factory/preserved/resume-fix-" + p.fix
	gitCmd("update-ref", p.ref, p.fix)
	gitCmd("update-ref", BranchRef(p.branch), p.fix)

	var dir string
	p.checker = NewChecker(func(ctx context.Context, wd string, args ...string) (string, error) {
		for _, arg := range args {
			if path, ok := strings.CutPrefix(arg, "core.hooksPath="); ok {
				dir = filepath.FromSlash(path)
			}
		}
		return hostcmd.Git(ctx, wd, args...)
	})
	_, cleanup, err := p.PrepareDispatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if dir == "" {
		t.Fatal("missing hook directory")
	}
	hook := filepath.Join(dir, "pre-push")
	if runtime.GOOS == "windows" {
		hook += ".exe"
	}
	// A shell script with an absolute shebang would still work with a
	// restricted PATH. Check the actual executable as well.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(hook); err != nil || !bytes.Equal(got, original) {
		t.Fatal("hook must be the factory binary")
	}
	if runtime.GOOS != "windows" {
		gitPath, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
	}
	remote := filepath.Base(dir)
	record := p.fix + "^{commit} " + p.fix + " " + BranchRef(p.branch) + " " + p.before + "\n"
	check := func(input, url string, allow bool) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), hook, remote, url)
		cmd.Dir = p.dir
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if (err == nil) != allow || (!allow && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1)) {
			t.Fatalf("allow=%v: %v %s", allow, err, out)
		}
	}
	check(record, p.pushURL, true)
	check(record, p.fetchURL, false)
	check(record+record, p.pushURL, false)
	check(record+"extra", p.pushURL, false)
	check(strings.Replace(record, p.before, p.fix, 1), p.pushURL, false)
	gitCmd("update-ref", p.ref, p.before)
	check(record, p.pushURL, false)
}
