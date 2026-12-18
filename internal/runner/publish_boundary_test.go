package runner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dumb-factory/internal/hostcmd"
)

func TestPublishPRLostCreateResponse(t *testing.T) {
	lost := errors.New("response lost")
	for _, tc := range []struct {
		name string
		out  string
		err  error
	}{
		{name: "lost response", err: lost},
		{name: "successful response without URL", out: "created"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git := cleanGit("1")
			gh := &fakeRunner{respond: func(_ []string) (string, error) {
				if len(pushCalls(git)) != 1 {
					t.Fatalf("PR creation before successful push: %v", git.calls)
				}
				return tc.out, tc.err
			}}
			installFakes(t, gh, git)
			url, err := PublishPR(context.Background(), PublishOptions{
				Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
				Milestone: "m1", Title: "t", Body: "b", CoderProvider: "claude",
			})
			if url != "" || err == nil {
				t.Fatalf("PublishPR = %q, %v; want error without URL", url, err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if tc.err == nil && !strings.Contains(err.Error(), "gh pr create returned unexpected output") {
				t.Fatalf("error = %v, want unexpected output", err)
			}
			if len(pushCalls(git)) != 1 || len(gh.calls) != 1 || !hasArgs(gh.calls[0], "pr", "create") {
				t.Fatalf("expected one push and one create without labeling: git=%v gh=%v", git.calls, gh.calls)
			}
		})
	}
}

func TestPublishPRRejectsForeignPushDestination(t *testing.T) {
	st := cleanState("1")
	st.pushOrigin = "https://github.com/other/repo.git"
	git, gh := fakeGit(st), &fakeRunner{}
	installFakes(t, gh, git)
	_, err := PublishPR(context.Background(), PublishOptions{
		Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
		Milestone: "m1", Title: "t", CoderProvider: "claude",
	})
	if err == nil || !strings.Contains(err.Error(), "origin") || !strings.Contains(err.Error(), "configured repository") {
		t.Fatalf("expected destination mismatch error, got %v", err)
	}
	if countCalls(git.calls, "remote", "get-url", "--push", "--all", "origin") != 1 {
		t.Fatalf("push destination was not checked: %v", git.calls)
	}
	if len(pushCalls(git)) != 0 || len(gh.calls) != 0 {
		t.Fatalf("unexpected writes: git=%v gh=%v", git.calls, gh.calls)
	}
}

func TestPublishAndPushPinVerifiedCommit(t *testing.T) {
	dir, remote := gitFixture(t), t.TempDir()
	ctx := context.Background()
	git := func(workDir string, args ...string) string {
		t.Helper()
		out, err := hostcmd.Git(ctx, workDir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	commit := func(message string) {
		t.Helper()
		git(dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", message, "--allow-empty")
	}
	git(remote, "init", "-q", "--bare")
	git(dir, "remote", "set-url", "origin", remote)
	git(dir, "push", "origin", "main")
	base := git(dir, "rev-parse", "HEAD")
	commit("verified publication")
	head := git(dir, "rev-parse", "HEAD")

	originalGit, originalGH := gitRunner, ghRunner
	t.Cleanup(func() { gitRunner, ghRunner = originalGit, originalGH })
	pushes, creates := 0, 0
	gitRunner = func(ctx context.Context, workDir string, args ...string) (string, error) {
		if hasArgs(args, "remote", "get-url") {
			return "https://github.com/o/r.git", nil
		}
		if args[0] == "push" {
			pushes++
			// Move the branch after checkout verification and the ahead
			// check, then collide with the verified SHA as a ref name.
			verified := git(dir, "rev-parse", "HEAD")
			commit("local change before push")
			git(dir, "update-ref", "refs/heads/"+verified, "HEAD")
		}
		return hostcmd.Git(ctx, workDir, args...)
	}
	ghRunner = func(context.Context, ...string) (string, error) {
		creates++
		return "https://github.com/o/r/pull/9", nil
	}
	opts := PublishOptions{Repo: "o/r", WorkDir: dir, Branch: "feat/x", ExpectedHead: base}
	if _, err := PublishPR(ctx, opts); err == nil || pushes != 0 || creates != 0 {
		t.Fatalf("moved publication head: err=%v pushes=%d creates=%d", err, pushes, creates)
	}
	opts.ExpectedHead = head
	if _, err := PublishPR(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if got := git(remote, "rev-parse", "refs/heads/feat/x"); got != head {
		t.Fatalf("published %s, want verified head %s", got, head)
	}
	if got := git(dir, "rev-parse", "--symbolic-full-name", "@{upstream}"); got != "refs/remotes/origin/feat/x" {
		t.Fatalf("upstream = %q", got)
	}

	if _, err := PushBranch(ctx, "o/r", dir, "feat/x", head, nil); err == nil || pushes != 1 {
		t.Fatalf("moved repair head: err=%v pushes=%d", err, pushes)
	}
	fix := git(dir, "rev-parse", "HEAD")
	pushed, err := PushBranch(ctx, "o/r", dir, "feat/x", "", nil)
	if err != nil || pushed != fix || git(remote, "rev-parse", "refs/heads/feat/x") != fix || pushes != 2 || creates != 1 {
		t.Fatalf("fix push returned %s, want %s: err=%v pushes=%d creates=%d", pushed, fix, err, pushes, creates)
	}

	git(dir, "checkout", "-qb", "external", fix+"^{commit}")
	commit("external update")
	external := git(dir, "rev-parse", "HEAD")
	git(dir, "push", "origin", "refs/heads/external:refs/heads/feat/x")
	git(dir, "checkout", "-q", "feat/x")
	if pushed, err := PushBranch(ctx, "o/r", dir, "feat/x", "", nil); err == nil || pushed != "" || pushes != 3 {
		t.Fatalf("diverged push returned %q, err=%v, pushes=%d", pushed, err, pushes)
	}
	if got := git(remote, "rev-parse", "refs/heads/feat/x"); got != external {
		t.Fatalf("non-fast-forward update changed remote head from %s to %s", external, got)
	}
}
