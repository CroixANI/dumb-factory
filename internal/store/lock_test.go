package store

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustAcquire(t *testing.T, root, owner, repo string) *RepoLock {
	t.Helper()
	l, err := AcquireRepoLock(root, owner, repo)
	if err != nil {
		t.Fatalf("AcquireRepoLock(%s/%s): %v", owner, repo, err)
	}
	t.Cleanup(func() { _ = l.Release() })
	return l
}

func wantLocked(t *testing.T, root, owner, repo string) {
	t.Helper()
	l, err := AcquireRepoLock(root, owner, repo)
	if err == nil {
		_ = l.Release()
		t.Fatalf("AcquireRepoLock(%s/%s) succeeded, want contention", owner, repo)
	}
	if !errors.Is(err, ErrRepoLocked) {
		t.Fatalf("AcquireRepoLock(%s/%s) = %v, want ErrRepoLocked", owner, repo, err)
	}
	if l != nil {
		t.Fatalf("loser received a lock handle")
	}
}

func TestRepoLockAcquireReleaseReacquire(t *testing.T) {
	root := t.TempDir()
	l := mustAcquire(t, root, "Owner", "Repo")
	wantPath := filepath.Join(root, AppDirName, "owner", "repo", LockFileName)
	if l.Path() != wantPath {
		t.Errorf("Path = %q, want %q", l.Path(), wantPath)
	}
	data, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != strconv.Itoa(os.Getpid()) {
		t.Errorf("recorded PID = %q, want %d", got, os.Getpid())
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{wantPath, filepath.Dir(wantPath), filepath.Join(root, AppDirName)} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			want := DirPerm
			if p == wantPath {
				want = FilePerm
			}
			if fi.Mode().Perm() != want {
				t.Errorf("%s mode = %v, want %v", p, fi.Mode().Perm(), want)
			}
		}
	}

	wantLocked(t, root, "owner", "repo")
	if err := l.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("second Release: %v", err)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Errorf("lock file removed on release: %v", err)
	}
	mustAcquire(t, root, "owner", "repo")
}

func TestRepoLockNilRelease(t *testing.T) {
	var l *RepoLock
	if err := l.Release(); err != nil {
		t.Fatalf("nil Release: %v", err)
	}
	if l.Path() != "" {
		t.Fatalf("nil Path = %q", l.Path())
	}
}

// TestRepoLockDuplicateClones checks that identity comes only from the
// case-insensitive owner/repo, never from the checkout, so a second clone
// (or a --once run) of the same repository is refused.
func TestRepoLockDuplicateClones(t *testing.T) {
	root := t.TempDir()
	mustAcquire(t, root, "a-b", "c")
	wantLocked(t, root, "A-B", "C")
	wantLocked(t, root, " a-b ", "c")
}

// TestRepoLockDifferentRepositories checks that repositories whose joined
// names collide (a-b/c and a/b-c) are independent, so their factories run
// concurrently even with identical slot numbers.
func TestRepoLockDifferentRepositories(t *testing.T) {
	root := t.TempDir()
	first := mustAcquire(t, root, "a-b", "c")
	second := mustAcquire(t, root, "a", "b-c")
	if first.Path() == second.Path() {
		t.Fatalf("distinct repositories share lock %s", first.Path())
	}
	wantLocked(t, root, "A-B", "C")
	wantLocked(t, root, "A", "B-C")
}

// TestRepoLockConcurrentLaunches races many acquisitions: exactly one wins and
// the losers' failed attempts never release the winner's lock.
func TestRepoLockConcurrentLaunches(t *testing.T) {
	root := t.TempDir()
	const n = 16
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		winners []*RepoLock
		other   []error
	)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			l, err := AcquireRepoLock(root, "o", "r")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				winners = append(winners, l)
			case !errors.Is(err, ErrRepoLocked):
				other = append(other, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(other) > 0 {
		t.Fatalf("unexpected errors: %v", other)
	}
	if len(winners) != 1 {
		t.Fatalf("winners = %d, want 1", len(winners))
	}
	t.Cleanup(func() { _ = winners[0].Release() })
	wantLocked(t, root, "o", "r")
}

func TestRepoLockInvalidIdentity(t *testing.T) {
	root := t.TempDir()
	for _, tc := range [][2]string{{"", "r"}, {"o", ".."}, {"o/x", "r"}, {"o", "r/x"}} {
		_, err := AcquireRepoLock(root, tc[0], tc[1])
		if err == nil || errors.Is(err, ErrRepoLocked) {
			t.Errorf("AcquireRepoLock(%q, %q) = %v, want validation error", tc[0], tc[1], err)
		}
	}
	if _, err := AcquireRepoLock(" ", "o", "r"); err == nil {
		t.Error("empty state root accepted")
	}
}

// TestRepoLockPermissionErrorIsNotContention checks that an unusable state
// directory is a startup failure, not a claim that another factory runs.
func TestRepoLockPermissionErrorIsNotContention(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires POSIX permissions as a non-root user")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	_, err := AcquireRepoLock(root, "o", "r")
	if err == nil || errors.Is(err, ErrRepoLocked) {
		t.Fatalf("AcquireRepoLock = %v, want non-contention error", err)
	}
}

const (
	helperLockEnv  = "DUMB_FACTORY_STORE_LOCK_HELPER"
	helperRootEnv  = "DUMB_FACTORY_STORE_LOCK_ROOT"
	helperReadyMsg = "locked"
)

// TestHelperProcessLock acquires the lock (when helperLockEnv is "lock") or
// only sleeps (when "sleep"), reports readiness on stdout and waits to be
// killed. It is a subprocess helper, not a test.
func TestHelperProcessLock(t *testing.T) {
	mode := os.Getenv(helperLockEnv)
	if mode == "" {
		t.Skip("helper process only")
	}
	if mode == "lock" {
		if _, err := AcquireRepoLock(os.Getenv(helperRootEnv), "o", "r"); err != nil {
			_, _ = os.Stdout.WriteString("error: " + err.Error() + "\n")
			os.Exit(3)
		}
	}
	_, _ = os.Stdout.WriteString(helperReadyMsg + "\n")
	time.Sleep(time.Minute)
	os.Exit(0)
}

// startHelper starts the helper subprocess and waits until it is ready.
func startHelper(t *testing.T, mode, root string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessLock$") //nolint:gosec // re-executes the test binary
	cmd.Env = append(os.Environ(), helperLockEnv+"="+mode, helperRootEnv+"="+root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != helperReadyMsg {
		t.Fatalf("helper not ready: %q, %v", line, err)
	}
	return cmd
}

// TestRepoLockCrashRecovery checks that ownership held by another process is
// refused and is recovered without manual cleanup after that process dies.
func TestRepoLockCrashRecovery(t *testing.T) {
	root := t.TempDir()
	cmd := startHelper(t, "lock", root)
	wantLocked(t, root, "o", "r")

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	// The lock file stays behind with the dead process's PID.
	path, err := LockPath(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lock file missing after crash: %v", err)
	}
	mustAcquire(t, root, "o", "r")
}

// TestRepoLockNotInheritedByChildren checks that a child process started while
// the lock is held does not keep ownership after the factory releases it.
func TestRepoLockNotInheritedByChildren(t *testing.T) {
	root := t.TempDir()
	l := mustAcquire(t, root, "o", "r")
	startHelper(t, "sleep", root)
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	mustAcquire(t, root, "o", "r")
}
