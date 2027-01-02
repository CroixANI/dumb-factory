package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
)

const movedRefMessage = "exit status 1: error: cannot lock ref 'refs/remotes/origin/main': is at 6a5afb4 but expected 5fcace0 (unable to update local ref)"

type fetchScript struct {
	failures []error
	fetches  int
	delays   []time.Duration
}

func (s *fetchScript) run(_ context.Context, _ string, args ...string) (string, error) {
	if args[0] != "fetch" {
		return "abc", nil
	}
	s.fetches++
	if s.fetches <= len(s.failures) {
		return "", s.failures[s.fetches-1]
	}
	return "", nil
}

func (s *fetchScript) wait(_ context.Context, delay time.Duration) error {
	s.delays = append(s.delays, delay)
	return nil
}

func scriptedFetches(t *testing.T, s *fetchScript) map[string]func(context.Context) error {
	t.Helper()
	m := newTestManager(t, t.TempDir())
	m.runGit, m.wait = s.run, s.wait
	return map[string]func(context.Context) error{
		"main": func(ctx context.Context) error {
			return fetchOriginMain(ctx, m.runGit, m.wait, m.repoDir)
		},
		"branch": func(ctx context.Context) error {
			_, err := m.fetchBranchLocked(ctx, "topic")
			return err
		},
	}
}

func repeated[T any](value T, n int) []T {
	out := make([]T, n)
	for i := range out {
		out[i] = value
	}
	return out
}

func TestFetchRetriesTrackingRefContention(t *testing.T) {
	t.Parallel()
	messages := map[string]string{
		"moved":          movedRefMessage,
		"locked":         "error: cannot lock ref 'refs/remotes/origin/main': Unable to create '/it's/main.lock': File exists.",
		"created":        "error: cannot lock ref 'refs/remotes/origin/topic': reference already exists",
		"deleted":        "error: cannot lock ref 'refs/remotes/origin/topic': reference is missing but expected 5fcace0",
		"unresolved":     "error: cannot lock ref 'refs/remotes/origin/main': unable to resolve reference 'refs/remotes/origin/main'",
		"unresolved mid": "error: cannot lock ref 'refs/remotes/origin/topic': unable to resolve reference 'refs/remotes/origin/topic'\n ! 5fcace0..6a5afb4  topic -> origin/topic  (unable to update local ref)",
		"batched":        "error: fetching ref refs/remotes/origin/main failed: incorrect old value provided",
		"reftable locks": "error: cannot lock references",
	}
	for name, message := range messages {
		for _, kind := range []string{"main", "branch"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				s := &fetchScript{failures: repeated(errors.New(message), fetchAttempts-1)}
				if err := scriptedFetches(t, s)[kind](context.Background()); err != nil {
					t.Fatal(err)
				}
				want := repeated(fetchRetryDelay, fetchAttempts-1)
				if s.fetches != fetchAttempts || !slices.Equal(s.delays, want) {
					t.Fatalf("fetches = %d, delays = %v", s.fetches, s.delays)
				}
			})
		}
	}
}

func TestFetchReturnsLastErrorAfterAllAttempts(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"main", "branch"} {
		t.Run(kind, func(t *testing.T) {
			last := errors.New(movedRefMessage + " last")
			s := &fetchScript{failures: append(repeated(errors.New(movedRefMessage), fetchAttempts-1), last)}
			err := scriptedFetches(t, s)[kind](context.Background())
			if !errors.Is(err, last) || s.fetches != fetchAttempts || len(s.delays) != fetchAttempts-1 {
				t.Fatalf("err = %v, fetches = %d, delays = %v", err, s.fetches, s.delays)
			}
			if kind == "branch" && !strings.HasPrefix(err.Error(), "git fetch origin main +refs/heads/topic:") {
				t.Fatalf("err = %q, want the fetch named", err)
			}
		})
	}
}

func TestFetchDoesNotRetryOtherErrors(t *testing.T) {
	t.Parallel()
	messages := []string{
		"fatal: Authentication failed for 'https://github.com/o/r.git/'",
		"fatal: 'origin' does not appear to be a git repository",
		"error: cannot lock ref 'refs/remotes/origin/main': Unable to create '/r/main.lock': Permission denied",
		"error: cannot lock ref 'refs/remotes/origin/a/b': 'refs/remotes/origin/a' exists; cannot create 'refs/remotes/origin/a/b'",
		"error: cannot lock ref 'refs/remotes/origin/main': unable to resolve reference 'refs/remotes/origin/main': reference broken",
		"error: cannot lock ref 'refs/heads/main': is at 6a5afb4 but expected 5fcace0",
	}
	for _, message := range messages {
		for _, kind := range []string{"main", "branch"} {
			t.Run(kind+"/"+message, func(t *testing.T) {
				cause := errors.New(message)
				s := &fetchScript{failures: repeated(cause, fetchAttempts)}
				err := scriptedFetches(t, s)[kind](context.Background())
				if !errors.Is(err, cause) || s.fetches != 1 || len(s.delays) != 0 {
					t.Fatalf("err = %v, fetches = %d, delays = %v", err, s.fetches, s.delays)
				}
			})
		}
	}
}

func TestFetchCancellationStopsDelay(t *testing.T) {
	for _, kind := range []string{"main", "branch"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fetches := 0
			m := newTestManager(t, t.TempDir())
			m.runGit = func(context.Context, string, ...string) (string, error) {
				fetches++
				return "", errors.New(movedRefMessage)
			}
			m.wait = func(ctx context.Context, _ time.Duration) error {
				cancel()
				return waitContext(ctx, time.Hour)
			}
			var err error
			if kind == "main" {
				_, err = m.RefreshMain(ctx, m.repoDir, nil)
			} else {
				_, err = m.fetchBranchLocked(ctx, "topic")
			}
			if !errors.Is(err, context.Canceled) || fetches != 1 || !strings.HasPrefix(err.Error(), "git fetch origin main") {
				t.Fatalf("err = %v, fetches = %d", err, fetches)
			}
		})
	}
}

func TestRefreshMainRetriesRealLockedTrackingRef(t *testing.T) {
	t.Setenv("GIT_DEFAULT_REF_FORMAT", "files")
	clone, remote := gittest.NewOriginClone(t)
	advanced := gittest.AdvanceOrigin(t, remote)
	lock := filepath.Join(clone, ".git", filepath.FromSlash(originMainRef)+".lock")
	if err := os.MkdirAll(filepath.Dir(lock), dirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANGUAGE", "de")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	m := newTestManager(t, clone)
	waits := 0
	m.wait = func(context.Context, time.Duration) error {
		waits++
		if _, err := os.Stat(lock); err != nil {
			return err
		}
		return os.Remove(lock)
	}

	sha, err := m.RefreshMain(context.Background(), clone, nil)
	if err != nil || sha != advanced || waits != 1 {
		t.Fatalf("refresh = %q, %v after %d waits; want %s after 1", sha, err, waits, advanced)
	}
}
