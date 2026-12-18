package runner

import (
	"context"
	"errors"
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

// installFakes swaps ghRunner/gitRunner for fakes for the duration of t.
func installFakes(t *testing.T, gh, git *fakeRunner) {
	t.Helper()
	origGH, origGit := ghRunner, gitRunner
	t.Cleanup(func() { ghRunner, gitRunner = origGH, origGit })
	if gh != nil {
		ghRunner = gh.run
	}
	if git != nil {
		gitRunner = git.runDir
	}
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
		installFakes(t, gh, cleanGit("1"))

		url, err := PublishPR(context.Background(), PublishOptions{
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

func TestPushBranch(t *testing.T) {
	t.Run("pushes clean branch with explicit refspec", func(t *testing.T) {
		git := cleanGit("2")
		installFakes(t, nil, git)
		if head, err := PushBranch(context.Background(), "o/r", "/w", "feat/x", testSHA, nil); err != nil || head != testSHA {
			t.Fatalf("PushBranch = %q, %v", head, err)
		}
		last := git.calls[len(git.calls)-1]
		want := []string{"-C", "/w", "push", "origin", testSHA + "^{commit}:refs/heads/feat/x"}
		if !reflect.DeepEqual(last, want) {
			t.Errorf("push args = %v, want %v", last, want)
		}
		found := false
		for _, c := range git.calls {
			if hasArgs(c, "rev-list", "--count", "refs/remotes/origin/feat/x.."+testSHA) {
				found = true
			}
		}
		if !found {
			t.Errorf("rev-list not called with qualified refs; calls = %v", git.calls)
		}
	})

	for _, branch := range []string{"", "HEAD", "main", "master", "-f", "feat/x:main", "+feat/x", "refs/heads/main", "a..b"} {
		t.Run("refuses invalid "+branch, func(t *testing.T) {
			git := cleanGit("1")
			installFakes(t, nil, git)
			if _, err := PushBranch(context.Background(), "o/r", "/w", branch, "", nil); err == nil {
				t.Fatal("expected error")
			}
			if len(git.calls) != 0 {
				t.Errorf("unexpected git calls: %v", git.calls)
			}
		})
	}

	refusals := map[string]gitState{
		"dirty tree":         func() gitState { s := cleanState("1"); s.status = " M file.go"; return s }(),
		"wrong checkout":     func() gitState { s := cleanState("1"); s.ref = "refs/heads/feat/other"; return s }(),
		"detached HEAD":      func() gitState { s := cleanState("1"); s.ref = ""; return s }(),
		"protected checkout": func() gitState { s := cleanState("1"); s.ref = "refs/heads/main"; return s }(),
		"foreign origin":     func() gitState { s := cleanState("1"); s.origin = "git@github.com:evil/r.git"; return s }(),
		"foreign push url":   func() gitState { s := cleanState("1"); s.pushOrigin = "https://github.com/evil/r"; return s }(),
		"no new commits":     cleanState("0"),
	}
	for name, st := range refusals {
		t.Run("refuses "+name, func(t *testing.T) {
			git := fakeGit(st)
			installFakes(t, nil, git)
			if _, err := PushBranch(context.Background(), "o/r", "/w", "feat/x", "", nil); err == nil {
				t.Fatal("expected error")
			}
			if p := pushCalls(git); len(p) != 0 {
				t.Errorf("push must not run: %v", p)
			}
		})
	}

	t.Run("pushes when remote branch is unknown", func(t *testing.T) {
		st := cleanState("")
		git := fakeGit(st)
		inner := git.respond
		git.respond = func(args []string) (string, error) {
			if hasArgs(args, "rev-list") {
				return "", errors.New("unknown revision")
			}
			return inner(args)
		}
		installFakes(t, nil, git)
		if _, err := PushBranch(context.Background(), "o/r", "/w", "feat/x", "", nil); err != nil {
			t.Fatalf("PushBranch: %v", err)
		}
		if len(pushCalls(git)) != 1 {
			t.Errorf("expected one push, calls = %v", git.calls)
		}
	})

	t.Run("wraps push error", func(t *testing.T) {
		pushErr := errors.New("rejected")
		git := cleanGit("1")
		inner := git.respond
		git.respond = func(args []string) (string, error) {
			if hasArgs(args, "push") {
				return "", pushErr
			}
			return inner(args)
		}
		installFakes(t, nil, git)
		if _, err := PushBranch(context.Background(), "o/r", "/w", "feat/x", "", nil); !errors.Is(err, pushErr) {
			t.Fatalf("err = %v, want wrapping %v", err, pushErr)
		}
	})
}

func TestGHPRHelpers(t *testing.T) {
	const repo, url = "o/r", "https://github.com/o/r/pull/7"

	tests := []struct {
		name string
		call func() error
		want [][]string
	}{
		{
			name: "CommentPR",
			call: func() error { return CommentPR(context.Background(), repo, url, "hello") },
			want: [][]string{{"pr", "comment", url, "--repo", repo, "--body", "hello"}},
		},
		{
			name: "ReadyPR",
			call: func() error { return ReadyPR(context.Background(), repo, url) },
			want: [][]string{{"pr", "ready", url, "--repo", repo}},
		},
		{
			name: "AddPRLabel",
			call: func() error { return AddPRLabel(context.Background(), repo, url, "automation-stopped") },
			want: [][]string{
				{"label", "list", "--repo", repo, "--search", "automation-stopped", "--json", "name", "--limit", "1000"},
				{"label", "create", "automation-stopped", "--repo", repo, "--color", "d93f0b"},
				{"pr", "edit", url, "--repo", repo, "--add-label", "automation-stopped"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeRunner{}
			installFakes(t, gh, nil)
			if err := tc.call(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(gh.calls, tc.want) {
				t.Errorf("gh calls = %v, want %v", gh.calls, tc.want)
			}
		})

		t.Run(tc.name+" wraps error", func(t *testing.T) {
			ghErr := errors.New("boom")
			gh := &fakeRunner{respond: func([]string) (string, error) { return "", ghErr }}
			installFakes(t, gh, nil)
			if err := tc.call(); !errors.Is(err, ghErr) {
				t.Errorf("err = %v, want wrapping %v", err, ghErr)
			}
		})
	}

	t.Run("AddPRLabelIf checks after label preparation and before the edit", func(t *testing.T) {
		gh := &fakeRunner{}
		installFakes(t, gh, nil)
		var seen [][]string
		err := AddPRLabelIf(context.Background(), repo, url, "automation-stopped", func(context.Context) error {
			seen = append([][]string(nil), gh.calls...)
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(seen) != 2 || !hasArgs(seen[0], "label", "list") || !hasArgs(seen[1], "label", "create") ||
			len(gh.calls) != 3 || !hasArgs(gh.calls[2], "pr", "edit") {
			t.Errorf("guard saw %v; all calls %v", seen, gh.calls)
		}
	})

	t.Run("AddPRLabelIf does not attach after a guard error", func(t *testing.T) {
		gh := &fakeRunner{}
		installFakes(t, gh, nil)
		denied := errors.New("PR changed")
		err := AddPRLabelIf(context.Background(), repo, url, "automation-stopped", func(context.Context) error { return denied })
		if !errors.Is(err, denied) {
			t.Fatalf("err = %v, want %v", err, denied)
		}
		for _, call := range gh.calls {
			if hasArgs(call, "pr", "edit") {
				t.Errorf("label attached despite the guard error: %v", gh.calls)
			}
		}
	})

	t.Run("AddPRLabel ignores label create failure", func(t *testing.T) {
		gh := &fakeRunner{respond: func(args []string) (string, error) {
			if hasArgs(args, "label", "create") {
				return "", errors.New("no permission")
			}
			return "", nil
		}}
		installFakes(t, gh, nil)
		if err := AddPRLabel(context.Background(), repo, url, "automation-stopped"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(gh.calls) != 3 {
			t.Errorf("gh calls = %v", gh.calls)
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

func TestExtractPRURL(t *testing.T) {
	out := "Working...\nCreating pull request...\nhttps://github.com/CroixANI/dumb-factory/pull/16\nhint: ..."
	if got := extractPRURL(out); got != "https://github.com/CroixANI/dumb-factory/pull/16" {
		t.Errorf("extractPRURL() = %q", got)
	}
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
