package gitobject

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/openspec"
)

var testLimits = Limits{TreeEntries: 8, TreeBytes: 1 << 10, TotalTreeBytes: 1 << 12, BlobBytes: 4, TotalBlobBytes: 6}

func readObjects(t *testing.T, r repository, limits Limits, read func(*Objects) error) error {
	t.Helper()
	return Read(context.Background(), r.dir, limits, read)
}

func TestObjectsReadCommitsTreesAndBlobs(t *testing.T) {
	r := newRepository(t, "sha1")
	blob := r.blob("abc")
	tree := r.tree(rawEntry{"100644", "a.md", blob}, rawEntry{"40000", "sub", r.tree(rawEntry{"100755", "b", blob})})
	first := r.commit(tree)
	second := r.commit(tree, first)
	merge := r.commit(tree, first, second)
	err := readObjects(t, r, testLimits, func(objects *Objects) error {
		commit, err := objects.Commit(merge)
		if err != nil {
			return err
		}
		if want := (Commit{Tree: tree, Parents: []string{first, second}}); !reflect.DeepEqual(commit, want) {
			t.Errorf("commit %+v, want %+v", commit, want)
		}
		root, err := objects.Commit(first)
		if err != nil || root.Parents != nil {
			t.Errorf("root commit %+v: %v", root, err)
		}
		entries, err := objects.Tree(tree)
		if err != nil {
			return err
		}
		if len(entries) != 2 || entries[0] != (Entry{Name: "a.md", Mode: "100644", ID: blob}) || entries[1].Mode != treeMode || entries[1].Name != "sub" {
			t.Errorf("entries %+v", entries)
		}
		content, err := objects.Blob(blob)
		if err != nil || string(content) != "abc" {
			t.Errorf("blob %q: %v", content, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestObjectsContinueAfterUnavailableObjects(t *testing.T) {
	r := newRepository(t, "sha1")
	blob := r.blob("abc")
	malformed := r.git([]byte("100644 truncated\x00abc"), "hash-object", "-t", "tree", "-w", "--literally", "--stdin")
	badMode := r.tree(rawEntry{"10064x", "a.md", blob})
	limits := testLimits
	limits.TotalBlobBytes = 1 << 10
	err := readObjects(t, r, limits, func(objects *Objects) error {
		for name, read := range map[string]func() error{
			"missing blob":   func() error { _, err := objects.Blob(r.missingID()); return err },
			"missing tree":   func() error { _, err := objects.Tree(r.missingID()); return err },
			"blob as tree":   func() error { _, err := objects.Tree(blob); return err },
			"blob as commit": func() error { _, err := objects.Commit(blob); return err },
			"truncated tree": func() error { _, err := objects.Tree(malformed); return err },
			"bad mode":       func() error { _, err := objects.Tree(badMode); return err },
		} {
			if err := read(); !errors.Is(err, ErrUnavailable) {
				t.Errorf("%s: error %v, want %v", name, err, ErrUnavailable)
			}
			if content, err := objects.Blob(blob); err != nil || string(content) != "abc" {
				t.Errorf("after %s: blob %q: %v", name, content, err)
			}
		}
		if _, err := objects.Blob("HEAD"); !errors.Is(err, ErrReadFailed) {
			t.Errorf("ref name error %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestObjectsStopAtLimitsBeforeReadingContent(t *testing.T) {
	r := newRepository(t, "sha1")
	small, full, large := r.blob("a"), r.blob("abcd"), r.blob("abcde")
	var names []rawEntry
	for i := 0; i <= testLimits.TreeEntries; i++ {
		names = append(names, rawEntry{"100644", strings.Repeat("n", i+1), small})
	}
	wide := r.tree(names...)
	for _, tc := range []struct {
		name    string
		limits  Limits
		read    func(*Objects) error
		stopped bool
	}{
		{"blob bytes", testLimits, func(objects *Objects) error { _, err := objects.Blob(large); return err }, true},
		{"total blob bytes", testLimits, func(objects *Objects) error {
			if _, err := objects.Blob(full); err != nil {
				return err
			}
			_, err := objects.Blob(full)
			return err
		}, true},
		{"tree entries", testLimits, func(objects *Objects) error { _, err := objects.Tree(wide); return err }, false},
		{"tree bytes", Limits{TreeEntries: 64, TreeBytes: 16, TotalTreeBytes: 1 << 12, BlobBytes: 4, TotalBlobBytes: 6}, func(objects *Objects) error { _, err := objects.Tree(wide); return err }, true},
		{"total tree bytes", Limits{TreeEntries: 64, TreeBytes: 1 << 10, TotalTreeBytes: 300, BlobBytes: 4, TotalBlobBytes: 6}, func(objects *Objects) error {
			if _, err := objects.Tree(wide); err != nil {
				return err
			}
			_, err := objects.Tree(wide)
			return err
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := readObjects(t, r, tc.limits, func(objects *Objects) error {
				if err := tc.read(objects); !errors.Is(err, ErrLimit) {
					t.Errorf("error %v, want %v", err, ErrLimit)
				}
				_, err := objects.Blob(small)
				if stopped := errors.Is(err, ErrLimit); stopped != tc.stopped {
					t.Errorf("read after the limit: %v", err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestObjectsChargeTheRequestedKindForMismatchedObjects(t *testing.T) {
	r := newRepository(t, "sha1")
	small := r.blob("a")
	tree := r.tree(rawEntry{"100644", "a.md", small})
	commit := r.commit(tree)
	size, err := strconv.Atoi(r.git(nil, "cat-file", "-s", commit))
	if err != nil {
		t.Fatal(err)
	}
	blobBudget := Limits{TreeEntries: 8, TreeBytes: 1 << 10, TotalTreeBytes: 1 << 12, BlobBytes: size, TotalBlobBytes: size}
	err = readObjects(t, r, blobBudget, func(objects *Objects) error {
		if _, err := objects.Blob(commit); !errors.Is(err, ErrUnavailable) {
			t.Errorf("commit read as a blob: %v, want %v", err, ErrUnavailable)
		}
		if _, err := objects.Blob(small); !errors.Is(err, ErrLimit) {
			t.Errorf("blob after the budget was spent: %v, want %v", err, ErrLimit)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	noBudget := Limits{TreeEntries: 8, TreeBytes: 1 << 10}
	err = readObjects(t, r, noBudget, func(objects *Objects) error {
		if _, err := objects.Commit(small); !errors.Is(err, ErrUnavailable) {
			t.Errorf("blob read as a commit: %v, want %v", err, ErrUnavailable)
		}
		if _, err := objects.Commit(tree); !errors.Is(err, ErrUnavailable) {
			t.Errorf("tree read as a commit: %v, want %v", err, ErrUnavailable)
		}
		if got, err := objects.Commit(commit); err != nil || got.Tree != tree {
			t.Errorf("commit after mismatches %+v: %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadWrapsCommandFailures(t *testing.T) {
	gittest.Isolate(t)
	called := false
	err := Read(context.Background(), filepath.Join(t.TempDir(), "missing"), testLimits, func(*Objects) error { called = true; return nil })
	if !errors.Is(err, ErrReadFailed) || called {
		t.Fatalf("missing repository: called %v, error %v, want %v", called, err, ErrReadFailed)
	}
}

func TestReadRejectsOversizedHeaders(t *testing.T) {
	gittest.Isolate(t)
	installGit(t, "long-header")
	err := Read(context.Background(), t.TempDir(), testLimits, func(objects *Objects) error {
		_, err := objects.Blob(strings.Repeat("a", 40))
		return err
	})
	if !errors.Is(err, ErrReadFailed) {
		t.Fatalf("error %v, want %v", err, ErrReadFailed)
	}
}

func TestReadObservesCancellation(t *testing.T) {
	r := newRepository(t, "sha1")
	blob := r.blob("abc")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	if err := Read(ctx, r.dir, testLimits, func(*Objects) error { called = true; return nil }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("cancelled before start: called %v, error %v", called, err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	err := Read(ctx, r.dir, testLimits, func(objects *Objects) error {
		if _, err := objects.Blob(blob); err != nil {
			return err
		}
		cancel()
		_, err := objects.Blob(blob)
		return err
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrReadFailed) {
		t.Fatalf("cancelled during reads: %v", err)
	}

	installGit(t, "hang")
	ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stop()
	started := time.Now()
	err = Read(ctx, r.dir, testLimits, func(objects *Objects) error {
		_, err := objects.Blob(blob)
		return err
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hung reader: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("hung reader stopped after %s", elapsed)
	}
}

func TestLocalEnvDisablesLazyFetchAndRepositoryOverrides(t *testing.T) {
	env := localEnv([]string{"PATH=/bin", "GIT_DIR=/elsewhere", "git_object_directory=/objects", "GIT_NO_LAZY_FETCH=0", "GIT_ALLOW_PROTOCOL=file:https", "GIT_CONFIG_NOSYSTEM=1", "HOME=/home"})
	want := []string{"PATH=/bin", "GIT_CONFIG_NOSYSTEM=1", "HOME=/home", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("env %q, want %q", env, want)
	}
	if slices.Contains(readArgs, "--no-lazy-fetch") {
		t.Fatalf("arguments %q need a recent Git", readArgs)
	}
}

func TestReadDoesNotFetchMissingObjects(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "current git"
		if legacy {
			name = "git without no-lazy-fetch"
		}
		t.Run(name, func(t *testing.T) {
			origin := newRepository(t, "sha1")
			gittest.WriteFile(t, origin.dir, "openspec/changes/demo/tasks.md", "# Tasks\n")
			commit := gittest.CommitAll(t, origin.dir, "fixture")
			origin.git(nil, "config", "uploadpack.allowFilter", "true")
			origin.git(nil, "config", "uploadpack.allowAnySHA1InWant", "true")
			clone := repository{t: t, dir: filepath.Join(t.TempDir(), "clone")}
			gittest.Git(t, "", false, "clone", "-q", "--no-local", "--filter=blob:none", "--no-checkout", origin.dir, clone.dir)
			blob := clone.git(nil, "rev-parse", commit+":openspec/changes/demo/tasks.md")
			t.Setenv("GIT_NO_LAZY_FETCH", "0")
			t.Setenv("GIT_ALLOW_PROTOCOL", "file")
			path := os.Getenv("PATH")
			calls := filepath.Join(t.TempDir(), "calls")
			if legacy {
				installGit(t, "legacy-git", calls)
			}
			snapshot, err := CollectArchiveSnapshot(context.Background(), clone.dir, ArchiveSnapshotRequest{Commit: commit, Date: archiveDate, Changes: []string{"demo"}})
			t.Setenv("PATH", path)
			if legacy || !gitSupportsNoLazyFetch() {
				if !errors.Is(err, ErrReadFailed) {
					t.Fatalf("blocked lazy fetch error %v, want %v", err, ErrReadFailed)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if file, _ := snapshot.File("openspec/changes/demo/tasks.md"); file.Presence != openspec.PresenceUnavailable {
				t.Fatalf("partial clone blob %+v", file)
			}
			if legacy {
				recorded, err := os.ReadFile(calls)
				if err != nil || !strings.Contains(string(recorded), "cat-file --batch") {
					t.Fatalf("legacy Git calls %q: %v", recorded, err)
				}
			}
			if missing := clone.git(nil, "rev-list", "--objects", "--missing=print", commit); !strings.Contains(missing, "?"+blob) {
				t.Fatalf("blob %s was fetched: %s", blob, missing)
			}
			if content := clone.git(nil, "cat-file", "blob", blob); content != "# Tasks" {
				t.Fatalf("lazy fetch control read %q", content)
			}
		})
	}
}
