package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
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
	if err == nil || !strings.Contains(err.Error(), "origin remote points at") || !strings.Contains(err.Error(), "not configured repository") {
		t.Fatalf("expected destination mismatch error, got %v", err)
	}
	if countCalls(git.calls, "remote", "get-url", "--push", "--all", "origin") != 1 {
		t.Fatalf("push destination was not checked: %v", git.calls)
	}
	if len(pushCalls(git)) != 0 || len(gh.calls) != 0 {
		t.Fatalf("unexpected writes: git=%v gh=%v", git.calls, gh.calls)
	}
}
