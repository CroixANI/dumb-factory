package git

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/hostcmd"
)

func TestFetchOriginMainRunsPlainFetchAndReturnsErrorUnchanged(t *testing.T) {
	cause := errors.New("network down")
	var gotDir string
	var gotArgs []string
	run := func(_ context.Context, workDir string, args ...string) (string, error) {
		gotDir, gotArgs = workDir, args
		return "", cause
	}

	err := fetchOriginMain(context.Background(), run, "/repo")
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want the runner's error unchanged", err)
	}
	if gotDir != "/repo" || !slices.Equal(gotArgs, []string{"fetch", "origin", "main"}) {
		t.Fatalf("ran %v in %q, want plain fetch origin main in /repo", gotArgs, gotDir)
	}

	run = func(context.Context, string, ...string) (string, error) { return "", nil }
	if err := fetchOriginMain(context.Background(), run, "/repo"); err != nil {
		t.Fatalf("success: %v", err)
	}
}

func TestRefreshMainRefreshesOriginMain(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	before := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef)
	advanced := gittest.AdvanceOrigin(t, remote)
	head := gittest.Git(t, clone, false, "rev-parse", "HEAD")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	m := newTestManager(t, clone)
	if sha, err := m.RefreshMain(context.Background(), clone, logger); err != nil || sha != advanced {
		t.Fatalf("refresh = %q, %v; want %s", sha, err, advanced)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef); got != advanced || got == before {
		t.Fatalf("origin/main = %s, want fetched %s (was %s)", got, advanced, before)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD moved to %s", got)
	}
	if out := logs.String(); !strings.Contains(out, "fetching origin/main") || !strings.Contains(out, "work_dir="+clone) {
		t.Fatalf("debug log = %q", out)
	}
}

func TestRefreshMainNilLoggerUsesDefault(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	advanced := gittest.AdvanceOrigin(t, remote)
	m := newTestManager(t, clone)
	if sha, err := m.RefreshMain(context.Background(), clone, nil); err != nil || sha != advanced {
		t.Fatalf("refresh = %q, %v; want %s", sha, err, advanced)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef); got != advanced {
		t.Fatalf("origin/main = %s, want %s", got, advanced)
	}
}

// TestRefreshMainFailureIsStrict checks that an unreachable remote is an
// error even though a (stale) origin/main exists: unlike worktree
// preparation, the refresh never falls back.
func TestRefreshMainFailureIsStrict(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	stale := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef)
	if err := os.RemoveAll(remote); err != nil {
		t.Fatal(err)
	}

	m := newTestManager(t, clone)
	_, err := m.RefreshMain(context.Background(), clone, nil)
	if err == nil {
		t.Fatal("expected an error when origin cannot be fetched")
	}
	if !strings.HasPrefix(err.Error(), "git fetch origin main: ") {
		t.Fatalf("err = %q, want the git fetch origin main prefix", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("err = %v, want the git exit error reachable with errors.As", err)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef); got != stale {
		t.Fatalf("failed refresh changed origin/main to %s", got)
	}
}

func TestRefreshMainWithoutOrigin(t *testing.T) {
	gittest.Isolate(t)
	dir := t.TempDir()
	gittest.Git(t, dir, false, "init", "-q", "-b", "main")
	m := newTestManager(t, dir)
	if _, err := m.RefreshMain(context.Background(), dir, nil); err == nil {
		t.Fatal("expected an error without an origin remote")
	}
}

func TestRefreshMainCanceledContext(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	stale := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef)
	gittest.AdvanceOrigin(t, remote)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	m := newTestManager(t, clone)
	_, err := m.RefreshMain(ctx, clone, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef); got != stale {
		t.Fatalf("canceled refresh changed origin/main to %s", got)
	}
}

// TestRefreshMainCancelsStalledFetch checks that canceling during the
// transfer stops git promptly and reports the cancellation.
func TestRefreshMainCancelsStalledFetch(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep binary not available")
	}
	clone, remote := gittest.NewOriginClone(t)
	stale := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef)
	gittest.AdvanceOrigin(t, remote)
	// Local transports start upload-pack through the shell: make it stall
	// without holding the stderr pipe of the fetch.
	gittest.Git(t, clone, false, "config", "remote.origin.uploadpack", "exec 2>/dev/null; sleep 20; :")

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	m := newTestManager(t, clone)
	_, err := m.RefreshMain(ctx, clone, nil)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("RefreshMain took %s after cancellation", elapsed)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef); got != stale {
		t.Fatalf("canceled refresh changed origin/main to %s", got)
	}
}

// TestManagerFetchFailureKeepsStrictRefresh checks that WorktreeManager
// shares the fetch but not the strictness of the fallback: a missing
// origin/main may fall back to HEAD, an existing one may not.
func TestManagerFetchFailureKeepsStrictRefresh(t *testing.T) {
	requireGit(t)
	clone, remote := newRepoWithRemote(t)
	if err := os.RemoveAll(remote); err != nil {
		t.Fatal(err)
	}
	m := newTestManager(t, clone)

	m.mu.Lock()
	base, err := m.resolveBaseCommitLocked(context.Background())
	m.mu.Unlock()
	if err == nil || base != "" {
		t.Fatalf("base = %q, err = %v; want the fetch error with no fallback", base, err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.Contains(err.Error(), "git fetch origin main") {
		t.Fatalf("err = %v, want the wrapped git fetch origin main failure", err)
	}
}

func TestRefreshMainRejectsUnmappedTrackingRef(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	stale := gittest.Git(t, clone, false, "rev-parse", originMainRef)
	advanced := gittest.AdvanceOrigin(t, remote)
	m := newTestManager(t, clone)
	gittest.Git(t, clone, false, "config", "remote.origin.fetch", "+refs/heads/other:refs/remotes/origin/other")
	ctx := context.Background()

	if sha, err := m.RefreshMain(ctx, clone, nil); sha != "" || err == nil || !strings.Contains(err.Error(), "after fetching "+advanced) {
		t.Fatalf("refresh = %q, %v; want a stale tracking ref error", sha, err)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", originMainRef); got != stale {
		t.Fatalf("origin/main = %s, want stale %s", got, stale)
	}
	if path, err := m.Prepare(ctx, 7); path != "" || err == nil {
		t.Fatalf("prepare = %q, %v; want a stale tracking ref error", path, err)
	}
	gittest.Git(t, clone, false, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	if sha, err := m.RefreshMain(ctx, clone, nil); sha != advanced || err != nil {
		t.Fatalf("refresh after failure = %q, %v; want %s", sha, err, advanced)
	}
}

func TestPrepareUsesPinnedMainAfterRefMoves(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	old := gittest.Git(t, clone, false, "rev-parse", originMainRef)
	advanced := gittest.AdvanceOrigin(t, remote)
	m := newTestManager(t, clone)
	m.runGit = func(ctx context.Context, dir string, args ...string) (string, error) {
		if slices.Equal(args[:min(2, len(args))], []string{"worktree", "add"}) {
			// Simulate a ref update from outside the factory after verification.
			if _, err := hostcmd.Git(ctx, dir, "update-ref", originMainRef, old); err != nil {
				return "", err
			}
		}
		return hostcmd.Git(ctx, dir, args...)
	}
	path, err := m.Prepare(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if got := gittest.Git(t, path, false, "rev-parse", "HEAD"); got != advanced {
		t.Fatalf("prepared HEAD = %s, want fetched %s", got, advanced)
	}
}

// observedDone signals when an operation reaches its cancellable lock wait.
type observedDone struct {
	context.Context
	waiting chan struct{}
}

func (c observedDone) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func receiveRefreshTest[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the Git operation")
		var zero T
		return zero
	}
}

// holdRefreshLock blocks a refresh in its fetch until test cleanup.
func holdRefreshLock(t *testing.T, m *WorktreeManager) {
	t.Helper()
	entered := make(chan struct{})
	run := m.runGit
	m.runGit = func(ctx context.Context, dir string, args ...string) (string, error) {
		if slices.Equal(args, []string{"fetch", "origin", "main"}) {
			close(entered)
			<-ctx.Done()
			return "", ctx.Err()
		}
		return run(ctx, dir, args...)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := m.RefreshMain(ctx, m.repoDir, nil)
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		if err := receiveRefreshTest(t, done); !errors.Is(err, context.Canceled) {
			t.Errorf("blocked refresh = %v, want context.Canceled", err)
		}
	})
	receiveRefreshTest(t, entered)
}

func TestPrepareCancelsWhileRefreshHoldsLock(t *testing.T) {
	f := newVerifiedFixture(t)
	const name = "repair"
	holdRefreshLock(t, f.m)
	for _, tt := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"issue", func(ctx context.Context) error {
			_, err := f.m.Prepare(ctx, 7)
			return err
		}},
		{"named", func(ctx context.Context) error {
			_, err := f.m.PrepareNamed(ctx, name)
			return err
		}},
		{"branch", func(ctx context.Context) error {
			_, _, err := f.m.PrepareBranch(ctx, name, repairBranch)
			return err
		}},
		{"verified branch", func(ctx context.Context) error {
			_, err := f.m.PrepareVerifiedBranch(ctx, name, repairBranch, f.head)
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waiting := make(chan struct{}, 1)
			done := make(chan error, 1)
			go func() { done <- tt.run(observedDone{ctx, waiting}) }()
			receiveRefreshTest(t, waiting)
			cancel()
			if err := receiveRefreshTest(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("prepare = %v, want context.Canceled", err)
			}
		})
	}
	assertNoPath(t, f.m.WorktreePath(7))
	assertNoPath(t, f.m.NamedWorktreePath(name))
	if refExists(t, f.clone, BranchRef(repairBranch)) {
		t.Fatal("canceled preparation created the local branch")
	}
}

func TestUninitializedManagerReturnsError(t *testing.T) {
	for _, m := range []*WorktreeManager{nil, {}} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := m.RefreshMain(ctx, "", nil)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "worktree manager is not initialized") {
			t.Errorf("refresh with manager %p = %v, want initialization error", m, err)
		}
		done := make(chan error, 1)
		go func() { done <- m.Close() }()
		if err := receiveRefreshTest(t, done); err == nil || !strings.Contains(err.Error(), "worktree manager is not initialized") {
			t.Errorf("close with manager %p = %v, want initialization error", m, err)
		}
	}
}

func TestRefreshMainSerializesWithManagerOperations(t *testing.T) {
	for _, op := range []string{"prepare", "verified branch", "resolve fetched main"} {
		t.Run(op, func(t *testing.T) {
			f := newVerifiedFixture(t)
			other, remote := gittest.NewOriginClone(t)
			independent := newTestManager(t, other)
			wantOther := gittest.AdvanceOrigin(t, remote)
			entered := make(chan struct{})
			unblock := make(chan struct{})
			ctx, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			result := make(chan error, 1)
			f.m.runGit = func(ctx context.Context, dir string, args ...string) (string, error) {
				switch {
				case op == "prepare" && slices.Equal(args, []string{"fetch", "origin", "main"}),
					op == "verified branch" && args[0] == "fetch" && len(args) == 4,
					op == "resolve fetched main" && args[len(args)-1] == "FETCH_HEAD^{commit}":
					close(entered)
					select {
					case <-unblock:
					case <-ctx.Done():
						return "", ctx.Err()
					}
				}
				return hostcmd.Git(ctx, dir, args...)
			}
			go func() {
				var err error
				switch op {
				case "prepare":
					_, err = f.m.Prepare(ctx, 7)
				case "verified branch":
					_, err = f.m.PrepareVerifiedBranch(ctx, "repair", repairBranch, f.head)
				case "resolve fetched main":
					_, err = f.m.RefreshMain(ctx, f.clone, nil)
				}
				result <- err
			}()
			receiveRefreshTest(t, entered)

			// Every overlapping operation must hold the same lock here.
			select {
			case f.m.mu <- struct{}{}:
				f.m.mu.Unlock()
				t.Fatal("Git operation is running outside the manager lock")
			default:
			}

			wait, cancel := context.WithCancel(ctx)
			defer cancel()
			waiting := make(chan struct{}, 1)
			waited := make(chan error, 1)
			go func() {
				_, err := f.m.RefreshMain(observedDone{wait, waiting}, f.clone, nil)
				waited <- err
			}()
			receiveRefreshTest(t, waiting)
			if sha, err := independent.RefreshMain(ctx, other, nil); sha != wantOther || err != nil {
				t.Fatalf("independent refresh = %q, %v; want %s", sha, err, wantOther)
			}
			cancel()
			if err := receiveRefreshTest(t, waited); !errors.Is(err, context.Canceled) {
				t.Fatalf("waiting refresh returned %v, want context.Canceled", err)
			}
			close(unblock)
			if err := receiveRefreshTest(t, result); err != nil {
				t.Fatal(err)
			}
		})
	}
}
