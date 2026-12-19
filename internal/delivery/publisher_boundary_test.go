package delivery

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
			pub := newTestPublisher(t, gh, git)
			url, err := pub.publishPR(context.Background(), publishOptions{
				Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
				Milestone: "m1", Title: "t", Body: "b", CoderProvider: "claude",
			})
			if url != "" || err == nil {
				t.Fatalf("publishPR = %q, %v; want error without URL", url, err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if tc.err == nil && !strings.Contains(err.Error(), "gh pr create returned unexpected output") {
				t.Fatalf("error = %v, want unexpected output", err)
			}
			// One create, then the single unconfirmed lookup of R22d; no labeling.
			if len(pushCalls(git)) != 1 || len(gh.calls) != 2 || !hasArgs(gh.calls[0], "pr", "create") ||
				!hasArgs(gh.calls[1], "api", "graphql") {
				t.Fatalf("expected one push, one create and one lookup without labeling: git=%v gh=%v", git.calls, gh.calls)
			}
		})
	}
}

func TestPublishPRRejectsForeignPushDestination(t *testing.T) {
	st := cleanState("1")
	st.pushOrigin = "https://github.com/other/repo.git"
	git, gh := fakeGit(st), &fakeRunner{}
	pub := newTestPublisher(t, gh, git)
	_, err := pub.publishPR(context.Background(), publishOptions{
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

func TestPublishPRPinsVerifiedCommit(t *testing.T) {
	dir, remote := publicationGitFixture(t), t.TempDir()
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

	pushes, creates := 0, 0
	gitRun := func(ctx context.Context, workDir string, args ...string) (string, error) {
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
	ghRun := func(context.Context, ...string) (string, error) {
		creates++
		return "https://github.com/o/r/pull/9", nil
	}
	pub := newPublisher(gitRun, ghRun)
	opts := publishOptions{Repo: "o/r", WorkDir: dir, Branch: "feat/x", ExpectedHead: base}
	if _, err := pub.publishPR(ctx, opts); err == nil || pushes != 0 || creates != 0 {
		t.Fatalf("moved publication head: err=%v pushes=%d creates=%d", err, pushes, creates)
	}
	opts.ExpectedHead = head
	if _, err := pub.publishPR(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if got := git(remote, "rev-parse", "refs/heads/feat/x"); got != head {
		t.Fatalf("published %s, want verified head %s", got, head)
	}
	if got := git(dir, "rev-parse", "--symbolic-full-name", "@{upstream}"); got != "refs/remotes/origin/feat/x" {
		t.Fatalf("upstream = %q", got)
	}
}
