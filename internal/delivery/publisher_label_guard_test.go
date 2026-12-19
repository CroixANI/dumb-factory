package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const archiveTestBranch = "spec/archive-milestone-4"

// publishLabeled publishes a PR with all three labels requested and returns
// the gh calls. Publication must always succeed, whatever the labels do.
func publishLabeled(ctx context.Context, t *testing.T, gh *fakeRunner, mutate func(*publishOptions), branch string) []string {
	t.Helper()
	st := cleanState("1")
	st.ref = "refs/heads/" + branch
	pub := newTestPublisher(t, gh, fakeGit(st))
	opts := publishOptions{
		Repo: labelTestRepo, WorkDir: "/w", Branch: branch, IssueNumber: 5, Milestone: "m1",
		Title: "t", Body: "b", CoderProvider: "claude", CoderModel: "sonnet", CoderEffort: "high",
	}
	if mutate != nil {
		mutate(&opts)
	}
	url, err := pub.publishPR(ctx, opts)
	if err != nil || url != labelTestURL {
		t.Fatalf("publish = %q, %v; a label problem must not fail publication", url, err)
	}
	var edits []string
	for i, c := range gh.calls {
		if !hasArgs(c, "pr", "edit") {
			continue
		}
		if i == 0 || !hasArgs(gh.calls[i-1], "pr", "view") {
			t.Errorf("label write %v is not immediately preceded by a PR read; calls %v", c, gh.calls)
		}
		edits = append(edits, c[len(c)-1])
	}
	assertNoMetadataOverwrite(t, gh.calls)
	return edits
}

func wantLabels(t *testing.T, got []string, want ...string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("attached labels = %v, want %v", got, want)
	}
}

func TestPublishPRLabelsReadFreshStateBeforeEveryWrite(t *testing.T) {
	for _, draft := range []bool{false, true} {
		gh := labelGH{view: viewSeq(healthyView(draft))}.fake()
		got := publishLabeled(context.Background(), t, gh, func(o *publishOptions) { o.Draft = draft }, "feat/x")
		wantLabels(t, got, "agent:claude", "model:sonnet", "effort:high")
		if n := countCalls(gh.calls, "pr", "view"); n != 3 {
			t.Errorf("draft=%v: PR reads = %d, want one per write; calls %v", draft, n, gh.calls)
		}
	}
}

func TestPublishPRLabelsAreKeptOnlyWhileStateIsVerified(t *testing.T) {
	hold := func(label string) prView {
		v := healthyView(false)
		v.Labels = []viewLabel{{"bug"}, {label}}
		return v
	}
	moved := healthyView(false)
	moved.HeadRefOid = strings.Repeat("a", 40)

	t.Run("hold during label preparation", func(t *testing.T) {
		for _, label := range []string{"needs-human-review", "Automation-Stopped"} {
			gh := labelGH{view: viewSeq(hold(label))}.fake()
			wantLabels(t, publishLabeled(context.Background(), t, gh, nil, "feat/x"))
			// Preparation (label lookup and create) already happened; nothing after the denial.
			if countCalls(gh.calls, "pr", "view") != 1 || countCalls(gh.calls, "label", "create") != 1 {
				t.Errorf("%s: want one read and no later preparation; calls %v", label, gh.calls)
			}
		}
	})

	t.Run("hold between writes stops the remaining labels", func(t *testing.T) {
		gh := labelGH{view: viewSeq(healthyView(false), hold("needs-human-review"))}.fake()
		wantLabels(t, publishLabeled(context.Background(), t, gh, nil, "feat/x"), "agent:claude")
		if n := countCalls(gh.calls, "pr", "view"); n != 2 {
			t.Errorf("PR reads = %d, want 2; calls %v", n, gh.calls)
		}
		// The hold appeared while model:sonnet was being prepared: that write
		// is denied and effort:high is not even prepared.
		if n := countCalls(gh.calls, "--add-label", "model:sonnet"); n != 0 {
			t.Errorf("attached model label under a hold; calls %v", gh.calls)
		}
		if n := countCalls(gh.calls, "effort:high"); n != 0 {
			t.Errorf("touched effort label after the stop; calls %v", gh.calls)
		}
	})

	t.Run("moved head", func(t *testing.T) {
		gh := labelGH{view: viewSeq(moved)}.fake()
		wantLabels(t, publishLabeled(context.Background(), t, gh, nil, "feat/x"))
		gh = labelGH{view: viewSeq(healthyView(false), moved)}.fake()
		wantLabels(t, publishLabeled(context.Background(), t, gh, nil, "feat/x"), "agent:claude")
	})

	t.Run("uppercase head is the same commit", func(t *testing.T) {
		v := healthyView(false)
		v.HeadRefOid = strings.ToUpper(testSHA)
		gh := labelGH{view: viewSeq(v)}.fake()
		wantLabels(t, publishLabeled(context.Background(), t, gh, nil, "feat/x"), "agent:claude", "model:sonnet", "effort:high")
	})

	t.Run("failed or malformed reads", func(t *testing.T) {
		for name, view := range map[string]func(int) (string, error){
			"error":     func(int) (string, error) { return "", errors.New("rate limited") },
			"malformed": func(int) (string, error) { return "{", nil },
			"empty":     func(int) (string, error) { return "", nil },
			"later error": func(n int) (string, error) {
				if n > 1 {
					return "", errors.New("boom")
				}
				return healthyView(false).json()
			},
		} {
			gh := labelGH{view: view}.fake()
			got := publishLabeled(context.Background(), t, gh, nil, "feat/x")
			if name == "later error" {
				wantLabels(t, got, "agent:claude")
			} else {
				wantLabels(t, got)
			}
			if n := countCalls(gh.calls, "pr", "view"); n > 2 {
				t.Errorf("%s: kept reading after a failed read (%d reads)", name, n)
			}
		}
	})

	t.Run("unverified state", func(t *testing.T) {
		mut := map[string]func(*prView){
			"closed":          func(v *prView) { v.State = "CLOSED" },
			"merged":          func(v *prView) { v.State = "MERGED" },
			"other base":      func(v *prView) { v.BaseRefName = "develop" },
			"other branch":    func(v *prView) { v.HeadRefName = "feat/y" },
			"fork":            func(v *prView) { v.IsCrossRepository = true },
			"other head repo": func(v *prView) { v.HeadOwner = viewOwner{"x"} },
			"became ready":    func(v *prView) { d := false; v.IsDraft = &d },
			"draft unknown":   func(v *prView) { v.IsDraft = nil },
			"other number":    func(v *prView) { v.Number = 8 },
			"other url":       func(v *prView) { v.URL = "https://github.com/o/r/pull/8" },
			"unnamed label":   func(v *prView) { v.Labels = []viewLabel{{" "}} },
			"labels unknown":  func(v *prView) { v.Labels = nil },
			"labels capped": func(v *prView) {
				v.Labels = make([]viewLabel, 100) // gh pr view exports at most 100 labels
				for i := range v.Labels {
					v.Labels[i] = viewLabel{fmt.Sprintf("l%d", i)}
				}
			},
		}
		for name, m := range mut {
			v := healthyView(true) // the PR is published as a Draft
			if name == "became ready" {
				v = healthyView(false)
			}
			m(&v)
			gh := labelGH{view: viewSeq(v)}.fake()
			got := publishLabeled(context.Background(), t, gh, func(o *publishOptions) { o.Draft = true }, "feat/x")
			if len(got) != 0 {
				t.Errorf("%s: attached %v", name, got)
			}
		}
	})
}

func TestPublishPRLabelsStopOnCancellation(t *testing.T) {
	t.Run("canceled before the first read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		gh := labelGH{}.fake()
		inner := gh.respond
		gh.respond = func(args []string) (string, error) {
			if hasArgs(args, "pr", "create") {
				cancel()
			}
			return inner(args)
		}
		wantLabels(t, publishLabeled(ctx, t, gh, nil, "feat/x"))
		if n := countCalls(gh.calls, "pr", "view"); n != 0 {
			t.Errorf("read a PR after cancellation; calls %v", gh.calls)
		}
	})

	t.Run("canceled during the read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		gh := labelGH{view: func(int) (string, error) {
			cancel()
			return healthyView(false).json() // a successful read must not outlive cancellation
		}}.fake()
		wantLabels(t, publishLabeled(ctx, t, gh, nil, "feat/x"))
	})

	t.Run("canceled between writes", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		gh := labelGH{}.fake()
		inner := gh.respond
		gh.respond = func(args []string) (string, error) {
			if hasArgs(args, "pr", "edit") {
				cancel()
			}
			return inner(args)
		}
		wantLabels(t, publishLabeled(ctx, t, gh, nil, "feat/x"), "agent:claude")
		if n := countCalls(gh.calls, "pr", "view"); n != 1 {
			t.Errorf("PR reads = %d, want 1; calls %v", n, gh.calls)
		}
	})
}

func TestPublishPRLabelsFollowIssueAndArchiveScenarios(t *testing.T) {
	archive := func(milestone int) prView {
		v := healthyView(false)
		v.HeadRefName = archiveTestBranch
		if milestone > 0 {
			v.Milestone = &viewMilestone{milestone}
		}
		return v
	}
	archiveOpts := func(o *publishOptions) { o.IssueNumber = 0; o.Milestone = "M4" }

	t.Run("issue PR with and without a milestone", func(t *testing.T) {
		for _, ms := range []int{0, 3} {
			v := healthyView(false)
			if ms > 0 {
				v.Milestone = &viewMilestone{ms}
			}
			gh := labelGH{view: viewSeq(v)}.fake()
			wantLabels(t, publishLabeled(context.Background(), t, gh, nil, "feat/x"), "agent:claude", "model:sonnet", "effort:high")
		}
	})

	t.Run("archive PR on its milestone", func(t *testing.T) {
		gh := labelGH{view: viewSeq(archive(4))}.fake()
		wantLabels(t, publishLabeled(context.Background(), t, gh, archiveOpts, archiveTestBranch), "agent:claude", "model:sonnet", "effort:high")
	})

	t.Run("archive PR on another or no milestone", func(t *testing.T) {
		for _, ms := range []int{0, 5} {
			gh := labelGH{view: viewSeq(archive(ms))}.fake()
			wantLabels(t, publishLabeled(context.Background(), t, gh, archiveOpts, archiveTestBranch))
		}
	})

	t.Run("archive milestone removed between writes", func(t *testing.T) {
		gh := labelGH{view: viewSeq(archive(4), archive(0))}.fake()
		wantLabels(t, publishLabeled(context.Background(), t, gh, archiveOpts, archiveTestBranch), "agent:claude")
	})

	t.Run("archive namespace is reserved for canonical branches", func(t *testing.T) {
		v := healthyView(false)
		v.HeadRefName = "spec/archive-milestone-04"
		gh := labelGH{view: viewSeq(v)}.fake()
		wantLabels(t, publishLabeled(context.Background(), t, gh, archiveOpts, v.HeadRefName))
	})
}

func TestAddPRLabelWithoutGuardDoesNotReadPR(t *testing.T) {
	gh := labelGH{}.fake()
	pub := newTestPublisher(t, gh, nil)
	if err := pub.addAgentLabel(context.Background(), labelTestRepo, labelTestURL, "claude", nil, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n := countCalls(gh.calls, "pr", "view"); n != 0 {
		t.Errorf("public label helper must stay a plain write; calls %v", gh.calls)
	}
}
