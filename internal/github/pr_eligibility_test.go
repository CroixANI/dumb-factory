package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const (
	eligRepo = "o/r"
	eligPR   = 7
	eligHead = "0123456789abcdef0123456789abcdef01234567"
)

// eligResponse is the response of a healthy Draft factory PR. Tests corrupt a
// copy of it, so every case differs from the baseline by exactly one thing.
func eligResponse() map[string]any {
	conn := func(nodes ...any) map[string]any {
		if nodes == nil {
			nodes = []any{}
		}
		return map[string]any{
			"totalCount": len(nodes),
			"pageInfo":   map[string]any{"hasNextPage": false, "endCursor": nil},
			"nodes":      nodes,
		}
	}
	return map[string]any{"data": map[string]any{
		"viewer": map[string]any{"__typename": "User", "login": "factory-bot"},
		"repository": map[string]any{"pullRequest": map[string]any{
			"number": eligPR, "url": "https://github.com/o/r/pull/7", "state": "OPEN", "isDraft": true,
			"baseRefName": "main", "headRefName": "feat/issue-3-x", "headRefOid": strings.ToUpper(eligHead),
			"isCrossRepository": false, "headRepository": map[string]any{"nameWithOwner": "o/r"},
			"author":    map[string]any{"__typename": "User", "login": "factory-bot"},
			"mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN",
			"labels":                   conn(map[string]any{"name": "agent:claude"}),
			"reviewRequests":           conn(),
			"latestOpinionatedReviews": conn(),
		}},
	}}
}

func eligPRNode(resp map[string]any) map[string]any {
	return resp["data"].(map[string]any)["repository"].(map[string]any)["pullRequest"].(map[string]any)
}

// eligFetch serves resp (after tweak) once and returns the evidence and the gh
// calls.
func eligFetch(t *testing.T, tweak func(resp map[string]any)) (PREligibilityEvidence, [][]string, error) {
	t.Helper()
	resp := eligResponse()
	if tweak != nil {
		tweak(resp)
	}
	out, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	gh, calls := routeGH(t, func([]string) (string, error) { return string(out), nil })
	ev, err := gh.FetchPREligibilityEvidence(context.Background(), eligRepo, eligPR)
	return ev, *calls, err
}

func TestFetchPREligibilityEvidenceReadsEverything(t *testing.T) {
	ev, calls, err := eligFetch(t, func(resp map[string]any) {
		pr := eligPRNode(resp)
		pr["labels"].(map[string]any)["nodes"] = []any{
			map[string]any{"name": "agent:claude"}, map[string]any{"name": "needs-human-review"},
		}
		pr["labels"].(map[string]any)["totalCount"] = 2
		pr["reviewRequests"].(map[string]any)["nodes"] = []any{
			map[string]any{"requestedReviewer": map[string]any{"__typename": "User", "login": "alice"}},
			map[string]any{"requestedReviewer": map[string]any{"__typename": "Team", "slug": "core"}},
		}
		pr["reviewRequests"].(map[string]any)["totalCount"] = 2
		pr["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{
			map[string]any{"state": "changes_requested", "author": map[string]any{"__typename": "User", "login": "bob"}},
		}
		pr["latestOpinionatedReviews"].(map[string]any)["totalCount"] = 1
	})
	if err != nil {
		t.Fatal(err)
	}
	want := PREligibilityEvidence{
		Repo: eligRepo, URL: "https://github.com/o/r/pull/7", Number: eligPR,
		Viewer: PRActor{Login: "factory-bot", Type: "User"}, Author: PRActor{Login: "factory-bot", Type: "User"},
		State: "OPEN", Draft: true, BaseRef: "main", HeadRef: "feat/issue-3-x", HeadSHA: eligHead,
		HeadRepo: "o/r", Mergeable: MergeableClean,
		Labels:         []string{"agent:claude", "needs-human-review"},
		ReviewRequests: []PRReviewer{{Type: "User", Name: "alice"}, {Type: "Team", Name: "core"}},
		Reviews:        []PRReview{{State: "CHANGES_REQUESTED", Author: PRActor{Login: "bob", Type: "User"}}},
	}
	if !reflect.DeepEqual(ev, want) {
		t.Fatalf("evidence = %+v\nwant     %+v", ev, want)
	}
	if !ev.HasLabel("NEEDS-human-review") || ev.HasLabel("automation-stopped") {
		t.Errorf("HasLabel is not case-insensitive and exact: %v", ev.Labels)
	}
	if len(calls) != 1 || !hasArgs(calls[0], "api", "graphql") || argValue(calls[0], "number") != "7" ||
		argValue(calls[0], "owner") != "o" || argValue(calls[0], "repo") != "r" {
		t.Fatalf("calls = %v; want one graphql read of o/r#7", calls)
	}
}

// TestFetchPREligibilityEvidenceKeepsUnsafeValues pins that a fork, a conflict
// and an unknown mergeability are evidence, not read errors: the consumer
// names them in its refusal.
func TestFetchPREligibilityEvidenceKeepsUnsafeValues(t *testing.T) {
	ev, _, err := eligFetch(t, func(resp map[string]any) {
		pr := eligPRNode(resp)
		pr["isCrossRepository"] = true
		pr["headRepository"] = map[string]any{"nameWithOwner": "fork/r"}
		pr["mergeable"] = "conflicting"
		pr["state"] = "merged"
		pr["author"] = map[string]any{"__typename": "Bot", "login": "factory-bot"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ev.CrossRepository || ev.HeadRepo != "fork/r" || ev.Mergeable != MergeableConflicting ||
		ev.State != "MERGED" || ev.Author.Type != "Bot" {
		t.Fatalf("evidence = %+v", ev)
	}
	ev, _, err = eligFetch(t, func(resp map[string]any) {
		pr := eligPRNode(resp)
		pr["isCrossRepository"] = true
		pr["headRepository"] = nil // deleted fork
		pr["mergeable"] = "UNKNOWN"
	})
	if err != nil || ev.HeadRepo != "" || !ev.CrossRepository || ev.Mergeable != MergeableUnknown {
		t.Fatalf("deleted fork: evidence = %+v, %v", ev, err)
	}
}

func TestFetchPREligibilityEvidenceRejectsMissingOrContradictoryData(t *testing.T) {
	setPR := func(key string, v any) func(map[string]any) {
		return func(resp map[string]any) { eligPRNode(resp)[key] = v }
	}
	conn := func(field string, mutate func(c map[string]any)) func(map[string]any) {
		return func(resp map[string]any) { mutate(eligPRNode(resp)[field].(map[string]any)) }
	}
	for _, tc := range []struct {
		name    string
		tweak   func(map[string]any)
		wantErr error
	}{
		{"viewer missing", func(r map[string]any) { r["data"].(map[string]any)["viewer"] = nil }, ErrIncomplete},
		{"viewer login blank", func(r map[string]any) {
			r["data"].(map[string]any)["viewer"] = map[string]any{"__typename": "User", "login": ""}
		}, ErrIncomplete},
		{"pull request missing", func(r map[string]any) { r["data"].(map[string]any)["repository"].(map[string]any)["pullRequest"] = nil }, ErrIncomplete},
		{"graphql errors", func(r map[string]any) { r["errors"] = []any{map[string]any{"message": "boom"}} }, ErrIncomplete},
		{"another number", setPR("number", 8), ErrInconsistent},
		{"another url", setPR("url", "https://github.com/o/r/pull/8"), ErrInconsistent},
		{"another repository url", setPR("url", "https://github.com/x/y/pull/7"), ErrInconsistent},
		{"url missing", setPR("url", nil), ErrIncomplete},
		{"state missing", setPR("state", nil), ErrIncomplete},
		{"draft missing", setPR("isDraft", nil), ErrIncomplete},
		{"base missing", setPR("baseRefName", ""), ErrIncomplete},
		{"branch missing", setPR("headRefName", ""), ErrIncomplete},
		{"head missing", setPR("headRefOid", nil), ErrIncomplete},
		{"head not a commit", setPR("headRefOid", "abc123"), ErrInconsistent},
		{"cross repository missing", setPR("isCrossRepository", nil), ErrIncomplete},
		{"author missing", setPR("author", nil), ErrIncomplete},
		{"author login blank", setPR("author", map[string]any{"__typename": "User", "login": ""}), ErrIncomplete},
		{"mergeable missing", setPR("mergeable", nil), ErrIncomplete},
		{"labels missing", setPR("labels", nil), ErrIncomplete},
		{"labels without count", conn("labels", func(c map[string]any) { delete(c, "totalCount") }), ErrIncomplete},
		{"labels without nodes", conn("labels", func(c map[string]any) { c["nodes"] = nil }), ErrIncomplete},
		{"labels page flag missing", conn("labels", func(c map[string]any) { delete(c, "pageInfo") }), ErrIncomplete},
		{"labels more pages", conn("labels", func(c map[string]any) {
			c["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "c1"}
			c["totalCount"] = 101
		}), ErrIncomplete},
		{"labels fewer than counted", conn("labels", func(c map[string]any) { c["totalCount"] = 2 }), ErrIncomplete},
		{"labels more than counted", conn("labels", func(c map[string]any) { c["totalCount"] = 0 }), ErrInconsistent},
		{"label blank", conn("labels", func(c map[string]any) { c["nodes"] = []any{map[string]any{"name": " "}} }), ErrIncomplete},
		{"label repeated", conn("labels", func(c map[string]any) {
			c["nodes"] = []any{map[string]any{"name": "agent:claude"}, map[string]any{"name": "AGENT:claude"}}
			c["totalCount"] = 2
		}), ErrInconsistent},
		{"review requests missing", setPR("reviewRequests", nil), ErrIncomplete},
		{"review requests more pages", conn("reviewRequests", func(c map[string]any) {
			c["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "c1"}
			c["totalCount"] = 101
		}), ErrIncomplete},
		{"review request without reviewer", conn("reviewRequests", func(c map[string]any) {
			c["nodes"] = []any{map[string]any{"requestedReviewer": nil}}
			c["totalCount"] = 1
		}), ErrIncomplete},
		{"review request without name", conn("reviewRequests", func(c map[string]any) {
			c["nodes"] = []any{map[string]any{"requestedReviewer": map[string]any{"__typename": "User"}}}
			c["totalCount"] = 1
		}), ErrIncomplete},
		{"reviews missing", setPR("latestOpinionatedReviews", nil), ErrIncomplete},
		{"reviews more pages", conn("latestOpinionatedReviews", func(c map[string]any) {
			c["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "c1"}
			c["totalCount"] = 101
		}), ErrIncomplete},
		{"review without state", conn("latestOpinionatedReviews", func(c map[string]any) {
			c["nodes"] = []any{map[string]any{"author": map[string]any{"__typename": "User", "login": "bob"}}}
			c["totalCount"] = 1
		}), ErrIncomplete},
		{"review without author", conn("latestOpinionatedReviews", func(c map[string]any) {
			c["nodes"] = []any{map[string]any{"state": "APPROVED", "author": nil}}
			c["totalCount"] = 1
		}), ErrIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev, _, err := eligFetch(t, tc.tweak)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v; want %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(ev, PREligibilityEvidence{}) {
				t.Fatalf("partial evidence returned with an error: %+v", ev)
			}
		})
	}
}

func TestFetchPREligibilityEvidenceTransportAndArguments(t *testing.T) {
	lost := errors.New("network down")
	gh, calls := routeGH(t, func([]string) (string, error) { return "", lost })
	if ev, err := gh.FetchPREligibilityEvidence(context.Background(), eligRepo, eligPR); !errors.Is(err, lost) || !reflect.DeepEqual(ev, PREligibilityEvidence{}) {
		t.Fatalf("read failure = %+v, %v", ev, err)
	}
	gh, _ = routeGH(t, func([]string) (string, error) { return "not json", nil })
	if _, err := gh.FetchPREligibilityEvidence(context.Background(), eligRepo, eligPR); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("undecodable response error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n := len(*calls)
	if _, err := gh.FetchPREligibilityEvidence(ctx, eligRepo, eligPR); !errors.Is(err, context.Canceled) || len(*calls) != n {
		t.Fatalf("canceled read = %v with %d new calls", err, len(*calls)-n)
	}
	for _, repo := range []string{"", "r", "o/", "o/r/x"} {
		if _, err := gh.FetchPREligibilityEvidence(context.Background(), repo, eligPR); err == nil {
			t.Errorf("repository %q accepted", repo)
		}
	}
	if _, err := gh.FetchPREligibilityEvidence(context.Background(), eligRepo, 0); err == nil {
		t.Error("pull request number 0 accepted")
	}
	if len(*calls) != n {
		t.Fatalf("invalid arguments reached gh: %v", (*calls)[n:])
	}
}

// TestFetchPREligibilityEvidenceCanceledAfterRead pins that a response that
// arrives after cancellation is discarded.
func TestFetchPREligibilityEvidenceCanceledAfterRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	out, _ := json.Marshal(eligResponse())
	gh := NewClient(func(context.Context, ...string) (string, error) {
		cancel()
		return string(out), nil
	})
	ev, err := gh.FetchPREligibilityEvidence(ctx, eligRepo, eligPR)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(ev, PREligibilityEvidence{}) {
		t.Fatalf("evidence = %+v, error = %v", ev, err)
	}
}

func TestFetchPREligibilityEvidenceAtLabelLimit(t *testing.T) {
	var labels []any
	for i := 0; i < 100; i++ {
		labels = append(labels, map[string]any{"name": fmt.Sprintf("l%d", i)})
	}
	ev, _, err := eligFetch(t, func(resp map[string]any) {
		c := eligPRNode(resp)["labels"].(map[string]any)
		c["nodes"], c["totalCount"] = labels, 100
	})
	if err != nil || len(ev.Labels) != 100 {
		t.Fatalf("100 labels: %d, %v", len(ev.Labels), err)
	}
}
