package runner

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
)

// fakeRunner records command invocations and returns scripted responses.
type fakeRunner struct {
	calls   [][]string
	respond func(args []string) (string, error)
}

func (f *fakeRunner) run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	if f.respond == nil {
		return "", nil
	}
	return f.respond(args)
}

func (f *fakeRunner) runDir(ctx context.Context, dir string, args ...string) (string, error) {
	return f.run(ctx, append([]string{"-C", dir}, args...)...)
}

// newTestPublisher returns a publisher wired to the given fakes. A nil fake
// stands for a command the test does not expect: running it fails the test
// instead of reaching the real gh or git.
func newTestPublisher(t *testing.T, gh, git *fakeRunner) *publisher {
	t.Helper()
	ghRun := func(_ context.Context, args ...string) (string, error) {
		t.Errorf("unexpected gh call: %v", args)
		return "", errors.New("unexpected gh call")
	}
	gitRun := func(_ context.Context, dir string, args ...string) (string, error) {
		t.Errorf("unexpected git call in %s: %v", dir, args)
		return "", errors.New("unexpected git call")
	}
	if gh != nil {
		ghRun = gh.run
	}
	if git != nil {
		gitRun = git.runDir
	}
	return newPublisher(gitRun, ghRun)
}

func hasArgs(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		if reflect.DeepEqual(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

// testSHA is a well-formed commit id returned by fake git.
const testSHA = "0123456789abcdef0123456789abcdef01234567"

// gitState scripts the repository state reported by fake git.
type gitState struct {
	// ref is the output of symbolic-ref HEAD; "" means detached.
	ref string
	// status is the output of status --porcelain.
	status string
	// origin is every fetch and push URL of origin.
	origin string
	// pushOrigin overrides the push URL when non-empty.
	pushOrigin string
	// ahead is the output of rev-list --count.
	ahead string
	// sha is the output of rev-parse.
	sha string
}

// fakeGit returns a fake git runner reporting st.
func fakeGit(st gitState) *fakeRunner {
	return &fakeRunner{respond: func(args []string) (string, error) {
		switch {
		case hasArgs(args, "symbolic-ref"):
			if st.ref == "" {
				return "", errors.New("exit status 1")
			}
			return st.ref, nil
		case hasArgs(args, "status", "--porcelain"):
			return st.status, nil
		case hasArgs(args, "rev-parse"):
			return st.sha, nil
		case hasArgs(args, "remote", "get-url", "--push"):
			if st.pushOrigin != "" {
				return st.pushOrigin, nil
			}
			return st.origin, nil
		case hasArgs(args, "remote", "get-url"):
			return st.origin, nil
		case hasArgs(args, "rev-list"):
			return st.ahead, nil
		}
		return "", nil
	}}
}

// cleanState is a clean checkout of feat/x whose origin is o/r.
func cleanState(ahead string) gitState {
	return gitState{
		ref:    "refs/heads/feat/x",
		origin: "https://github.com/o/r.git",
		ahead:  ahead,
		sha:    testSHA,
	}
}

func cleanGit(ahead string) *fakeRunner { return fakeGit(cleanState(ahead)) }

// pushCalls returns the git push invocations recorded by git.
func pushCalls(git *fakeRunner) [][]string {
	var out [][]string
	for _, c := range git.calls {
		if hasArgs(c, "push") {
			out = append(out, c)
		}
	}
	return out
}

func TestPublishPRDraftFlag(t *testing.T) {
	for _, draft := range []bool{false, true} {
		gh := &fakeRunner{respond: func([]string) (string, error) {
			return "https://github.com/o/r/pull/7", nil
		}}
		pub := newTestPublisher(t, gh, cleanGit("1"))

		url, err := pub.publishPR(context.Background(), PublishOptions{
			Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
			Milestone: "m1", Title: "feat: x", Body: "b", Draft: draft,
		})
		if err != nil {
			t.Fatalf("draft=%v: PublishPR error: %v", draft, err)
		}
		if url != "https://github.com/o/r/pull/7" {
			t.Errorf("draft=%v: url = %q", draft, url)
		}
		if len(gh.calls) != 1 || !hasArgs(gh.calls[0], "pr", "create") {
			t.Fatalf("draft=%v: gh calls = %v", draft, gh.calls)
		}
		if got := hasArgs(gh.calls[0], "--draft"); got != draft {
			t.Errorf("draft=%v: --draft present = %v; args %v", draft, got, gh.calls[0])
		}
	}
}

// TestPublishPRCreateCommands checks the policy PublishPR keeps while the gh
// commands are built in internal/github: when the issue's milestone is looked
// up, the exact command order, and best-effort lookup failures.
func TestPublishPRCreateCommands(t *testing.T) {
	const prURL = "https://github.com/o/r/pull/7"
	createArgs := func(extra ...string) []string {
		return append([]string{
			"pr", "create", "--repo", "o/r", "--head", "feat/x", "--base", "main",
			"--title", "Fix it", "--body", "summary\n\nCloses #5",
		}, extra...)
	}
	viewArgs := []string{"issue", "view", "5", "--repo", "o/r", "--json", "milestone"}
	base := PublishOptions{
		Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
		IssueTitle: "[Task]: Fix it", Summary: "summary",
	}

	tests := []struct {
		name   string
		mutate func(*PublishOptions)
		view   func() (string, error)
		want   [][]string
		logged string
	}{
		{
			name: "looks up the issue milestone first",
			view: func() (string, error) { return `{"milestone":{"title":"release/1.0"}}`, nil },
			want: [][]string{viewArgs, createArgs("--milestone", "release/1.0")},
		},
		{
			name:   "draft keeps the milestone before --draft",
			mutate: func(o *PublishOptions) { o.Draft = true },
			view:   func() (string, error) { return `{"milestone":{"title":"m"}}`, nil },
			want:   [][]string{viewArgs, createArgs("--milestone", "m", "--draft")},
		},
		{
			name: "issue without a milestone",
			view: func() (string, error) { return `{"milestone":null}`, nil },
			want: [][]string{viewArgs, createArgs()},
		},
		{
			name:   "lookup failure is best effort",
			view:   func() (string, error) { return "", errors.New("lookup boom") },
			want:   [][]string{viewArgs, createArgs()},
			logged: "could not resolve issue milestone; creating PR without milestone",
		},
		{
			name:   "undecodable lookup is best effort",
			view:   func() (string, error) { return "not json", nil },
			want:   [][]string{viewArgs, createArgs()},
			logged: "could not resolve issue milestone; creating PR without milestone",
		},
		{
			name:   "supplied milestone skips the lookup",
			mutate: func(o *PublishOptions) { o.Milestone = "  given  " },
			want:   [][]string{createArgs("--milestone", "given")},
		},
		{
			name:   "blank milestone and no issue number skip the lookup",
			mutate: func(o *PublishOptions) { o.Milestone = "  "; o.IssueNumber = 0; o.Body = "own body" },
			want: [][]string{{
				"pr", "create", "--repo", "o/r", "--head", "feat/x", "--base", "main",
				"--title", "Fix it", "--body", "own body",
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeRunner{respond: func(args []string) (string, error) {
				if hasArgs(args, "issue", "view") {
					return tc.view()
				}
				return prURL + "\n", nil
			}}
			git := cleanGit("1")
			pub := newTestPublisher(t, gh, git)
			var logs bytes.Buffer
			opts := base
			opts.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			if tc.mutate != nil {
				tc.mutate(&opts)
			}
			got, err := pub.publishPR(context.Background(), opts)
			if err != nil || got != prURL {
				t.Fatalf("PublishPR = %q, %v; want %q", got, err, prURL)
			}
			if !reflect.DeepEqual(gh.calls, tc.want) {
				t.Errorf("gh calls = %q, want %q", gh.calls, tc.want)
			}
			if len(pushCalls(git)) != 1 {
				t.Errorf("git pushes = %v, want one", pushCalls(git))
			}
			if tc.logged != "" && !strings.Contains(logs.String(), tc.logged) {
				t.Errorf("log missing %q: %s", tc.logged, logs.String())
			}
			if tc.logged == "" && strings.Contains(logs.String(), "could not resolve issue milestone") {
				t.Errorf("unexpected lookup failure log: %s", logs.String())
			}
			if !strings.Contains(logs.String(), "creating pull request from host") {
				t.Errorf("creation log missing: %s", logs.String())
			}
		})
	}
}

func TestPublishPRTruncatesUnexpectedOutput(t *testing.T) {
	out := strings.Repeat("x", 250)
	gh := &fakeRunner{respond: func([]string) (string, error) { return out, nil }}
	pub := newTestPublisher(t, gh, cleanGit("1"))
	_, err := pub.publishPR(context.Background(), PublishOptions{
		Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
		Milestone: "m1", Title: "t", Body: "b", CoderProvider: "claude",
	})
	want := `gh pr create returned unexpected output: "` + strings.Repeat("x", 200) + `…"`
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if len(gh.calls) != 1 {
		t.Fatalf("gh calls = %v, want a single create without labeling", gh.calls)
	}
}

// TestPublishPRPushPolicy checks that PublishPR delegates the local checks and
// the push to internal/git on its injected git runner and creates the PR only
// after a successful push: the exact command order, and that every refusal or
// push failure stops before gh is called.
func TestPublishPRPushPolicy(t *testing.T) {
	opts := PublishOptions{
		Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
		Milestone: "m1", Title: "t", Body: "b",
	}
	prURL := "https://github.com/o/r/pull/7"

	t.Run("command order", func(t *testing.T) {
		git := cleanGit("2")
		gh := &fakeRunner{respond: func([]string) (string, error) { return prURL, nil }}
		pub := newTestPublisher(t, gh, git)
		if got, err := pub.publishPR(context.Background(), opts); err != nil || got != prURL {
			t.Fatalf("PublishPR = %q, %v", got, err)
		}
		var cmds []string
		for _, c := range git.calls {
			cmds = append(cmds, strings.Join(c[2:], " "))
		}
		want := []string{
			"symbolic-ref --quiet HEAD",
			"status --porcelain",
			"rev-parse --verify --end-of-options refs/heads/feat/x^{commit}",
			"remote get-url --all origin",
			"remote get-url --push --all origin",
			"rev-list --count refs/remotes/origin/main.." + testSHA,
			"push origin " + testSHA + "^{commit}:refs/heads/feat/x",
			"branch --set-upstream-to=refs/remotes/origin/feat/x feat/x",
		}
		if !reflect.DeepEqual(cmds, want) {
			t.Errorf("git commands = %q, want %q", cmds, want)
		}
		if len(gh.calls) != 1 || !hasArgs(gh.calls[0], "pr", "create") {
			t.Errorf("gh calls = %v, want one create", gh.calls)
		}
	})

	t.Run("refusals stop before gh", func(t *testing.T) {
		for name, tc := range map[string]struct {
			state  gitState
			mutate func(*PublishOptions)
			want   string
		}{
			"dirty tree":      {state: func() gitState { s := cleanState("1"); s.status = " M f"; return s }(), want: "refusing to publish:"},
			"detached":        {state: func() gitState { s := cleanState("1"); s.ref = ""; return s }(), want: "refusing to publish:"},
			"no commits":      {state: cleanState("0"), want: `branch "feat/x" has no commits ahead of origin/main`},
			"unparsable":      {state: cleanState("x"), want: `branch "feat/x" has no commits ahead of origin/main`},
			"expected head":   {state: cleanState("1"), mutate: func(o *PublishOptions) { o.ExpectedHead = strings.Repeat("a", 40) }, want: "expected head"},
			"branch mismatch": {state: cleanState("1"), mutate: func(o *PublishOptions) { o.Branch = "feat/y" }, want: "reported branch"},
		} {
			t.Run(name, func(t *testing.T) {
				git, gh := fakeGit(tc.state), &fakeRunner{}
				pub := newTestPublisher(t, gh, git)
				o := opts
				if tc.mutate != nil {
					tc.mutate(&o)
				}
				if _, err := pub.publishPR(context.Background(), o); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want containing %q", err, tc.want)
				}
				if len(pushCalls(git)) != 0 || len(gh.calls) != 0 {
					t.Fatalf("unexpected writes: git=%v gh=%v", git.calls, gh.calls)
				}
			})
		}
	})

	t.Run("push failure stops before gh", func(t *testing.T) {
		pushErr := errors.New("rejected")
		git := cleanGit("1")
		inner := git.respond
		git.respond = func(args []string) (string, error) {
			if hasArgs(args, "push") {
				return "", pushErr
			}
			return inner(args)
		}
		gh := &fakeRunner{}
		pub := newTestPublisher(t, gh, git)
		if _, err := pub.publishPR(context.Background(), opts); !errors.Is(err, pushErr) || len(gh.calls) != 0 {
			t.Fatalf("err = %v, gh calls = %v", err, gh.calls)
		}
	})

	t.Run("upstream failure is best effort", func(t *testing.T) {
		git := cleanGit("1")
		inner := git.respond
		git.respond = func(args []string) (string, error) {
			if hasArgs(args, "branch", "--set-upstream-to=refs/remotes/origin/feat/x") {
				return "", errors.New("no upstream")
			}
			return inner(args)
		}
		gh := &fakeRunner{respond: func([]string) (string, error) { return prURL, nil }}
		pub := newTestPublisher(t, gh, git)
		var logs bytes.Buffer
		o := opts
		o.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		if got, err := pub.publishPR(context.Background(), o); err != nil || got != prURL {
			t.Fatalf("PublishPR = %q, %v", got, err)
		}
		if !strings.Contains(logs.String(), "could not set upstream for published branch") {
			t.Errorf("warning missing: %s", logs.String())
		}
	})
}

func TestFormatReviewComment(t *testing.T) {
	t.Run("approve with zero comments", func(t *testing.T) {
		got := FormatReviewComment(1, 3, "claude", "opus", testSHA, "approve", "Looks good.", nil)
		for _, want := range []string{
			"round 1/3",
			"**Reviewer:** claude (opus)",
			"**Reviewed commit:** `" + testSHA + "`",
			"**Verdict:** ✅ approve",
			"Looks good.",
			"_No findings._",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%s", want, got)
			}
		}
		if strings.Contains(got, "### Findings") {
			t.Errorf("unexpected findings section:\n%s", got)
		}
	})

	t.Run("request_changes with file:line severity bullets", func(t *testing.T) {
		got := FormatReviewComment(2, 3, "codex", "", "not-a-sha", "request_changes", "Fix bugs.", []ReviewFinding{
			{File: "internal/runner/publish.go", Line: 42, Severity: "error", Comment: "nil\npointer"},
			{File: "README.md", Severity: "nit", Comment: "typo"},
			{Comment: "missing tests"},
		})
		for _, want := range []string{
			"round 2/3",
			"**Reviewer:** codex\n",
			"**Verdict:** ❌ request_changes",
			"### Findings (3)",
			"- **error** `internal/runner/publish.go:42` — nil pointer\n",
			"- **nit** `README.md` — typo\n",
			"- **info** `general` — missing tests\n",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%s", want, got)
			}
		}
		if strings.Contains(got, "_No findings._") || strings.Contains(got, "Reviewed commit") {
			t.Errorf("unexpected no-findings marker or invalid commit line:\n%s", got)
		}
	})
}

func TestEnsurePRTitle(t *testing.T) {
	tests := []struct {
		name        string
		coderTitle  string
		issueTitle  string
		issueNumber int
		want        string
	}{
		{
			name:        "prefers coder title",
			coderTitle:  "feat: add worktree manager",
			issueTitle:  "[Task]: Implement worktrees",
			issueNumber: 11,
			want:        "feat: add worktree manager",
		},
		{
			name:        "strips task prefix from issue title",
			issueTitle:  "[Task]: Implement worktrees",
			issueNumber: 11,
			want:        "Implement worktrees",
		},
		{
			name:        "strips bug prefix case-insensitive",
			issueTitle:  "[bug]: Fix race condition",
			issueNumber: 12,
			want:        "Fix race condition",
		},
		{
			name:        "falls back to issue number",
			issueNumber: 42,
			want:        "Implement issue #42",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EnsurePRTitle(tc.coderTitle, tc.issueTitle, tc.issueNumber); got != tc.want {
				t.Errorf("EnsurePRTitle() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEnsurePRBody(t *testing.T) {
	t.Run("appends Closes when missing", func(t *testing.T) {
		got := EnsurePRBody("## Summary\nAdded feature.", "", 11)
		if !strings.Contains(got, "Closes #11") {
			t.Errorf("expected Closes #11 in body, got:\n%s", got)
		}
	})

	t.Run("does not duplicate existing Closes", func(t *testing.T) {
		body := "## Summary\nDone.\n\nCloses #11"
		got := EnsurePRBody(body, "", 11)
		if got != body {
			t.Errorf("expected body unchanged, got:\n%s", got)
		}
	})

	t.Run("respects Fixes keyword without duplicating", func(t *testing.T) {
		body := "fixes #11"
		got := EnsurePRBody(body, "", 11)
		if got != body {
			t.Errorf("expected body unchanged, got:\n%s", got)
		}
	})

	t.Run("falls back to summary when body empty", func(t *testing.T) {
		got := EnsurePRBody("", "Implemented worktrees", 11)
		want := "Implemented worktrees\n\nCloses #11"
		if got != want {
			t.Errorf("EnsurePRBody() = %q, want %q", got, want)
		}
	})
}

func TestParseCoderOutputWithPRTitleAndBody(t *testing.T) {
	raw := `{
		"type": "result",
		"subtype": "success",
		"is_error": false,
		"num_turns": 5,
		"structured_output": {
			"status": "success",
			"prUrl": null,
			"branch": "feat/issue-11-worktree",
			"prTitle": "feat: add internal/git worktree manager",
			"prBody": "## Summary\nImplemented worktrees.\n\nCloses #11",
			"summary": "Committed cleanly on feat/issue-11-worktree"
		}
	}`
	res, err := ParseCoderOutput([]byte(raw))
	if err != nil {
		t.Fatalf("ParseCoderOutput() error: %v", err)
	}
	if res.Status != "success" || res.PRUrl != nil {
		t.Fatalf("unexpected status/prUrl: %+v", res)
	}
	if res.Branch == nil || *res.Branch != "feat/issue-11-worktree" {
		t.Errorf("Branch = %v", res.Branch)
	}
	if res.PRTitle == nil || *res.PRTitle != "feat: add internal/git worktree manager" {
		t.Errorf("PRTitle = %v", res.PRTitle)
	}
	if res.PRBody == nil || !strings.Contains(*res.PRBody, "Closes #11") {
		t.Errorf("PRBody = %v", res.PRBody)
	}
}
