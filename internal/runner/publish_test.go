package runner

import (
	"strings"
	"testing"
)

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
