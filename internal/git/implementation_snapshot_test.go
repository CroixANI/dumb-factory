package git

import (
	"context"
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

func TestImplementationSnapshotPathBounds(t *testing.T) {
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
