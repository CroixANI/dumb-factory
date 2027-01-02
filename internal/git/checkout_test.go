package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/hostcmd"
)

const checkoutSHA = "0123456789abcdef0123456789abcdef01234567"

type scriptedGit struct {
	mu      sync.Mutex
	calls   []string
	respond func(command string) (string, error)
}

func (s *scriptedGit) run(_ context.Context, _ string, args ...string) (string, error) {
	command := strings.Join(args, " ")
	s.mu.Lock()
	s.calls = append(s.calls, command)
	s.mu.Unlock()
	return s.respond(command)
}

func (s *scriptedGit) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

type checkoutState struct {
	ref        string
	status     string
	origin     string
	pushOrigin string
	sha        string
}

func cleanCheckout() checkoutState {
	return checkoutState{ref: "refs/heads/feat/x", origin: "https://github.com/o/r.git", sha: checkoutSHA}
}

func (st checkoutState) git() *scriptedGit {
	return &scriptedGit{respond: func(command string) (string, error) {
		switch {
		case strings.HasPrefix(command, "symbolic-ref"):
			if st.ref == "" {
				return "", errors.New("exit status 1")
			}
			return st.ref, nil
		case strings.HasPrefix(command, "status --porcelain"):
			return st.status, nil
		case strings.HasPrefix(command, "rev-parse"):
			return st.sha, nil
		case strings.HasPrefix(command, "remote get-url --push"):
			if st.pushOrigin != "" {
				return st.pushOrigin, nil
			}
			return st.origin, nil
		case strings.HasPrefix(command, "remote get-url"):
			return st.origin, nil
		}
		return "", fmt.Errorf("unexpected git command %q", command)
	}}
}

var originCommands = []string{
	"remote get-url --all origin",
	"remote get-url --push --all origin",
}

func TestVerifyCheckoutRunsExactCommandsInOrder(t *testing.T) {
	t.Parallel()
	g := cleanCheckout().git()
	co, err := NewChecker(g.run).VerifyCheckout(context.Background(), "/w", "o/r", "")
	if err != nil {
		t.Fatalf("VerifyCheckout: %v", err)
	}
	if co != (VerifiedCheckout{Branch: "feat/x", HeadSHA: checkoutSHA}) {
		t.Errorf("checkout = %+v", co)
	}
	want := append([]string{
		"symbolic-ref --quiet HEAD",
		"status --porcelain",
		"rev-parse --verify --end-of-options refs/heads/feat/x^{commit}",
	}, originCommands...)
	if got := g.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("commands = %q, want %q", got, want)
	}
}

func TestVerifyCheckoutRefusals(t *testing.T) {
	t.Parallel()
	with := func(mutate func(*checkoutState)) checkoutState {
		st := cleanCheckout()
		mutate(&st)
		return st
	}
	for _, tc := range []struct {
		name   string
		branch string
		repo   string
		state  checkoutState
		want   string
	}{
		{"wrong checkout", "feat/x", "o/r", with(func(s *checkoutState) { s.ref = "refs/heads/feat/y" }),
			`reported branch "feat/x" does not match checked-out branch "feat/y"`},
		{"refspec branch", "feat/x:refs/heads/main", "o/r", cleanCheckout(), "refusing reported branch"},
		{"forced refspec", "+feat/x", "o/r", cleanCheckout(), "refusing reported branch"},
		{"option branch", "--mirror", "o/r", cleanCheckout(), "looks like an option"},
		{"protected reported", "main", "o/r", cleanCheckout(), "is protected"},
		{"protected checkout", "", "o/r", with(func(s *checkoutState) { s.ref = "refs/heads/master" }), "refusing checked-out branch"},
		{"detached", "", "o/r", with(func(s *checkoutState) { s.ref = "" }), "refusing detached HEAD"},
		{"non-branch ref", "", "o/r", with(func(s *checkoutState) { s.ref = "refs/remotes/origin/x" }), "refusing checkout of non-branch ref"},
		{"dirty", "", "o/r", with(func(s *checkoutState) { s.status = "?? new.go" }), `uncommitted changes on branch "feat/x"`},
		{"foreign origin", "", "o/r", with(func(s *checkoutState) { s.origin = "https://github.com/evil/r.git" }),
			"origin fetch URL does not match configured repository o/r"},
		{"non-github origin", "", "o/r", with(func(s *checkoutState) { s.origin = "/tmp/mirror.git" }),
			"origin fetch URL must identify a repository on github.com"},
		{"foreign push URL", "", "o/r", with(func(s *checkoutState) { s.pushOrigin = "https://github.com/evil/r.git" }),
			"origin push URL does not match configured repository o/r"},
		{"second foreign URL", "", "o/r", with(func(s *checkoutState) {
			s.pushOrigin = "https://github.com/o/r\nhttps://github.com/evil/r"
		}), "origin push URL does not match configured repository o/r"},
		{"no origin URL", "", "o/r", with(func(s *checkoutState) { s.origin = "  " }), "origin has no fetch URL"},
		{"malformed head sha", "", "o/r", with(func(s *checkoutState) { s.sha = "deadbeef" }), `unexpected commit id "deadbeef" for branch "feat/x"`},
		{"upper-case head sha", "", "o/r", with(func(s *checkoutState) { s.sha = strings.ToUpper(checkoutSHA) }), "unexpected commit id"},
		{"invalid configured repo", "", "o", cleanCheckout(), `invalid repository "o", want owner/repo`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := tc.state.git()
			co, err := NewChecker(g.run).VerifyCheckout(context.Background(), "/w", tc.repo, tc.branch)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("VerifyCheckout = %+v, %v; want error containing %q", co, err, tc.want)
			}
			if co != (VerifiedCheckout{}) {
				t.Errorf("refused checkout = %+v, want zero value", co)
			}
			for _, c := range g.recorded() {
				if strings.HasPrefix(c, "push") || strings.HasPrefix(c, "fetch") {
					t.Errorf("verification must not write or use the network: %q", c)
				}
			}
		})
	}
}

func TestVerifyCheckoutDoesNotLeakOriginCredentials(t *testing.T) {
	t.Parallel()
	st := cleanCheckout()
	st.origin = "https://user:s3cret-token@github.com/evil/r.git"
	_, err := NewChecker(st.git().run).VerifyCheckout(context.Background(), "/w", "o/r", "")
	if err == nil || strings.Contains(err.Error(), "s3cret-token") {
		t.Fatalf("err = %v, want a refusal without the credential", err)
	}
}

func TestVerifyRepositoryRunsExactCommandsInOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	g := &scriptedGit{respond: func(command string) (string, error) {
		if command == "rev-parse --show-toplevel" {
			return root, nil
		}
		return "git@github.com:o/r.git", nil
	}}
	got, err := NewChecker(g.run).VerifyRepository(context.Background(), "", "o/r")
	if err != nil || got != root {
		t.Fatalf("VerifyRepository = %q, %v; want %q", got, err, root)
	}
	want := append([]string{"rev-parse --show-toplevel"}, originCommands...)
	if calls := g.recorded(); !reflect.DeepEqual(calls, want) {
		t.Errorf("commands = %q, want %q", calls, want)
	}
	if _, err := NewChecker(g.run).VerifyRepository(context.Background(), "", "bad"); err == nil {
		t.Error("an invalid repository was accepted")
	}
}

func TestVerifyRepositoryDiagnostics(t *testing.T) {
	const stderrMarker = "fixture git diagnostic"
	const relativeRoot = "relative-fixture-checkout"
	gitErr := errors.New(stderrMarker)
	timeoutErr := fmt.Errorf("%w: %w: %s", hostcmd.ErrTimeout, context.DeadlineExceeded, stderrMarker)
	root := t.TempDir()
	for _, tc := range []struct {
		name, command, output, want string
		gitErr, cause               error
	}{
		{name: "relative worktree root", command: "rev-parse --show-toplevel", output: relativeRoot, want: "missing absolute worktree root"},
		{name: "root error", command: "rev-parse --show-toplevel", gitErr: gitErr, want: "resolve Git worktree root"},
		{name: "fetch URL timeout", command: "remote get-url --all origin", gitErr: timeoutErr, want: "read origin fetch URLs", cause: context.DeadlineExceeded},
		{name: "push URL error", command: "remote get-url --push --all origin", gitErr: gitErr, want: "read origin push URLs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &scriptedGit{respond: func(command string) (string, error) {
				switch command {
				case tc.command:
					return tc.output, tc.gitErr
				case "rev-parse --show-toplevel":
					return root, nil
				default:
					return "https://github.com/o/r.git", nil
				}
			}}
			got, err := NewChecker(g.run).VerifyRepository(context.Background(), root, "o/r")
			if got != "" || err == nil || !strings.Contains(err.Error(), tc.want) ||
				strings.Contains(err.Error(), stderrMarker) || strings.Contains(err.Error(), relativeRoot) {
				t.Fatalf("VerifyRepository = %q, %v; want a redacted %q error", got, err, tc.want)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("error = %v; want cause %v", err, tc.cause)
			}
		})
	}
}

func TestVerifyRepositoryCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := VerifyRepository(ctx, t.TempDir(), "o/r"); !errors.Is(err, context.Canceled) {
		t.Errorf("VerifyRepository with canceled context: %v", err)
	}
}

func TestVerifyRepositoryReportsCancellationAfterOriginChecks(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	g := &scriptedGit{respond: func(command string) (string, error) {
		if command == "rev-parse --show-toplevel" {
			return root, nil
		}
		cancel()
		return "https://github.com/o/r.git", nil
	}}
	if got, err := NewChecker(g.run).VerifyRepository(ctx, root, "o/r"); !errors.Is(err, context.Canceled) {
		t.Errorf("VerifyRepository = %q, %v; want context.Canceled", got, err)
	}
}

func TestVerifyRepairCheckoutRunsExactCommandsInOrder(t *testing.T) {
	t.Parallel()
	old := strings.Repeat("a", 40)
	tip := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name string
		tip  string
		want []string
	}{
		{"unchanged tip", old, []string{
			"symbolic-ref --quiet HEAD",
			"rev-parse --verify --end-of-options refs/heads/feat/x^{commit}",
		}},
		{"descendant tip", tip, []string{
			"symbolic-ref --quiet HEAD",
			"rev-parse --verify --end-of-options refs/heads/feat/x^{commit}",
			"merge-base --is-ancestor " + old + " " + tip,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &scriptedGit{respond: func(command string) (string, error) {
				switch {
				case strings.HasPrefix(command, "symbolic-ref"):
					return "refs/heads/feat/x", nil
				case strings.HasPrefix(command, "rev-parse"):
					return tc.tip, nil
				case strings.HasPrefix(command, "merge-base"):
					return "", nil
				}
				return "https://github.com/o/r.git", nil
			}}
			if err := NewChecker(g.run).VerifyRepairCheckout(context.Background(), "/w", "o/r", "feat/x", old); err != nil {
				t.Fatalf("VerifyRepairCheckout: %v", err)
			}
			want := append(append([]string(nil), tc.want...), originCommands...)
			if got := g.recorded(); !reflect.DeepEqual(got, want) {
				t.Errorf("commands = %q, want %q", got, want)
			}
		})
	}
}

func TestCheckoutVerifiersAreIndependent(t *testing.T) {
	branches := []string{"feat/a", "feat/b", "feat/c", "feat/d"}
	shas := map[string]string{}
	for i, b := range branches {
		shas[b] = strings.Repeat(fmt.Sprintf("%x", i+1), 40)
	}
	fake := func(branch string) Runner {
		st := cleanCheckout()
		st.ref = BranchRef(branch)
		st.sha = shas[branch]
		return st.git().run
	}

	var wg sync.WaitGroup
	for _, b := range branches {
		shared := NewChecker(fake(b))
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(b string) {
				defer wg.Done()
				co, err := shared.VerifyCheckout(context.Background(), "/w", "o/r", "")
				if err != nil || co.Branch != b || co.HeadSHA != shas[b] {
					t.Errorf("%s: checkout = %+v, %v", b, co, err)
				}
			}(b)
		}
	}
	dirty := cleanCheckout()
	dirty.status = " M f.go"
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := NewChecker(dirty.git().run).VerifyCheckout(context.Background(), "/w", "o/r", ""); err == nil {
				t.Error("dirty checkout accepted")
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := NewChecker(cleanCheckout().git().run).VerifyCheckout(context.Background(), "/w", "o/r", ""); err != nil {
				t.Errorf("clean checkout: %v", err)
			}
		}()
	}
	wg.Wait()
}

func checkoutFixture(t *testing.T) string {
	t.Helper()
	gittest.Isolate(t)
	dir := t.TempDir()
	gittest.Git(t, dir, false, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gittest.CommitAll(t, dir, "init")
	gittest.Git(t, dir, false, "checkout", "-q", "-b", "feat/x")
	gittest.Git(t, dir, false, "remote", "add", "origin", "https://github.com/o/r.git")
	return dir
}

func TestVerifyCheckoutRealGit(t *testing.T) {
	t.Parallel()
	dir := checkoutFixture(t)
	ctx := context.Background()
	head := gittest.Git(t, dir, false, "rev-parse", "HEAD")

	co, err := VerifyCheckout(ctx, dir, "o/r", "")
	if err != nil {
		t.Fatalf("VerifyCheckout: %v", err)
	}
	if co.Branch != "feat/x" || co.HeadSHA != head {
		t.Errorf("checkout = %+v, want feat/x at %s", co, head)
	}
	if _, err := VerifyCheckout(ctx, dir, "o/r", "feat/y"); err == nil {
		t.Error("expected mismatch error")
	}
	if _, err := VerifyCheckout(ctx, dir, "evil/r", "feat/x"); err == nil {
		t.Error("expected origin mismatch error")
	}

	gittest.Git(t, dir, false, "remote", "set-url", "--push", "origin", "https://github.com/evil/r.git")
	if _, err := VerifyCheckout(ctx, dir, "o/r", "feat/x"); err == nil {
		t.Error("expected push URL mismatch error")
	}
	gittest.Git(t, dir, false, "remote", "set-url", "--push", "origin", "git@github.com:o/r.git")
	if _, err := VerifyCheckout(ctx, dir, "o/r", "feat/x"); err != nil {
		t.Errorf("ssh push URL for same repo: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyCheckout(ctx, dir, "o/r", "feat/x"); err == nil {
		t.Error("expected dirty error")
	}
	gittest.Git(t, dir, false, "checkout", "-q", "--", "f.txt")

	gittest.Git(t, dir, false, "checkout", "-q", "--detach")
	if _, err := VerifyCheckout(ctx, dir, "o/r", ""); err == nil {
		t.Error("expected detached error")
	}
	gittest.Git(t, dir, false, "checkout", "-q", "main")
	if _, err := VerifyCheckout(ctx, dir, "o/r", ""); err == nil {
		t.Error("expected protected branch error")
	}
}

func TestVerifyRepositoryRealGit(t *testing.T) {
	t.Parallel()
	dir := checkoutFixture(t)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyRepository(context.Background(), sub, "o/r")
	if err != nil {
		t.Fatalf("VerifyRepository: %v", err)
	}
	if gotReal, err := filepath.EvalSymlinks(got); err != nil || gotReal != want {
		t.Errorf("root = %q (%v), want %q", got, err, want)
	}
	if _, err := VerifyRepository(context.Background(), sub, "evil/r"); err == nil {
		t.Error("a foreign origin was accepted")
	}
}

func TestVerifyRepairCheckout(t *testing.T) {
	t.Parallel()
	const branch = "feat/issue-70-x"
	ctx := context.Background()
	setup := func(t *testing.T) gittest.TaskFixture {
		t.Helper()
		f := gittest.NewTaskFixture(t)
		gittest.Git(t, f.Dir, false, "remote", "add", "origin", "https://github.com/o/r.git")
		return f
	}

	t.Run("unchanged head", func(t *testing.T) {
		f := setup(t)
		if err := VerifyRepairCheckout(ctx, f.Dir, "o/r", branch, f.Head); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("merge in progress with partial edits", func(t *testing.T) {
		f := setup(t)
		gittest.Git(t, f.Dir, true, "merge", "--no-ff", "--no-edit", f.Main)
		if gittest.Git(t, f.Dir, false, "status", "--porcelain") == "" {
			t.Fatal("fixture has no merge in progress")
		}
		if _, err := VerifyCheckout(ctx, f.Dir, "o/r", branch); err == nil {
			t.Fatal("VerifyCheckout accepted a dirty worktree")
		}
		if err := VerifyRepairCheckout(ctx, f.Dir, "o/r", branch, f.Head); err != nil {
			t.Fatalf("merge in progress refused: %v", err)
		}
	})
	t.Run("merge already committed", func(t *testing.T) {
		f := setup(t)
		f.Resolve(t, gittest.Tasks("3.5", "3.6"))
		if err := VerifyRepairCheckout(ctx, f.Dir, "o/r", branch, f.Head); err != nil {
			t.Fatalf("committed merge refused: %v", err)
		}
	})
	t.Run("branch moved off the published head", func(t *testing.T) {
		f := setup(t)
		gittest.Git(t, f.Dir, false, "reset", "-q", "--hard", f.Main)
		if err := VerifyRepairCheckout(ctx, f.Dir, "o/r", branch, f.Head); err == nil {
			t.Fatal("a branch that no longer contains the published head was accepted")
		}
	})
	t.Run("different branch", func(t *testing.T) {
		f := setup(t)
		gittest.Git(t, f.Dir, false, "checkout", "-q", "-b", "feat/other")
		if err := VerifyRepairCheckout(ctx, f.Dir, "o/r", branch, f.Head); err == nil {
			t.Fatal("another checked-out branch was accepted")
		}
	})
	t.Run("detached HEAD", func(t *testing.T) {
		f := setup(t)
		gittest.Git(t, f.Dir, false, "checkout", "-q", "--detach")
		if err := VerifyRepairCheckout(ctx, f.Dir, "o/r", branch, f.Head); err == nil {
			t.Fatal("a detached HEAD was accepted")
		}
	})
	t.Run("foreign origin", func(t *testing.T) {
		f := setup(t)
		if err := VerifyRepairCheckout(ctx, f.Dir, "other/repo", branch, f.Head); err == nil {
			t.Fatal("an origin that is not the configured repository was accepted")
		}
	})
	t.Run("invalid inputs", func(t *testing.T) {
		f := setup(t)
		if err := VerifyRepairCheckout(ctx, f.Dir, "o/r", "main", f.Head); err == nil {
			t.Error("a protected branch was accepted")
		}
		if err := VerifyRepairCheckout(ctx, f.Dir, "o/r", branch, "not-a-sha"); err == nil {
			t.Error("an invalid head was accepted")
		}
		if err := VerifyRepairCheckout(ctx, f.Dir, "bad", branch, f.Head); err == nil {
			t.Error("an invalid repository was accepted")
		}
	})
}

func TestOriginRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, origin, push, want, wantErr string
	}{
		{name: "one repository", origin: "https://github.com/o/r.git", push: "git@github.com:O/R.git", want: "O/R"},
		{name: "two fetch URLs", origin: "https://github.com/o/r.git\nhttps://github.com/o/other.git", wantErr: "origin names both o/r and o/other"},
		{name: "other push URL", origin: "https://github.com/o/r.git", push: "https://github.com/fork/r.git", wantErr: "origin names both o/r and fork/r"},
		{name: "other host", origin: "https://user:token@example.com/o/r.git", wantErr: "must identify a repository on github.com"},
		{name: "no URL", wantErr: "origin has no fetch URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			g := &scriptedGit{respond: func(command string) (string, error) {
				if command == "rev-parse --show-toplevel" {
					return root, nil
				}
				if strings.Contains(command, "--push") && tc.push != "" {
					return tc.push, nil
				}
				return tc.origin, nil
			}}
			got, err := NewChecker(g.run).OriginRepository(context.Background(), "")
			if got != tc.want || (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("OriginRepository = %q, %v", got, err)
			}
			if err != nil && strings.Contains(err.Error(), "token") {
				t.Fatalf("leaked a credential: %v", err)
			}
		})
	}
	gittest.Isolate(t)
	if _, err := OriginRepository(context.Background(), t.TempDir()); err == nil {
		t.Fatal("resolved a repository outside a checkout")
	}
	checkout, bare := t.TempDir(), t.TempDir()
	gittest.Git(t, checkout, false, "init", "-q")
	gittest.Git(t, bare, false, "init", "-q", "--bare")
	for _, dir := range []string{checkout, bare} {
		gittest.Git(t, dir, false, "remote", "add", "origin", "https://github.com/o/r.git")
	}
	nested := filepath.Join(checkout, "nested")
	if err := os.Mkdir(nested, 0o750); err != nil {
		t.Fatal(err)
	}
	if got, err := OriginRepository(context.Background(), nested); err != nil || got != "o/r" {
		t.Fatalf("OriginRepository below a checkout = %q, %v", got, err)
	}
	for _, dir := range []string{bare, filepath.Join(checkout, ".git")} {
		if got, err := OriginRepository(context.Background(), dir); err == nil {
			t.Fatalf("OriginRepository without a working tree = %q", got)
		}
	}
}

func TestOriginRepositoryKeepsTrailingSpaceInCheckoutPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows paths cannot end with a space")
	}
	gittest.Isolate(t)
	parent := t.TempDir()
	checkouts := map[string]string{"web": "o/plain", "web ": "o/spaced"}
	for name, repo := range checkouts {
		dir := filepath.Join(parent, name)
		if err := os.Mkdir(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		gittest.Git(t, dir, false, "init", "-q")
		gittest.Git(t, dir, false, "remote", "add", "origin", "https://github.com/"+repo+".git")
	}
	for name, want := range checkouts {
		if got, err := OriginRepository(context.Background(), filepath.Join(parent, name)); err != nil || got != want {
			t.Errorf("OriginRepository in %q = %q, %v, want %q", name, got, err, want)
		}
	}
}
