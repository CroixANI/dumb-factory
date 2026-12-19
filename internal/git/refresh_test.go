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
)

func TestFetchOriginMainRunsPlainFetchAndReturnsErrorUnchanged(t *testing.T) {
	cause := errors.New("network down")
	var gotDir string
	var gotArgs []string
	run := func(_ context.Context, workDir string, args ...string) (string, error) {
		gotDir, gotArgs = workDir, args
		return "", cause
	}

	err := FetchOriginMain(context.Background(), run, "/repo")
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want the runner's error unchanged", err)
	}
	if gotDir != "/repo" || !slices.Equal(gotArgs, []string{"fetch", "origin", "main"}) {
		t.Fatalf("ran %v in %q, want plain fetch origin main in /repo", gotArgs, gotDir)
	}

	run = func(context.Context, string, ...string) (string, error) { return "", nil }
	if err := FetchOriginMain(context.Background(), run, "/repo"); err != nil {
		t.Fatalf("success: %v", err)
	}
}

func TestSyncOriginMainRefreshesOriginMain(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	before := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef)
	advanced := gittest.AdvanceOrigin(t, remote)
	head := gittest.Git(t, clone, false, "rev-parse", "HEAD")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	if err := SyncOriginMain(context.Background(), clone, logger); err != nil {
		t.Fatal(err)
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

func TestSyncOriginMainNilLoggerUsesDefault(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	advanced := gittest.AdvanceOrigin(t, remote)
	if err := SyncOriginMain(context.Background(), clone, nil); err != nil {
		t.Fatal(err)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef); got != advanced {
		t.Fatalf("origin/main = %s, want %s", got, advanced)
	}
}

// TestSyncOriginMainFailureIsStrict checks that an unreachable remote is an
// error even though a (stale) origin/main exists: unlike worktree
// preparation, the refresh never falls back.
func TestSyncOriginMainFailureIsStrict(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	stale := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef)
	if err := os.RemoveAll(remote); err != nil {
		t.Fatal(err)
	}

	err := SyncOriginMain(context.Background(), clone, nil)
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

func TestSyncOriginMainWithoutOrigin(t *testing.T) {
	gittest.Isolate(t)
	dir := t.TempDir()
	gittest.Git(t, dir, false, "init", "-q", "-b", "main")
	if err := SyncOriginMain(context.Background(), dir, nil); err == nil {
		t.Fatal("expected an error without an origin remote")
	}
}

func TestSyncOriginMainCanceledContext(t *testing.T) {
	clone, remote := gittest.NewOriginClone(t)
	stale := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef)
	gittest.AdvanceOrigin(t, remote)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := SyncOriginMain(ctx, clone, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := gittest.Git(t, clone, false, "rev-parse", gittest.OriginMainRef); got != stale {
		t.Fatalf("canceled refresh changed origin/main to %s", got)
	}
}

// TestSyncOriginMainCancelsStalledFetch checks that canceling during the
// transfer stops git promptly and reports the cancellation.
func TestSyncOriginMainCancelsStalledFetch(t *testing.T) {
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
	err := SyncOriginMain(ctx, clone, nil)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("SyncOriginMain took %s after cancellation", elapsed)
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
	base, err := m.resolveBaseRefLocked(context.Background())
	m.mu.Unlock()
	if err == nil || base != "" {
		t.Fatalf("base = %q, err = %v; want the fetch error with no fallback", base, err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.Contains(err.Error(), "git fetch origin main") {
		t.Fatalf("err = %v, want the wrapped git fetch origin main failure", err)
	}
}
