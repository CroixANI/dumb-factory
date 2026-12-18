package runner

import (
	"context"
	"errors"
	"testing"
)

func TestPublishPRLostCreateResponse(t *testing.T) {
	git := cleanGit("1")
	lost := errors.New("response lost")
	gh := &fakeRunner{respond: func(_ []string) (string, error) {
		if len(pushCalls(git)) != 1 {
			t.Fatalf("PR creation before successful push: %v", git.calls)
		}
		return "", lost
	}}
	installFakes(t, gh, git)
	url, err := PublishPR(context.Background(), PublishOptions{
		Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
		Milestone: "m1", Title: "t", Body: "b", CoderProvider: "claude",
	})
	if url != "" || !errors.Is(err, lost) {
		t.Fatalf("PublishPR = %q, %v; want lost response error", url, err)
	}
	if len(pushCalls(git)) != 1 || len(gh.calls) != 1 || !hasArgs(gh.calls[0], "pr", "create") {
		t.Fatalf("expected one push and one create without labeling: git=%v gh=%v", git.calls, gh.calls)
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
	if err == nil {
		t.Fatal("expected foreign push destination to be rejected")
	}
	if len(pushCalls(git)) != 0 || len(gh.calls) != 0 {
		t.Fatalf("unexpected writes: git=%v gh=%v", git.calls, gh.calls)
	}
}
