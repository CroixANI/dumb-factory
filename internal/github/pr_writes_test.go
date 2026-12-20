package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// okGH answers every command successfully: gh label list returns a valid
// empty JSON list and all other commands return no output.
func okGH(args []string) (string, error) {
	if hasSeq(args, "label", "list") {
		return "[]", nil
	}
	return "", nil
}

func hasSeq(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		if reflect.DeepEqual(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

func TestPRWriteHelpers(t *testing.T) {
	const repo, url = "o/r", "https://github.com/o/r/pull/7"

	tests := []struct {
		name string
		call func(c *Client) error
		want [][]string
	}{
		{
			name: "CommentPR",
			call: func(c *Client) error { return c.CommentPR(context.Background(), repo, url, "hello") },
			want: [][]string{{"pr", "comment", url, "--repo", repo, "--body", "hello"}},
		},
		{
			name: "ReadyPR",
			call: func(c *Client) error { return c.ReadyPR(context.Background(), repo, url) },
			want: [][]string{{"pr", "ready", url, "--repo", repo}},
		},
		{
			name: "AddPRLabelIf",
			call: func(c *Client) error {
				return c.AddPRLabelIf(context.Background(), repo, url, "automation-stopped", nil)
			},
			want: [][]string{
				{"label", "list", "--repo", repo, "--search", "automation-stopped", "--json", "name", "--limit", "1000"},
				{"label", "create", "automation-stopped", "--repo", repo, "--color", "d93f0b"},
				{"pr", "edit", url, "--repo", repo, "--add-label", "automation-stopped"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gh, calls := installGH(t, okGH)
			if err := tc.call(gh); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(*calls, tc.want) {
				t.Errorf("gh calls = %v, want %v", *calls, tc.want)
			}
		})

		t.Run(tc.name+" wraps error", func(t *testing.T) {
			ghErr := errors.New("boom")
			gh, _ := installGH(t, func([]string) (string, error) { return "", ghErr })
			if err := tc.call(gh); !errors.Is(err, ghErr) {
				t.Errorf("err = %v, want wrapping %v", err, ghErr)
			}
		})
	}
}

func TestPRWriteErrorMessages(t *testing.T) {
	const repo, url = "o/r", "https://github.com/o/r/pull/7"
	boom := errors.New("boom")
	failing := func(t *testing.T) *Client {
		gh, _ := installGH(t, func([]string) (string, error) { return "", boom })
		return gh
	}
	if got, want := failing(t).CommentPR(context.Background(), repo, url, "x").Error(), "gh pr comment "+url+": boom"; got != want {
		t.Errorf("CommentPR error = %q, want %q", got, want)
	}
	if got, want := failing(t).ReadyPR(context.Background(), repo, url).Error(), "gh pr ready "+url+": boom"; got != want {
		t.Errorf("ReadyPR error = %q, want %q", got, want)
	}
	gh, _ := installGH(t, func(args []string) (string, error) {
		if hasSeq(args, "pr", "edit") {
			return "", boom
		}
		return "[]", nil
	})
	want := "gh pr edit " + url + " --add-label automation-stopped: boom"
	if err := gh.AddPRLabelIf(context.Background(), repo, url, "automation-stopped", nil); err == nil || err.Error() != want {
		t.Errorf("AddPRLabelIf error = %v, want %q", err, want)
	}
}

func TestRemovePRLabelOnceUsesOnlyTheEscapedTarget(t *testing.T) {
	const repo, label = "o/r", "Risk / #1?"
	boom := errors.New("delete response lost")
	want := [][]string{{"api", "--hostname", "github.com", "--method", "DELETE", "repos/o/r/issues/7/labels/Risk%20%2F%20%231%3F"}}
	for _, responseErr := range []error{nil, boom} {
		gh, calls := installGH(t, func([]string) (string, error) { return "", responseErr })
		err := gh.RemovePRLabelOnce(context.Background(), repo, 7, label)
		if !errors.Is(err, responseErr) || !reflect.DeepEqual(*calls, want) {
			t.Fatalf("remove = %v, calls = %v, want %v and %v", err, *calls, responseErr, want)
		}
	}

	for _, tc := range []struct {
		repo   string
		number int
		label  string
	}{
		{"../r", 7, label},
		{repo, 0, label},
		{repo, 7, " "},
		{repo, 7, ".."},
	} {
		gh, calls := installGH(t, okGH)
		if err := gh.RemovePRLabelOnce(context.Background(), tc.repo, tc.number, tc.label); err == nil || len(*calls) != 0 {
			t.Fatalf("invalid target %+v: err = %v, calls = %v", tc, err, *calls)
		}
	}
}

func TestAddPRLabelIfGuard(t *testing.T) {
	const repo, url = "o/r", "https://github.com/o/r/pull/7"

	t.Run("checks after label preparation and before the edit", func(t *testing.T) {
		gh, calls := installGH(t, okGH)
		var seen [][]string
		err := gh.AddPRLabelIf(context.Background(), repo, url, "automation-stopped", func(context.Context) error {
			seen = append([][]string(nil), *calls...)
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(seen) != 2 || !hasSeq(seen[0], "label", "list") || !hasSeq(seen[1], "label", "create") ||
			len(*calls) != 3 || !hasSeq((*calls)[2], "pr", "edit") {
			t.Errorf("guard saw %v; all calls %v", seen, *calls)
		}
	})

	t.Run("does not attach after a guard error", func(t *testing.T) {
		gh, calls := installGH(t, okGH)
		denied := errors.New("PR changed")
		err := gh.AddPRLabelIf(context.Background(), repo, url, "automation-stopped", func(context.Context) error { return denied })
		if !errors.Is(err, denied) || err.Error() != denied.Error() {
			t.Fatalf("err = %v, want the guard error unchanged", err)
		}
		for _, call := range *calls {
			if hasSeq(call, "pr", "edit") {
				t.Errorf("label attached despite the guard error: %v", *calls)
			}
		}
	})

	t.Run("guard receives the caller context and its cancellation denies the edit", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gh, calls := installGH(t, okGH)
		err := gh.AddPRLabelIf(ctx, repo, url, "automation-stopped", func(c context.Context) error {
			if c != ctx {
				t.Error("guard did not receive the caller context")
			}
			cancel()
			return c.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if countSeq(*calls, "pr", "edit") != 0 {
			t.Errorf("label attached after cancellation: %v", *calls)
		}
	})

	t.Run("label create failure is ignored", func(t *testing.T) {
		gh, calls := installGH(t, func(args []string) (string, error) {
			if hasSeq(args, "label", "create") {
				return "", errors.New("no permission")
			}
			return okGH(args)
		})
		if err := gh.AddPRLabelIf(context.Background(), repo, url, "automation-stopped", nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(*calls) != 3 {
			t.Errorf("gh calls = %v", *calls)
		}
	})
}

func TestAddPRLabelNilLogger(t *testing.T) {
	const repo, url = "o/r", "https://github.com/o/r/pull/7"
	var logs strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	gh, calls := installGH(t, func(args []string) (string, error) {
		if hasSeq(args, "label", "list") {
			return "", errors.New("rate limited")
		}
		if hasSeq(args, "label", "create") {
			return "", errors.New("forbidden")
		}
		return "", nil
	})
	guarded := 0
	label := PRLabel{Name: "agent:codex", Color: "0e8a16"}
	err := gh.AddPRLabel(context.Background(), repo, url, label, nil, func(context.Context) error {
		guarded++
		if countSeq(*calls, "pr", "edit") != 0 || countSeq(*calls, "label", "create") != 1 {
			t.Errorf("guard ran out of order after failed preparation: %v", *calls)
		}
		return nil
	})
	if err != nil || guarded != 1 || countSeq(*calls, "--add-label", "agent:codex") != 1 {
		t.Fatalf("err=%v guarded=%d calls=%v", err, guarded, *calls)
	}
	if !strings.Contains(logs.String(), "could not ensure label exists; attempting to attach anyway") {
		t.Errorf("preparation failure not logged on slog.Default: %q", logs.String())
	}

	denied := errors.New("PR changed")
	*calls = nil
	err = gh.AddPRLabel(context.Background(), repo, url, label, nil, func(context.Context) error { return denied })
	if !errors.Is(err, denied) || countSeq(*calls, "pr", "edit") != 0 {
		t.Fatalf("err=%v calls=%v; want guard denial without attach", err, *calls)
	}
}

func countSeq(calls [][]string, want ...string) int {
	n := 0
	for _, c := range calls {
		if hasSeq(c, want...) {
			n++
		}
	}
	return n
}

func TestAddPRLabelPreparation(t *testing.T) {
	const repo, url = "o/r", "https://github.com/o/r/pull/7"
	label := PRLabel{Name: "agent:codex", Color: "0e8a16", Description: "authored by codex"}
	run := func(t *testing.T, respond func([]string) (string, error)) ([][]string, string, error) {
		t.Helper()
		gh, calls := installGH(t, respond)
		var logs strings.Builder
		logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		err := gh.AddPRLabel(context.Background(), repo, url, label, logger, nil)
		return *calls, logs.String(), err
	}

	t.Run("existing label matched case-insensitively is not created", func(t *testing.T) {
		calls, logs, err := run(t, func(args []string) (string, error) {
			if hasSeq(args, "label", "list") {
				return `[{"name":"Agent:CODEX"}]`, nil
			}
			return okGH(args)
		})
		if err != nil || countSeq(calls, "label", "create") != 0 || countSeq(calls, "--add-label", "agent:codex") != 1 || logs != "" {
			t.Errorf("err=%v calls=%v logs=%q", err, calls, logs)
		}
	})

	t.Run("create carries color and description and never force", func(t *testing.T) {
		calls, _, err := run(t, okGH)
		want := []string{"label", "create", "agent:codex", "--repo", repo, "--color", "0e8a16", "--description", "authored by codex"}
		if err != nil || len(calls) != 3 || !reflect.DeepEqual(calls[1], want) {
			t.Errorf("err=%v calls=%v", err, calls)
		}
		for _, c := range calls {
			if hasSeq(c, "--force") {
				t.Errorf("forced call: %v", c)
			}
		}
	})

	t.Run("create failure after an empty lookup is logged and attach still runs", func(t *testing.T) {
		calls, logs, err := run(t, func(args []string) (string, error) {
			if hasSeq(args, "label", "create") {
				return "", errors.New("forbidden")
			}
			return okGH(args)
		})
		if err != nil || countSeq(calls, "label", "list") != 1 || countSeq(calls, "label", "create") != 1 ||
			countSeq(calls, "--add-label", "agent:codex") != 1 {
			t.Errorf("err=%v calls=%v", err, calls)
		}
		if !strings.Contains(logs, "gh label create agent:codex: forbidden") || strings.Contains(logs, "look up label") {
			t.Errorf("unexpected log: %s", logs)
		}
	})

	t.Run("failed lookup still attempts create and logs both errors", func(t *testing.T) {
		calls, logs, err := run(t, func(args []string) (string, error) {
			switch {
			case hasSeq(args, "label", "list"):
				return "", errors.New("rate limited")
			case hasSeq(args, "label", "create"):
				return "", errors.New("exists")
			}
			return okGH(args)
		})
		if err != nil || countSeq(calls, "label", "create") != 1 || countSeq(calls, "--add-label", "agent:codex") != 1 {
			t.Errorf("err=%v calls=%v", err, calls)
		}
		for _, want := range []string{"could not ensure label exists; attempting to attach anyway", "look up label agent:codex", "gh label list: rate limited", "gh label create: exists"} {
			if !strings.Contains(logs, want) {
				t.Errorf("log missing %q: %s", want, logs)
			}
		}
	})

	t.Run("undecodable lookup falls back to a successful create without logging", func(t *testing.T) {
		calls, logs, err := run(t, func(args []string) (string, error) {
			if hasSeq(args, "label", "list") {
				return "not json", nil
			}
			return okGH(args)
		})
		if err != nil || countSeq(calls, "label", "create") != 1 || logs != "" {
			t.Errorf("err=%v calls=%v logs=%s", err, calls, logs)
		}
	})
}

// labelOwnerGH serves one client's labels only. A command naming another
// client's repo, PR or label means state leaked between Clients.
type labelOwnerGH struct {
	repo string

	mu    sync.Mutex
	calls [][]string
}

func (g *labelOwnerGH) run(_ context.Context, args ...string) (string, error) {
	g.mu.Lock()
	g.calls = append(g.calls, append([]string(nil), args...))
	g.mu.Unlock()
	if !strings.Contains(strings.Join(args, " "), g.repo) {
		return "", fmt.Errorf("gh %v: request for another repository than %s", args, g.repo)
	}
	if hasSeq(args, "label", "list") {
		return "[]", nil
	}
	return "", nil
}

func TestPRWritesAreIndependentUnderConcurrency(t *testing.T) {
	const clients, rounds = 8, 20
	fakes := make([]*labelOwnerGH, clients)
	var wg sync.WaitGroup
	errs := make(chan error, clients*rounds*3)
	for i := range fakes {
		fakes[i] = &labelOwnerGH{repo: fmt.Sprintf("owner%d/r", i)}
		wg.Add(1)
		go func(g *labelOwnerGH) {
			defer wg.Done()
			c := NewClient(g.run)
			ctx := context.Background()
			url := "https://github.com/" + g.repo + "/pull/7"
			for r := 0; r < rounds; r++ {
				for _, err := range []error{
					c.CommentPR(ctx, g.repo, url, "hi"),
					c.ReadyPR(ctx, g.repo, url),
					c.AddPRLabelIf(ctx, g.repo, url, "automation-stopped", nil),
				} {
					if err != nil {
						errs <- fmt.Errorf("%s: %w", g.repo, err)
					}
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
		if want := rounds * 5; len(g.calls) != want {
			t.Errorf("%s ran %d commands, want %d", g.repo, len(g.calls), want)
		}
	}
}
