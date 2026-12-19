package github

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

const createdURL = "https://github.com/o/r/pull/16"

func baseCreateRequest() CreatePRRequest {
	return CreatePRRequest{
		Repo: "o/r", Head: "feat/x", Base: "main", Title: "feat: x", Body: "body\n\nCloses #5",
	}
}

func TestCreatePRCommand(t *testing.T) {
	prefix := []string{
		"pr", "create", "--repo", "o/r", "--head", "feat/x", "--base", "main",
		"--title", "feat: x", "--body", "body\n\nCloses #5",
	}
	tests := []struct {
		name   string
		mutate func(*CreatePRRequest)
		extra  []string
	}{
		{name: "required flags only", mutate: func(*CreatePRRequest) {}},
		{name: "milestone", mutate: func(r *CreatePRRequest) { r.Milestone = "release/1.0" }, extra: []string{"--milestone", "release/1.0"}},
		{name: "draft", mutate: func(r *CreatePRRequest) { r.Draft = true }, extra: []string{"--draft"}},
		{
			name:   "milestone before draft",
			mutate: func(r *CreatePRRequest) { r.Milestone = "m"; r.Draft = true },
			extra:  []string{"--milestone", "m", "--draft"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gh, calls := installGH(t, func([]string) (string, error) { return createdURL + "\n", nil })
			req := baseCreateRequest()
			tc.mutate(&req)
			got, err := gh.CreatePR(context.Background(), req)
			if err != nil || got != createdURL {
				t.Fatalf("CreatePR = %q, %v; want %q", got, err, createdURL)
			}
			want := [][]string{append(append([]string(nil), prefix...), tc.extra...)}
			if !reflect.DeepEqual(*calls, want) {
				t.Errorf("gh calls = %q, want %q", *calls, want)
			}
		})
	}
}

func TestCreatePRErrors(t *testing.T) {
	t.Run("gh failure is wrapped and not retried", func(t *testing.T) {
		lost := errors.New("response lost")
		gh, calls := installGH(t, func([]string) (string, error) { return createdURL, lost })
		got, err := gh.CreatePR(context.Background(), baseCreateRequest())
		if got != "" || !errors.Is(err, lost) || err.Error() != "gh pr create: response lost" {
			t.Fatalf("CreatePR = %q, %v", got, err)
		}
		if len(*calls) != 1 {
			t.Errorf("gh calls = %v, want a single attempt", *calls)
		}
	})

	t.Run("output without a URL quotes it", func(t *testing.T) {
		gh, calls := installGH(t, func([]string) (string, error) { return "created", nil })
		got, err := gh.CreatePR(context.Background(), baseCreateRequest())
		want := `gh pr create returned unexpected output: "created"`
		if got != "" || err == nil || err.Error() != want {
			t.Fatalf("CreatePR = %q, %v; want error %q", got, err, want)
		}
		if len(*calls) != 1 {
			t.Errorf("gh calls = %v, want a single attempt", *calls)
		}
	})

	t.Run("quoted output is cut at 200 bytes with an ellipsis", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			out  string
			want string
		}{
			{"exactly 200 bytes", strings.Repeat("a", 200), strings.Repeat("a", 200)},
			{"201 bytes", strings.Repeat("a", 201), strings.Repeat("a", 200) + "…"},
			{"cuts bytes, not runes", strings.Repeat("é", 150), strings.Repeat("é", 100) + "…"},
		} {
			gh, _ := installGH(t, func([]string) (string, error) { return tc.out, nil })
			_, err := gh.CreatePR(context.Background(), baseCreateRequest())
			if want := fmt.Sprintf("gh pr create returned unexpected output: %q", tc.want); err == nil || err.Error() != want {
				t.Errorf("%s: error = %v, want %q", tc.name, err, want)
			}
		}
	})

	t.Run("passes the context to gh", func(t *testing.T) {
		type key struct{}
		ctx := context.WithValue(context.Background(), key{}, "v")
		var seen any
		c := NewClient(func(ctx context.Context, _ ...string) (string, error) {
			seen = ctx.Value(key{})
			return createdURL, nil
		})
		if _, err := c.CreatePR(ctx, baseCreateRequest()); err != nil || seen != "v" {
			t.Fatalf("err=%v, context value=%v", err, seen)
		}
	})
}

func TestExtractCreatedPRURL(t *testing.T) {
	for _, tc := range []struct {
		name, out, want string
	}{
		{"first URL line", "Working...\nCreating pull request...\n" + createdURL + "\nhint: ...", createdURL},
		{"trims whitespace and CR", "  " + createdURL + "\r\n", createdURL},
		{"first of several", "http://example.com/a\nhttps://github.com/o/r/pull/2", "http://example.com/a"},
		{"URL inside a sentence is ignored", "see " + createdURL, ""},
		{"empty", "", ""},
	} {
		if got := extractCreatedPRURL(tc.out); got != tc.want {
			t.Errorf("%s: extractCreatedPRURL() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestIssueMilestone(t *testing.T) {
	t.Run("command and trimmed title", func(t *testing.T) {
		gh, calls := installGH(t, func([]string) (string, error) {
			return `{"milestone":{"title":"  release/1.0 "}}`, nil
		})
		got, err := gh.IssueMilestone(context.Background(), "o/r", 5)
		if err != nil || got != "release/1.0" {
			t.Fatalf("IssueMilestone = %q, %v", got, err)
		}
		want := [][]string{{"issue", "view", "5", "--repo", "o/r", "--json", "milestone"}}
		if !reflect.DeepEqual(*calls, want) {
			t.Errorf("gh calls = %q, want %q", *calls, want)
		}
	})

	t.Run("no milestone", func(t *testing.T) {
		for _, out := range []string{`{"milestone":null}`, `{}`} {
			gh, _ := installGH(t, func([]string) (string, error) { return out, nil })
			if got, err := gh.IssueMilestone(context.Background(), "o/r", 5); err != nil || got != "" {
				t.Errorf("%s: IssueMilestone = %q, %v", out, got, err)
			}
		}
	})

	t.Run("errors are returned unwrapped", func(t *testing.T) {
		boom := errors.New("boom")
		gh, _ := installGH(t, func([]string) (string, error) { return "", boom })
		if got, err := gh.IssueMilestone(context.Background(), "o/r", 5); got != "" || !errors.Is(err, boom) || err.Error() != "boom" {
			t.Errorf("gh failure: IssueMilestone = %q, %v; want the runner error itself", got, err)
		}
		gh, _ = installGH(t, func([]string) (string, error) { return "not json", nil })
		if got, err := gh.IssueMilestone(context.Background(), "o/r", 5); got != "" || err == nil {
			t.Errorf("bad JSON: IssueMilestone = %q, %v; want a decode error", got, err)
		}
	})
}

// createOwnerGH serves one client's repository only. A command naming another
// repository means state leaked between Clients.
type createOwnerGH struct {
	repo string

	mu    sync.Mutex
	calls [][]string
}

func (g *createOwnerGH) run(_ context.Context, args ...string) (string, error) {
	g.mu.Lock()
	g.calls = append(g.calls, append([]string(nil), args...))
	g.mu.Unlock()
	if !strings.Contains(strings.Join(args, " "), g.repo) {
		return "", fmt.Errorf("gh %v: request for another repository than %s", args, g.repo)
	}
	if hasSeq(args, "issue", "view") {
		return `{"milestone":{"title":"` + g.repo + `"}}`, nil
	}
	return "https://github.com/" + g.repo + "/pull/1\n", nil
}

func TestCreatePRIsIndependentUnderConcurrency(t *testing.T) {
	const clients, rounds = 8, 20
	fakes := make([]*createOwnerGH, clients)
	var wg sync.WaitGroup
	errs := make(chan error, clients*rounds*2)
	for i := range fakes {
		fakes[i] = &createOwnerGH{repo: fmt.Sprintf("owner%d/r", i)}
		wg.Add(1)
		go func(g *createOwnerGH) {
			defer wg.Done()
			c := NewClient(g.run)
			ctx := context.Background()
			for r := 0; r < rounds; r++ {
				ms, err := c.IssueMilestone(ctx, g.repo, r+1)
				if err != nil || ms != g.repo {
					errs <- fmt.Errorf("%s: IssueMilestone = %q, %w", g.repo, ms, err)
				}
				got, err := c.CreatePR(ctx, CreatePRRequest{
					Repo: g.repo, Head: "feat/x", Base: "main", Title: "t", Body: "b", Milestone: ms,
				})
				if want := "https://github.com/" + g.repo + "/pull/1"; err != nil || got != want {
					errs <- fmt.Errorf("%s: CreatePR = %q, %w; want %q", g.repo, got, err, want)
				}
			}
		}(fakes[i])
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for _, g := range fakes {
		if want := rounds * 2; len(g.calls) != want {
			t.Errorf("%s ran %d commands, want %d", g.repo, len(g.calls), want)
		}
	}
}
