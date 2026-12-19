package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"dumb-factory/internal/github"
)

const (
	labelTestRepo = "o/r"
	labelTestURL  = "https://github.com/o/r/pull/7"
)

// labelGH scripts gh responses for label tests. existing is the JSON returned
// by "gh label list"; listErr, createErr and editErr fail the matching calls.
// view scripts the n-th (1-based) "gh pr view" read; nil serves a healthy
// snapshot of the PR created by publishPR.
type labelGH struct {
	existing  string
	listErr   error
	createErr error
	editErr   error
	view      func(n int) (string, error)
}

// prView is the "gh pr view" payload of a healthy published PR; tests mutate
// the fields they want to break.
type prView struct {
	Number            int            `json:"number"`
	URL               string         `json:"url"`
	State             string         `json:"state"`
	IsDraft           *bool          `json:"isDraft"`
	IsCrossRepository bool           `json:"isCrossRepository"`
	BaseRefName       string         `json:"baseRefName"`
	HeadRefName       string         `json:"headRefName"`
	HeadRefOid        string         `json:"headRefOid"`
	HeadRepository    viewRepo       `json:"headRepository"`
	HeadOwner         viewOwner      `json:"headRepositoryOwner"`
	Labels            []viewLabel    `json:"labels"`
	Milestone         *viewMilestone `json:"milestone"`
}

type (
	viewRepo struct {
		Name string `json:"name"`
	}
	viewOwner struct {
		Login string `json:"login"`
	}
	viewLabel struct {
		Name string `json:"name"`
	}
	viewMilestone struct {
		Number int `json:"number"`
	}
)

func healthyView(draft bool) prView {
	return prView{
		Number: 7, URL: labelTestURL, State: "OPEN", IsDraft: &draft,
		BaseRefName: "main", HeadRefName: "feat/x", HeadRefOid: testSHA,
		HeadRepository: viewRepo{"r"}, HeadOwner: viewOwner{"o"}, Labels: []viewLabel{},
	}
}

func (v prView) json() (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// viewSeq serves each prView in order and the last one for later reads.
func viewSeq(views ...prView) func(int) (string, error) {
	return func(n int) (string, error) {
		return views[min(n, len(views))-1].json()
	}
}

func (s labelGH) fake() *fakeRunner {
	views := 0
	return &fakeRunner{respond: func(args []string) (string, error) {
		switch {
		case hasArgs(args, "pr", "view"):
			views++
			if s.view != nil {
				return s.view(views)
			}
			return healthyView(false).json()
		case hasArgs(args, "pr", "create"):
			return labelTestURL, nil
		case hasArgs(args, "label", "list"):
			if s.listErr != nil {
				return "", s.listErr
			}
			if s.existing == "" {
				return "[]", nil
			}
			return s.existing, nil
		case hasArgs(args, "label", "create"):
			return "", s.createErr
		case hasArgs(args, "pr", "edit"):
			return "", s.editErr
		}
		return "", nil
	}}
}

func countCalls(calls [][]string, want ...string) int {
	n := 0
	for _, c := range calls {
		if hasArgs(c, want...) {
			n++
		}
	}
	return n
}

// assertNoMetadataOverwrite fails when any gh call could modify an existing
// label's name, color or description.
func assertNoMetadataOverwrite(t *testing.T, calls [][]string) {
	t.Helper()
	for _, c := range calls {
		if hasArgs(c, "--force") || hasArgs(c, "label", "edit") || hasArgs(c, "label", "delete") {
			t.Errorf("unexpected metadata-modifying gh call: %v", c)
		}
	}
}

func TestAgentLabel(t *testing.T) {
	tests := map[string]string{
		"claude":      "agent:claude",
		" Claude ":    "agent:claude",
		"antigravity": "agent:antigravity",
		"agy":         "agent:antigravity",
		"AGY":         "agent:antigravity",
		"codex":       "agent:codex",
		"other":       "agent:other",
		"":            "",
		"   ":         "",
		"a,b":         "",
		"two words":   "",
	}
	for in, want := range tests {
		if got := agentLabel(in); got != want {
			t.Errorf("agentLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAgentLabelColorsDistinctAndNotEscalation(t *testing.T) {
	seen := map[string]string{}
	for _, p := range []string{"claude", "antigravity", "codex", "other"} {
		c := agentLabelColor(agentLabel(p))
		if c == github.EscalationLabelColor {
			t.Errorf("provider %q uses escalation color %s", p, c)
		}
		if prev, ok := seen[c]; ok {
			t.Errorf("providers %q and %q share color %s", prev, p, c)
		}
		seen[c] = p
	}
}

func TestPublishPRAgentLabel(t *testing.T) {
	publish := func(t *testing.T, gh *fakeRunner, provider string) string {
		t.Helper()
		pub := newTestPublisher(t, gh, cleanGit("1"))
		url, err := pub.publishPR(context.Background(), publishOptions{
			Repo: labelTestRepo, WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
			Milestone: "m1", Title: "feat: x", Body: "b", CoderProvider: provider,
		})
		if err != nil {
			t.Fatalf("publishPR error: %v", err)
		}
		if url != labelTestURL {
			t.Fatalf("url = %q", url)
		}
		return url
	}

	t.Run("absent label is created without force and attached", func(t *testing.T) {
		gh := labelGH{existing: `[{"name":"agent:claudex"}]`}.fake()
		publish(t, gh, "agy")
		if n := countCalls(gh.calls, "label", "create", "agent:antigravity"); n != 1 {
			t.Errorf("label create calls = %d; calls %v", n, gh.calls)
		}
		if n := countCalls(gh.calls, "--add-label", "agent:antigravity"); n != 1 {
			t.Errorf("attach calls = %d; calls %v", n, gh.calls)
		}
		assertNoMetadataOverwrite(t, gh.calls)
	})

	t.Run("existing label is attached without create", func(t *testing.T) {
		gh := labelGH{existing: `[{"name":"Agent:Claude","color":"000000"}]`}.fake()
		publish(t, gh, "claude")
		if n := countCalls(gh.calls, "label", "create"); n != 0 {
			t.Errorf("unexpected label create; calls %v", gh.calls)
		}
		if n := countCalls(gh.calls, "--add-label", "agent:claude"); n != 1 {
			t.Errorf("attach calls = %d; calls %v", n, gh.calls)
		}
		assertNoMetadataOverwrite(t, gh.calls)
	})

	t.Run("concurrent creation is tolerated", func(t *testing.T) {
		gh := labelGH{createErr: errors.New(`label with name "agent:codex" already exists`)}.fake()
		publish(t, gh, "codex")
		if n := countCalls(gh.calls, "--add-label", "agent:codex"); n != 1 {
			t.Errorf("attach calls = %d; calls %v", n, gh.calls)
		}
		assertNoMetadataOverwrite(t, gh.calls)
	})

	t.Run("empty provider skips labeling", func(t *testing.T) {
		gh := labelGH{}.fake()
		publish(t, gh, "  ")
		if len(gh.calls) != 1 || !hasArgs(gh.calls[0], "pr", "create") {
			t.Errorf("gh calls = %v, want only pr create", gh.calls)
		}
	})

	t.Run("failed label lookup still attempts non-forced create and attach", func(t *testing.T) {
		gh := labelGH{listErr: errors.New("rate limited")}.fake()
		publish(t, gh, "claude")
		if n := countCalls(gh.calls, "label", "create", "agent:claude"); n != 1 {
			t.Errorf("label create calls = %d; calls %v", n, gh.calls)
		}
		if n := countCalls(gh.calls, "--add-label", "agent:claude"); n != 1 {
			t.Errorf("attach calls = %d; calls %v", n, gh.calls)
		}
		assertNoMetadataOverwrite(t, gh.calls)
	})

	t.Run("failed attachment does not fail publication", func(t *testing.T) {
		gh := labelGH{
			listErr:   errors.New("boom"),
			createErr: errors.New("forbidden"),
			editErr:   errors.New("forbidden"),
		}.fake()
		publish(t, gh, "claude")
		assertNoMetadataOverwrite(t, gh.calls)
	})

	t.Run("invalid provider does not fail publication", func(t *testing.T) {
		gh := labelGH{}.fake()
		publish(t, gh, "a,b")
		if len(gh.calls) != 1 {
			t.Errorf("gh calls = %v, want only pr create", gh.calls)
		}
	})

	t.Run("failed pr create does not attempt labeling", func(t *testing.T) {
		createErr := errors.New("create failed")
		gh := &fakeRunner{respond: func([]string) (string, error) { return "", createErr }}
		pub := newTestPublisher(t, gh, cleanGit("1"))
		_, err := pub.publishPR(context.Background(), publishOptions{
			Repo: labelTestRepo, WorkDir: "/w", Branch: "feat/x", IssueNumber: 5,
			Milestone: "m1", Title: "t", Body: "b", CoderProvider: "claude",
		})
		if !errors.Is(err, createErr) {
			t.Fatalf("err = %v, want %v", err, createErr)
		}
		if len(gh.calls) != 2 || !hasArgs(gh.calls[1], "api", "graphql") {
			t.Errorf("gh calls = %v, want the create and one lookup", gh.calls)
		}
	})
}

func TestAddAgentLabel(t *testing.T) {
	t.Run("returns attachment error", func(t *testing.T) {
		editErr := errors.New("forbidden")
		gh := labelGH{editErr: editErr}.fake()
		pub := newTestPublisher(t, gh, nil)
		if err := pub.addAgentLabel(context.Background(), labelTestRepo, labelTestURL, "claude", nil, nil); !errors.Is(err, editErr) {
			t.Errorf("err = %v, want wrapping %v", err, editErr)
		}
	})

	t.Run("empty provider is a no-op", func(t *testing.T) {
		gh := labelGH{}.fake()
		pub := newTestPublisher(t, gh, nil)
		if err := pub.addAgentLabel(context.Background(), labelTestRepo, labelTestURL, "", nil, nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(gh.calls) != 0 {
			t.Errorf("gh calls = %v", gh.calls)
		}
	})

	t.Run("invalid provider returns error without gh calls", func(t *testing.T) {
		gh := labelGH{}.fake()
		pub := newTestPublisher(t, gh, nil)
		if err := pub.addAgentLabel(context.Background(), labelTestRepo, labelTestURL, "a b", nil, nil); err == nil {
			t.Fatal("expected error for invalid provider")
		}
		if len(gh.calls) != 0 {
			t.Errorf("gh calls = %v", gh.calls)
		}
	})

	t.Run("created label carries provider color and description", func(t *testing.T) {
		gh := labelGH{}.fake()
		pub := newTestPublisher(t, gh, nil)
		if err := pub.addAgentLabel(context.Background(), labelTestRepo, labelTestURL, "codex", nil, nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n := countCalls(gh.calls, "--color", agentLabelColor("agent:codex"), "--description"); n != 1 {
			t.Errorf("label create args mismatch; calls %v", gh.calls)
		}
	})
}

func TestPublishPRCoderSettings(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model, effort string
		issue                         int
		want                          []string
	}{
		{"issue", "claude", "sonnet", "high", 5, []string{"agent:claude", "model:sonnet", "effort:high"}},
		{"archive", "agy", "gemini-4-neon-high", "high", 0, []string{"agent:antigravity", "model:gemini-4-neon-high", "effort:high"}},
		{"codex", "codex", "gpt-5.4", "medium", 5, []string{"agent:codex", "model:gpt-5.4", "effort:medium"}},
		{"default model", "claude", "", "medium", 5, []string{"agent:claude", "effort:medium"}},
		{"invalid list", "claude", "sonnet,agent:ready", "high", 5, []string{"agent:claude", "effort:high"}},
		{"long model", "claude", strings.Repeat("x", 45), "", 5, []string{"agent:claude"}},
		{"missing provider", "", "sonnet", "high", 5, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := labelGH{existing: `[{"name":"MODEL:sonnet"}]`}.fake()
			pub := newTestPublisher(t, gh, cleanGit("1"))
			url, err := pub.publishPR(context.Background(), publishOptions{
				Repo: labelTestRepo, WorkDir: "/w", Branch: "feat/x", IssueNumber: tc.issue, Milestone: "m1", Title: "t", Body: "b",
				CoderProvider: tc.provider, CoderModel: tc.model, CoderEffort: tc.effort,
			})
			if err != nil || url != labelTestURL {
				t.Fatalf("publish = %q, %v", url, err)
			}
			if countCalls(gh.calls, "--add-label") != len(tc.want) {
				t.Fatalf("unexpected labels: %v", gh.calls)
			}
			for _, label := range tc.want {
				if countCalls(gh.calls, "--add-label", label) != 1 {
					t.Errorf("missing label %q: %v", label, gh.calls)
				}
			}
			if countCalls(gh.calls, "label", "create", "model:sonnet") != 0 {
				t.Error("recreated existing model label")
			}
			assertNoMetadataOverwrite(t, gh.calls)
		})
	}
}

func TestPublishPRSettingLabelFailuresAreIndependent(t *testing.T) {
	gh := labelGH{editErr: errors.New("label denied")}.fake()
	pub := newTestPublisher(t, gh, cleanGit("1"))
	url, err := pub.publishPR(context.Background(), publishOptions{
		Repo: labelTestRepo, WorkDir: "/w", Branch: "feat/x", IssueNumber: 5, Title: "t", Body: "b",
		CoderProvider: "claude", CoderModel: "sonnet", CoderEffort: "high",
	})
	if err != nil || url != labelTestURL {
		t.Fatalf("publish = %q, %v", url, err)
	}
	for _, label := range []string{"agent:claude", "model:sonnet", "effort:high"} {
		if countCalls(gh.calls, "label", "create", label) != 1 || countCalls(gh.calls, "--add-label", label) != 1 {
			t.Errorf("missing attempt for %q: %v", label, gh.calls)
		}
	}
}
