package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
)

func TestImplementationSnapshotReadsRetainedGitState(t *testing.T) {
	ctx := context.Background()
	clone, remote := gittest.NewOriginClone(t)
	parent := gittest.Git(t, clone, false, "rev-parse", "HEAD")
	gittest.WriteFile(t, clone, "new.txt", "base change")
	start := gittest.CommitAll(t, clone, "message kept out of snapshot")
	gittest.Git(t, clone, false, "push", remote, "main")
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := m.Prepare(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string { return gittest.Git(t, dir, false, args...) }
	git("remote", "set-url", "origin", "https://github.com/o/r.git")
	s := m.EditSession("o/r", "work/issue-4-", "claude")
	branch, _, err := s.Begin(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	git("update-ref", originMainRef, parent)
	if err := os.Remove(filepath.Join(dir, "README.md")); err != nil {
		t.Fatal(err)
	}
	gittest.WriteFile(t, dir, "nested/[odd] µ.go", "partial edit")
	gittest.WriteFile(t, dir, "nested/.SSH/identity", "protected")
	for i := 0; i < 120; i++ {
		gittest.WriteFile(t, dir, fmt.Sprintf("overflow/%03d-%s", i, strings.Repeat("x", 70)), "partial")
	}
	index := git("rev-parse", "--path-format=absolute", "--git-path", "index")
	indexTime := time.Unix(1, 0)
	if err := os.Chtimes(index, indexTime, indexTime); err != nil {
		t.Fatal(err)
	}
	refs := git("show-ref")
	t.Setenv("GIT_NO_LAZY_FETCH", "0")
	t.Setenv("GIT_ALLOW_PROTOCOL", "file:https")
	installGitWrapper(t, "legacy-implementation-git")

	raw, overflow, err := implementationStatus(ctx, dir)
	if err != nil || len(raw) != maxImplementationStatusBytes || !overflow {
		t.Fatalf("status bytes=%d overflow=%t error=%v", len(raw), overflow, err)
	}
	snapshot, err := s.ImplementationSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Branch != branch || snapshot.StartSHA != start || snapshot.HeadSHA != start || snapshot.AheadOf != "local origin/main" || snapshot.Ahead != 1 {
		t.Fatalf("unexpected snapshot identity %+v", snapshot)
	}
	want := []ImplementationPath{{Status: " D", Name: "README.md"}, {Status: "??", Name: "nested/[odd] µ.go"}}
	if len(snapshot.Paths) < len(want) || !reflect.DeepEqual(snapshot.Paths[:len(want)], want) || !snapshot.ProtectedOmitted || !snapshot.Overflow {
		t.Errorf("unexpected snapshot inventory %+v", snapshot)
	}
	for _, path := range snapshot.Paths {
		if strings.Contains(path.Name, ".SSH") {
			t.Errorf("protected path disclosed: %q", path.Name)
		}
	}
	if info, err := os.Stat(index); err != nil || !info.ModTime().Equal(indexTime) {
		t.Errorf("snapshot updated Git index: %v, %v", info, err)
	}
	if after := git("show-ref"); after != refs {
		t.Errorf("snapshot changed Git refs: %q, want %q", after, refs)
	}
	git("update-ref", "-d", originMainRef)
	snapshot, err = s.ImplementationSnapshot(ctx, dir)
	if err != nil || snapshot.Ahead != 0 || snapshot.AheadOf != "starting commit" {
		t.Errorf("snapshot without origin/main = %+v, %v", snapshot, err)
	}
}

type implementationWaitContext struct {
	observedDone
	deadlineRead chan struct{}
}

func (c implementationWaitContext) Deadline() (time.Time, bool) {
	select {
	case c.deadlineRead <- struct{}{}:
	default:
	}
	return c.Context.Deadline()
}

func TestImplementationSnapshotWaitsForWorktreeLock(t *testing.T) {
	clone, _ := gittest.NewOriginClone(t)
	m := newTestManager(t, clone)
	dir, err := m.Prepare(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, dir, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	s := m.EditSession("o/r", "work/issue-4-", "claude")
	if _, _, err := s.Begin(context.Background(), dir); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		cancel bool
	}{
		{"collect after lock release", false},
		{"cancel while waiting", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waiting, deadlineRead := make(chan struct{}, 1), make(chan struct{}, 1)
			wait := implementationWaitContext{observedDone{ctx, waiting}, deadlineRead}
			done := make(chan error, 1)
			func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				go func() {
					_, err := s.ImplementationSnapshot(wait, dir)
					done <- err
				}()
				receiveRefreshTest(t, waiting)
				select {
				case <-deadlineRead:
					t.Error("collection deadline started while the worktree lock was held")
				default:
				}
				if tc.cancel {
					cancel()
					if err := receiveRefreshTest(t, done); !errors.Is(err, context.Canceled) {
						t.Errorf("snapshot returned %v while waiting for the lock, want context.Canceled", err)
					}
				}
			}()
			if !tc.cancel {
				if err := receiveRefreshTest(t, done); err != nil {
					t.Fatalf("snapshot after lock release: %v", err)
				}
				receiveRefreshTest(t, deadlineRead)
			}
		})
	}
}

func TestImplementationSnapshotPathBounds(t *testing.T) {
	t.Parallel()
	var raw strings.Builder
	raw.WriteString(" M \tleading and trailing\n spaces \x00?? nested/credentials.PEM\x00")
	for i := 0; i < maxImplementationPaths; i++ {
		fmt.Fprintf(&raw, "?? %d.txt\x00", i)
	}
	var snapshot ImplementationSnapshot
	if err := snapshot.readPaths(raw.String(), false); err != nil {
		t.Fatal(err)
	}
	want := ImplementationPath{Status: " M", Name: "\tleading and trailing\n spaces "}
	if !snapshot.ProtectedOmitted || !snapshot.Overflow || len(snapshot.Paths) != maxImplementationPaths || snapshot.Paths[0] != want {
		t.Errorf("unexpected bounded inventory %+v", snapshot)
	}
}
