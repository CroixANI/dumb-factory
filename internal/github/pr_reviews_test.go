package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	reviewsHead  = "0123456789abcdef0123456789abcdef01234567"
	reviewsOther = "89abcdef0123456789abcdef0123456789abcdef"
)

type reviewsFake struct {
	t       *testing.T
	reviews []map[string]any
	tweak   func(page int, resp map[string]any)
	fail    func(page int) error
	calls   int
}

func reviewNode(id int, login, typ, state, submitted, commit string) map[string]any {
	n := map[string]any{"databaseId": id, "state": state, "submittedAt": nil, "commit": nil, "author": nil,
		"body": "do not keep this text"}
	if submitted != "" {
		n["submittedAt"] = submitted
	}
	if commit != "" {
		n["commit"] = map[string]any{"oid": commit}
	}
	if login != "" {
		n["author"] = map[string]any{"__typename": typ, "login": login}
	}
	return n
}

func (f *reviewsFake) run(_ context.Context, args ...string) (string, error) {
	f.calls++
	if args[0] != "api" || args[1] != "graphql" || !strings.Contains(argValue(args, "query"), "reviews(first:100") {
		f.t.Fatalf("unexpected gh call %v", args)
	}
	if argValue(args, "owner") != "o" || argValue(args, "name") != "r" || argValue(args, "number") != "7" {
		f.t.Fatalf("unexpected variables %v", args)
	}
	start := 0
	if c := argValue(args, "endCursor"); c != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(c, "c"))
		if err != nil {
			f.t.Fatalf("unexpected cursor %q", c)
		}
		start = n
	}
	page := start/reviewPageSize + 1
	if f.fail != nil {
		if err := f.fail(page); err != nil {
			return "", err
		}
	}
	end := min(start+reviewPageSize, len(f.reviews))
	nodes := append([]map[string]any{}, f.reviews[min(start, end):end]...)
	info := map[string]any{"hasNextPage": end < len(f.reviews), "endCursor": nil}
	if end < len(f.reviews) {
		info["endCursor"] = "c" + strconv.Itoa(end)
	}
	resp := map[string]any{"data": map[string]any{
		"viewer":    map[string]any{"login": "factory"},
		"rateLimit": map[string]any{"remaining": 4000, "resetAt": "2026-12-25T11:00:00Z"},
		"repository": map[string]any{"pullRequest": map[string]any{
			"number": 7, "url": "https://github.com/o/r/pull/7", "headRefOid": reviewsHead,
			"repository": map[string]any{"nameWithOwner": "o/r"},
			"reviews":    map[string]any{"totalCount": len(f.reviews), "pageInfo": info, "nodes": nodes},
		}},
	}}
	if f.tweak != nil {
		f.tweak(page, resp)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(raw), nil
}

func reviewsPR(resp map[string]any) map[string]any {
	return resp["data"].(map[string]any)["repository"].(map[string]any)["pullRequest"].(map[string]any)
}

func TestFetchPRReviewsPaginates(t *testing.T) {
	f := &reviewsFake{t: t}
	for i := 1; i <= 150; i++ {
		f.reviews = append(f.reviews, reviewNode(i, "user"+strconv.Itoa(i), "User", "COMMENTED", "2026-12-25T10:00:00Z", reviewsHead))
	}
	f.reviews = append(f.reviews,
		reviewNode(151, "", "", "COMMENTED", "2026-12-25T10:01:00Z", reviewsHead),
		reviewNode(152, "factory", "User", "PENDING", "", reviewsOther),
		reviewNode(153, "Alice", "User", "approved", "2026-12-25T10:02:00+01:00", "not-a-commit"))
	got, err := NewClient(f.run).FetchPRReviews(context.Background(), "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if f.calls != 2 || len(got.Reviews) != 153 || got.HeadSHA != reviewsHead || got.Viewer != "factory" ||
		got.URL != "https://github.com/o/r/pull/7" || got.Number != 7 {
		t.Fatalf("got %d reviews in %d calls: %+v", len(got.Reviews), f.calls, got)
	}
	if got.RateLimit == nil || got.RateLimit.Remaining != 4000 || !got.RateLimit.ResetAt.Equal(time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("rate limit = %+v", got.RateLimit)
	}
	ghost, pending, odd := got.Reviews[150], got.Reviews[151], got.Reviews[152]
	if ghost.Author != (PRActor{}) || !ghost.Submitted() {
		t.Errorf("ghost review = %+v", ghost)
	}
	if pending.Submitted() || pending.CommitID != reviewsOther {
		t.Errorf("pending review = %+v", pending)
	}
	if odd.State != "APPROVED" || odd.CommitID != "" || !odd.SubmittedAt.Equal(time.Date(2026, 12, 25, 9, 2, 0, 0, time.UTC)) {
		t.Errorf("review without a valid commit = %+v", odd)
	}
}

func TestFetchPRReviewsRejectsPartialAndInconsistentPages(t *testing.T) {
	many := func() []map[string]any {
		var out []map[string]any
		for i := 1; i <= 120; i++ {
			out = append(out, reviewNode(i, "u", "User", "COMMENTED", "2026-12-25T10:00:00Z", reviewsHead))
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		tweak func(page int, resp map[string]any)
		fail  func(page int) error
		want  error
	}{
		{"short final page", func(page int, resp map[string]any) {
			if page == 2 {
				conn := reviewsPR(resp)["reviews"].(map[string]any)
				conn["nodes"] = conn["nodes"].([]map[string]any)[:5]
			}
		}, nil, ErrIncomplete},
		{"head changed between pages", func(page int, resp map[string]any) {
			if page == 2 {
				reviewsPR(resp)["headRefOid"] = reviewsOther
			}
		}, nil, ErrInconsistent},
		{"count changed between pages", func(page int, resp map[string]any) {
			if page == 2 {
				reviewsPR(resp)["reviews"].(map[string]any)["totalCount"] = 121
			}
		}, nil, ErrInconsistent},
		{"duplicate review", func(page int, resp map[string]any) {
			if page == 2 {
				conn := reviewsPR(resp)["reviews"].(map[string]any)
				conn["nodes"].([]map[string]any)[0]["databaseId"] = 1
			}
		}, nil, ErrInconsistent},
		{"missing page info", func(_ int, resp map[string]any) {
			delete(reviewsPR(resp)["reviews"].(map[string]any), "pageInfo")
		}, nil, ErrIncomplete},
		{"review without id", func(_ int, resp map[string]any) {
			reviewsPR(resp)["reviews"].(map[string]any)["nodes"].([]map[string]any)[0]["databaseId"] = nil
		}, nil, ErrIncomplete},
		{"another pull request", func(_ int, resp map[string]any) {
			reviewsPR(resp)["url"] = "https://github.com/o/r/pull/8"
		}, nil, ErrInconsistent},
		{"missing viewer", func(_ int, resp map[string]any) {
			delete(resp["data"].(map[string]any), "viewer")
		}, nil, ErrIncomplete},
		{"graphql rate limit", func(page int, resp map[string]any) {
			if page == 2 {
				resp["errors"] = []map[string]any{{"type": "RATE_LIMITED", "message": "API rate limit exceeded"}}
			}
		}, nil, ErrRateLimited},
		{"cli rate limit", nil, func(page int) error {
			if page == 2 {
				return errors.New("exit status 1: gh: API rate limit exceeded for user ID 1")
			}
			return nil
		}, ErrRateLimited},
		{"forbidden", nil, func(int) error { return errors.New("exit status 1: gh: Forbidden (HTTP 403)") }, ErrForbidden},
		{"undecodable", func(_ int, resp map[string]any) {
			resp["data"] = "broken"
		}, nil, ErrIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &reviewsFake{t: t, reviews: many(), tweak: tc.tweak, fail: tc.fail}
			_, err := NewClient(f.run).FetchPRReviews(context.Background(), "o/r", 7)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFetchPRReviewsValidatesArguments(t *testing.T) {
	c := NewClient(func(context.Context, ...string) (string, error) {
		return "", fmt.Errorf("unexpected call")
	})
	if _, err := c.FetchPRReviews(context.Background(), "bad", 7); err == nil {
		t.Error("invalid repository accepted")
	}
	if _, err := c.FetchPRReviews(context.Background(), "o/r", 0); err == nil {
		t.Error("invalid number accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.FetchPRReviews(ctx, "o/r", 7); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled read = %v", err)
	}
}
