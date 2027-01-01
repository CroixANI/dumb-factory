package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
)

func attemptRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, DirPerm); err != nil {
		t.Fatal(err)
	}
	return root
}

func reviewScope() AttemptScope {
	return AttemptScope{Repository: "owner/repo", Issue: 1, Run: "run-1", Role: "reviewer", Round: 1, Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40)}
}

func newTestAttempt(t *testing.T, root string, scope AttemptScope) *Attempt {
	t.Helper()
	a, err := NewAttempt(root, scope)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func attemptApproval(summary string) json.RawMessage {
	data, err := json.Marshal(runner.ReviewResult{Verdict: "approve", Summary: summary, Comments: []runner.ReviewComment{}})
	if err != nil {
		panic(err)
	}
	return data
}

func TestAttemptParallelPublishers(t *testing.T) {
	scope := reviewScope()
	a := newTestAttempt(t, attemptRoot(t), scope)
	if err := a.submit([]byte(`{"status":"success","prUrl":null,"summary":"wrong role"}`)); err == nil {
		t.Fatal("accepted coder")
	}
	type outcome struct {
		summary string
		err     error
	}
	const count = 16
	results := make(chan outcome, count)
	start := make(chan struct{})
	for i := 0; i < count; i++ {
		publish, err := OpenSubmissionEndpoint(a.Dir(), a.ID(), scope)
		if err != nil {
			t.Fatal(err)
		}
		go func(summary string) {
			<-start
			results <- outcome{summary, publish.Submit(attemptApproval(summary))}
		}(fmt.Sprint(i))
	}
	close(start)
	var winner string
	for i := 0; i < count; i++ {
		got := <-results
		if got.err == nil {
			if winner != "" {
				t.Fatal("multiple winners")
			}
			winner = got.summary
		} else if !errors.Is(got.err, os.ErrExist) {
			t.Fatal(got.err)
		}
	}
	if winner == "" {
		t.Fatal("no successful submission")
	}
	if err := os.Remove(filepath.Join(a.Dir(), attemptStage)); err != nil {
		t.Fatal(err)
	}
	if err := a.submit(attemptApproval("later")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate publication: %v", err)
	}
	got, err := a.Consume()
	if err != nil || got.Review == nil || got.Review.Summary != winner {
		t.Fatalf("result %+v, %v; winner %s", got, err, winner)
	}
	if _, err := os.Stat(a.Dir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("attempt directory survived")
	}
}

func TestAttemptRepositoryAndRetryIsolation(t *testing.T) {
	scope := reviewScope()
	root := attemptRoot(t)
	checkout := filepath.Join(root, "worktrees", "issue-1")
	if err := os.MkdirAll(checkout, DirPerm); err != nil {
		t.Fatal(err)
	}
	old := newTestAttempt(t, root, scope)
	retry := newTestAttempt(t, root, scope)
	otherScope := scope
	otherScope.Repository = "another/repo"
	other := newTestAttempt(t, attemptRoot(t), otherScope)
	if retry.Dir() == old.Dir() || retry.ID() == old.ID() || other.ID() == retry.ID() || filepath.Dir(retry.Dir()) != root {
		t.Fatal("attempt paths not isolated")
	}
	if _, err := OpenSubmissionEndpoint(retry.Dir(), old.ID(), scope); err == nil {
		t.Fatal("accepted stale attempt ID")
	}
	for _, change := range []func(*AttemptScope){
		func(s *AttemptScope) { s.Repository = otherScope.Repository }, func(s *AttemptScope) { s.Issue++ }, func(s *AttemptScope) { s.Run = "run-2" },
		func(s *AttemptScope) { s.Role = "coder"; s.Round = 0; s.Base = ""; s.Head = "" }, func(s *AttemptScope) { s.Round++ },
		func(s *AttemptScope) { s.Head = s.Base }, func(s *AttemptScope) { s.Base = s.Head },
	} {
		wrong := scope
		change(&wrong)
		if _, err := OpenSubmissionEndpoint(old.Dir(), old.ID(), wrong); err == nil {
			t.Fatalf("accepted mismatched scope %+v", wrong)
		}
	}
	late, err := OpenSubmissionEndpoint(old.Dir(), old.ID(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := late.Submit(attemptApproval("first")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(old.Dir(), attemptResult))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []*Attempt{retry, other} {
		if err := os.WriteFile(filepath.Join(a.Dir(), attemptResult), data, FilePerm); err != nil {
			t.Fatal(err)
		}
		if got, err := a.Consume(); err == nil || got.Review != nil {
			t.Fatal("adopted stale result")
		}
	}
	if _, err := old.Consume(); err != nil {
		t.Fatal(err)
	}
	if err := late.Submit(attemptApproval("late")); err == nil {
		t.Fatal("late write succeeded")
	}
	if _, err := os.Stat(checkout); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptConsumptionRevalidates(t *testing.T) {
	scope := AttemptScope{Repository: "owner/repo", Issue: 1, Run: "run", Role: "coder"}
	for _, tc := range []string{"valid", "schema", "version", "oversize", "missing", "staging only", "cleanup"} {
		t.Run(tc, func(t *testing.T) {
			a := newTestAttempt(t, attemptRoot(t), scope)
			if tc != "missing" && tc != "staging only" {
				err := a.submit([]byte(`{"status":"success","prUrl":null,"summary":"done"}`))
				if err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(a.Dir(), attemptResult)
			switch tc {
			case "schema", "version":
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				from, to := `"success"`, `"invalid"`
				if tc == "version" {
					from, to = `"version":1`, `"version":9`
				}
				if err := os.WriteFile(path, bytes.Replace(data, []byte(from), []byte(to), 1), FilePerm); err != nil {
					t.Fatal(err)
				}
			case "staging only":
				if err := a.writeExclusive(attemptStage, []byte(`{"identity":`)); err != nil {
					t.Fatal(err)
				}
			case "oversize":
				if err := os.Truncate(path, maxAttemptRecord+1); err != nil {
					t.Fatal(err)
				}
			case "cleanup":
				if err := os.Mkdir(filepath.Join(a.Dir(), "unexpected"), DirPerm); err != nil {
					t.Fatal(err)
				}
			}
			got, err := a.Consume()
			if tc == "valid" {
				if err != nil || got.Coder == nil || got.Coder.Summary != "done" {
					t.Fatalf("invalid result %+v, %v", got, err)
				}
			} else if err == nil || got.Coder != nil {
				t.Fatal("accepted invalid attempt")
			}
			if tc == "cleanup" {
				if _, err := os.Stat(filepath.Join(a.Dir(), "unexpected")); err != nil {
					t.Fatal("cleanup removed unknown state")
				}
			}
		})
	}
}

func TestAttemptRevocationEndsSubmissionAuthority(t *testing.T) {
	root := attemptRoot(t)
	scope := reviewScope()
	a := newTestAttempt(t, root, scope)
	endpoint, err := OpenSubmissionEndpoint(a.Dir(), a.ID(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := endpoint.Submit(attemptApproval("before")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := a.Revoke(); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
	}
	if _, err := OpenSubmissionEndpoint(a.Dir(), a.ID(), scope); err == nil {
		t.Error("a revoked attempt accepted a new endpoint")
	}
	if _, err := a.CheckPublished(); err == nil {
		t.Error("a revoked attempt reported its result")
	}
	if got, err := a.Consume(); err == nil || got.Review != nil {
		t.Fatalf("Consume = %+v, %v; want a revoked attempt", got, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("runtime root entries = %v, %v; want none", entries, err)
	}
}

func TestAttemptRevocationPreservesAReplacedBinding(t *testing.T) {
	for name, replace := range map[string]func(t *testing.T, path string){
		"empty directory": func(t *testing.T, path string) {
			if err := os.Mkdir(path, DirPerm); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, path string) {
			if err := os.Symlink(filepath.Join(filepath.Dir(path), "elsewhere"), path); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		},
		"public file": func(t *testing.T, path string) {
			if runtime.GOOS == "windows" {
				t.Skip("file modes are not private on Windows")
			}
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newTestAttempt(t, attemptRoot(t), reviewScope())
			binding := filepath.Join(a.Dir(), attemptConfig)
			if err := os.Remove(binding); err != nil {
				t.Fatal(err)
			}
			replace(t, binding)
			if err := a.Revoke(); err == nil {
				t.Error("Revoke removed a replaced binding")
			}
			if err := a.Cleanup(); err == nil {
				t.Error("Cleanup removed a replaced binding")
			}
			if _, err := os.Lstat(binding); err != nil {
				t.Errorf("replaced binding: %v, want it preserved", err)
			}
		})
	}
}

func TestAttemptRefusesUnsafePaths(t *testing.T) {
	root := attemptRoot(t)
	scope := reviewScope()
	if _, err := NewAttempt(".", scope); err == nil {
		t.Fatal("accepted relative root")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(root, 0755); err != nil {
			t.Fatal(err)
		}
		if _, err := NewAttempt(root, scope); err == nil {
			t.Fatal("accepted public root")
		}
		if err := os.Chmod(root, DirPerm); err != nil {
			t.Fatal(err)
		}
	}
	a := newTestAttempt(t, root, scope)
	sibling := newTestAttempt(t, root, scope)
	old := a.Dir() + "-old"
	if err := os.Rename(a.Dir(), old); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sibling.Dir(), a.Dir()); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if err := a.Cleanup(); err == nil {
		t.Fatal("cleanup followed redirected directory")
	}
	if _, err := NewAttempt(a.Dir(), scope); err == nil {
		t.Fatal("accepted redirected root")
	}
	if err := sibling.submit(attemptApproval("intact")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.Dir()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, a.Dir()); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(sibling.Dir(), attemptResult)
	if err := os.Symlink(target, filepath.Join(a.Dir(), attemptResult)); err != nil {
		t.Fatal(err)
	}
	if err := a.submit(attemptApproval("overwrite")); err == nil {
		t.Fatal("replaced symlink")
	}
	if got, err := a.Consume(); err == nil || got.Review != nil {
		t.Fatal("consumed redirected record")
	}
	got, err := sibling.Consume()
	if err != nil || got.Review.Summary != "intact" {
		t.Fatalf("damaged sibling: %+v %v", got, err)
	}
}
