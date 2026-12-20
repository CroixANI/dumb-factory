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
	historyRepo = "o/r"
	historyPR   = 7
	historyHead = "0123456789abcdef0123456789abcdef01234567"
)

var historyEpoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// historyFake is a fake gh that serves one pull request's comments and label
// events over GraphQL, in pages of historyPageSize. The fake pages like
// GitHub: the opaque cursor "o<N>" starts at item N. tweak can corrupt any
// response; kind is "comments", "labels" or "final" (the closing identity
// and count read) and page counts from 1 within a kind.
type historyFake struct {
	t        *testing.T
	comments []map[string]any
	labels   []map[string]any
	tweak    func(kind string, page int, resp map[string]any)
	calls    [][]string
	err      func(kind string, page int) error
}

func (f *historyFake) run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	query := ""
	for _, a := range args {
		if q, ok := strings.CutPrefix(a, "query="); ok {
			query = strings.Join(strings.Fields(q), "")
		}
	}
	kind, items := "final", []map[string]any(nil)
	switch {
	case strings.Contains(query, "comments(first:100"):
		kind, items = "comments", f.comments
	case strings.Contains(query, "timelineItems(itemTypes:[LABELED_EVENT,UNLABELED_EVENT],first:100"):
		kind, items = "labels", f.labels
	case !strings.Contains(query, "first:1)"):
		f.t.Fatalf("unrecognized query: %s", query)
	}
	start := 0
	if c := argValue(args, "endCursor"); c != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(c, "o"))
		if err != nil || !strings.HasPrefix(c, "o") {
			f.t.Fatalf("unexpected cursor %q", c)
		}
		start = n
	}
	page := start/historyPageSize + 1
	if f.err != nil {
		if err := f.err(kind, page); err != nil {
			return "", err
		}
	}
	pr := map[string]any{
		"number": historyPR, "url": "https://github.com/o/r/pull/7", "headRefOid": historyHead,
		"repository": map[string]any{"nameWithOwner": historyRepo},
	}
	if kind == "final" {
		pr["comments"] = map[string]any{"totalCount": len(f.comments)}
		pr["timelineItems"] = map[string]any{"totalCount": len(f.labels) + 10, "filteredCount": len(f.labels)}
	} else {
		end := min(start+historyPageSize, len(items))
		nodes := append([]map[string]any{}, items[min(start, end):end]...)
		info := map[string]any{"hasNextPage": end < len(items), "endCursor": nil}
		if end < len(items) {
			info["endCursor"] = "o" + strconv.Itoa(end)
		}
		if kind == "labels" {
			pr["timelineItems"] = map[string]any{"totalCount": len(items) + 10, "filteredCount": len(items) - start, "pageInfo": info, "nodes": nodes}
		} else {
			pr["comments"] = map[string]any{"totalCount": len(items), "pageInfo": info, "nodes": nodes}
		}
	}
	resp := map[string]any{"data": map[string]any{
		"viewer":     map[string]any{"login": "factory-bot"},
		"repository": map[string]any{"pullRequest": pr},
	}}
	if f.tweak != nil {
		f.tweak(kind, page, resp)
	}
	out, err := json.Marshal(resp)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(out), nil
}

func (f *historyFake) client() *Client { return NewClient(f.run) }

func (f *historyFake) fetch() (PRHistory, error) {
	return f.client().FetchPRHistory(context.Background(), historyRepo, historyPR, historyHead)
}

func respPR(resp map[string]any) map[string]any {
	return resp["data"].(map[string]any)["repository"].(map[string]any)["pullRequest"].(map[string]any)
}

func respConn(resp map[string]any, field string) map[string]any {
	return respPR(resp)[field].(map[string]any)
}

func respNodes(resp map[string]any, field string) []map[string]any {
	return respConn(resp, field)["nodes"].([]map[string]any)
}

func respData(resp map[string]any) map[string]any { return resp["data"].(map[string]any) }

func stamp(i int) string {
	return historyEpoch.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
}

func commentFixture(i int) map[string]any {
	return map[string]any{
		"id": fmt.Sprintf("IC_%d", i), "body": fmt.Sprintf("comment %d", i),
		"createdAt": stamp(i), "lastEditedAt": nil,
		"author": map[string]any{"__typename": "User", "login": "factory-bot"},
	}
}

func labelFixture(i int, removed bool) map[string]any {
	typ := "LabeledEvent"
	if removed {
		typ = "UnlabeledEvent"
	}
	return map[string]any{
		"__typename": typ, "id": fmt.Sprintf("LE_%d", i), "createdAt": stamp(i),
		"actor": map[string]any{"__typename": "User", "login": "reviewer"},
		"label": map[string]any{"name": fmt.Sprintf("label-%d", i)},
	}
}

func newHistoryFake(t *testing.T, comments, labels int) *historyFake {
	f := &historyFake{t: t}
	for i := 0; i < comments; i++ {
		f.comments = append(f.comments, commentFixture(i))
	}
	for i := 0; i < labels; i++ {
		f.labels = append(f.labels, labelFixture(i, i%2 == 1))
	}
	return f
}

func TestFetchPRHistoryReturnsCompleteOrderedHistory(t *testing.T) {
	f := newHistoryFake(t, 250, 3)
	f.comments[1]["lastEditedAt"] = stamp(500)
	f.comments[2]["author"] = map[string]any{"__typename": "Bot", "login": "github-actions"}
	f.comments[3]["body"] = ""
	f.labels[2]["actor"] = map[string]any{"__typename": "Bot", "login": "dumb-factory"}

	h, err := f.fetch()
	if err != nil {
		t.Fatal(err)
	}
	if h.Repo != historyRepo || h.Number != historyPR || h.HeadSHA != historyHead || h.Viewer != "factory-bot" ||
		h.URL != "https://github.com/o/r/pull/7" {
		t.Fatalf("identity = %+v", h)
	}
	if len(h.Comments) != 250 || len(h.LabelEvents) != 3 {
		t.Fatalf("got %d comments and %d label events", len(h.Comments), len(h.LabelEvents))
	}
	for i, c := range h.Comments {
		if c.ID != fmt.Sprintf("IC_%d", i) {
			t.Fatalf("comment %d = %+v: order or IDs lost", i, c)
		}
	}
	c1, c2, c3 := h.Comments[1], h.Comments[2], h.Comments[3]
	if !c1.Edited || !c1.LastEditedAt.Equal(historyEpoch.Add(500*time.Minute)) || h.Comments[0].Edited || !h.Comments[0].LastEditedAt.IsZero() {
		t.Errorf("edit state lost: %+v / %+v", c1, h.Comments[0])
	}
	if c2.Author != (PRActor{Login: "github-actions", Type: "Bot"}) || c1.Author != (PRActor{Login: "factory-bot", Type: "User"}) {
		t.Errorf("author identities lost: %+v %+v", c1.Author, c2.Author)
	}
	if c3.Body != "" || h.Comments[0].Body != "comment 0" || !h.Comments[0].CreatedAt.Equal(historyEpoch) {
		t.Errorf("body or time lost: %+v", h.Comments[0])
	}
	l0, l1, l2 := h.LabelEvents[0], h.LabelEvents[1], h.LabelEvents[2]
	if l0.Removed || !l1.Removed || l2.Removed || l1.Label != "label-1" || l1.ID != "LE_1" ||
		l0.Actor != (PRActor{Login: "reviewer", Type: "User"}) || l2.Actor != (PRActor{Login: "dumb-factory", Type: "Bot"}) ||
		!l1.CreatedAt.Equal(historyEpoch.Add(time.Minute)) {
		t.Errorf("label events = %+v", h.LabelEvents)
	}
}

func TestFetchPRHistoryQueriesAreReadOnlyBoundedAndKeyedByIdentity(t *testing.T) {
	f := newHistoryFake(t, 101, 101)
	if _, err := f.fetch(); err != nil {
		t.Fatal(err)
	}
	// 2 comment pages, 2 label pages, 1 closing read.
	if len(f.calls) != 5 {
		t.Fatalf("%d gh calls, want 5: %q", len(f.calls), f.calls)
	}
	for i, call := range f.calls {
		if call[0] != "api" || call[1] != "graphql" {
			t.Fatalf("call %d is not a GraphQL read: %q", i, call)
		}
		joined := strings.Join(call, " ")
		for _, banned := range []string{"mutation", "--method", "-X", "POST", "PATCH", "DELETE", "--paginate", "--slurp"} {
			if strings.Contains(joined, banned) {
				t.Errorf("call %d contains %q: %q", i, banned, call)
			}
		}
		if argValue(call, "owner") != "o" || argValue(call, "name") != "r" || argValue(call, "number") != "7" {
			t.Errorf("call %d lacks repository coordinates: %q", i, call)
		}
		q := argValue(call, "query")
		for _, want := range []string{"viewer{login}", "nameWithOwner", "headRefOid", "number", "url"} {
			if !strings.Contains(strings.Join(strings.Fields(q), ""), want) {
				t.Errorf("call %d query lacks %q", i, want)
			}
		}
	}
	norm := func(i int) string { return strings.Join(strings.Fields(argValue(f.calls[i], "query")), "") }
	for _, want := range []string{"id", "body", "createdAt", "lastEditedAt", "author{__typename", "login", "pageInfo{hasNextPage", "endCursor", "after:$endCursor", "totalCount"} {
		if !strings.Contains(norm(0), want) {
			t.Errorf("comments query lacks %q: %s", want, norm(0))
		}
	}
	for _, want := range []string{"...onLabeledEvent{", "...onUnlabeledEvent{", "actor{__typename", "label{name}", "createdAt", "id", "after:$endCursor"} {
		if !strings.Contains(norm(2), want) {
			t.Errorf("label query lacks %q: %s", want, norm(2))
		}
	}
	for _, i := range []int{2, 3} {
		if !strings.Contains(norm(i), "first:100,after:$endCursor){filteredCountpageInfo{") || strings.Contains(norm(i), "totalCount") {
			t.Errorf("label page %d needs the count remaining after its cursor: %s", i-1, norm(i))
		}
	}
	if argValue(f.calls[0], "endCursor") != "" || argValue(f.calls[1], "endCursor") != "o100" ||
		argValue(f.calls[2], "endCursor") != "" || argValue(f.calls[3], "endCursor") != "o100" {
		t.Errorf("cursors = %q", f.calls)
	}
	if !strings.Contains(norm(4), "comments(first:1){totalCount}") ||
		!strings.Contains(norm(4), "timelineItems(itemTypes:[LABELED_EVENT,UNLABELED_EVENT],first:1){filteredCount}") ||
		strings.Contains(norm(4), "body") {
		t.Errorf("closing read = %s", norm(4))
	}
}

func TestFetchPRHistoryEmptyHistoryIsComplete(t *testing.T) {
	h, err := newHistoryFake(t, 0, 0).fetch()
	if err != nil {
		t.Fatal(err)
	}
	if h.Comments == nil || h.LabelEvents == nil || len(h.Comments) != 0 || len(h.LabelEvents) != 0 {
		t.Fatalf("history = %+v", h)
	}
}

func TestFetchPRHistoryDoesNotReadOrNeedNumericCommentIDs(t *testing.T) {
	f := newHistoryFake(t, 2, 0)
	// Modern comment IDs exceed GraphQL's 32-bit Int and databaseId may be null.
	f.tweak = func(kind string, _ int, resp map[string]any) {
		if kind == "comments" {
			for _, n := range respNodes(resp, "comments") {
				n["databaseId"] = nil
			}
		}
	}
	h, err := f.fetch()
	if err != nil || len(h.Comments) != 2 {
		t.Fatalf("history = %+v, %v", h, err)
	}
	for _, call := range f.calls {
		if strings.Contains(argValue(call, "query"), "databaseId") {
			t.Fatalf("query asks for databaseId: %q", call)
		}
	}
}

// TestFetchPRHistoryStopsReadingAtTheByteCap checks the cap is applied as
// pages arrive: the first page of the connection alone crosses it, so no
// later page is requested.
func TestFetchPRHistoryStopsReadingAtTheByteCap(t *testing.T) {
	for _, tc := range []struct {
		kind, field string
		calls       int
	}{
		{"comments", "comments", 1},
		{"labels", "timelineItems", 4}, // three comment pages, then one label page
	} {
		t.Run(tc.kind, func(t *testing.T) {
			f := newHistoryFake(t, 250, 250)
			pad := strings.Repeat("z", historyMaxTotalBytes/historyPageSize+1)
			f.tweak = func(kind string, page int, resp map[string]any) {
				if kind != tc.kind || page != 1 {
					return
				}
				for _, n := range respNodes(resp, tc.field) {
					n["padding"] = pad
				}
			}
			h, err := f.fetch()
			if !errors.Is(err, ErrIncomplete) || h.Comments != nil || h.LabelEvents != nil {
				t.Fatalf("history = %+v, error = %v", h, err)
			}
			if len(f.calls) != tc.calls {
				t.Fatalf("%d gh calls, want %d: kept reading past the byte cap", len(f.calls), tc.calls)
			}
		})
	}
}

func TestFetchPRHistoryExactPageBoundary(t *testing.T) {
	f := newHistoryFake(t, 100, 200)
	h, err := f.fetch()
	if err != nil || len(h.Comments) != 100 || len(h.LabelEvents) != 200 {
		t.Fatalf("history = %d/%d, %v", len(h.Comments), len(h.LabelEvents), err)
	}
}

func TestFetchPRHistoryAcceptsUppercaseHeadAndRepoCase(t *testing.T) {
	f := newHistoryFake(t, 1, 1)
	f.tweak = func(_ string, _ int, resp map[string]any) {
		pr := respPR(resp)
		pr["headRefOid"] = strings.ToUpper(historyHead)
		pr["repository"] = map[string]any{"nameWithOwner": "O/R"}
	}
	h, err := f.fetch()
	if err != nil || h.HeadSHA != historyHead || h.Repo != historyRepo {
		t.Fatalf("history = %+v, %v", h, err)
	}
}

func TestFetchPRHistoryRejectsBadInputWithoutCallingGH(t *testing.T) {
	for _, tc := range []struct {
		name, repo string
		number     int
		head       string
	}{
		{"repo without slash", "o", 7, historyHead},
		{"repo with extra path", "o/r/x", 7, historyHead},
		{"zero number", historyRepo, 0, historyHead},
		{"negative number", historyRepo, -1, historyHead},
		{"short head", historyRepo, 7, "0123abc"},
		{"empty head", historyRepo, 7, ""},
		{"uppercase head", historyRepo, 7, strings.ToUpper(historyHead)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHistoryFake(t, 0, 0)
			if _, err := f.client().FetchPRHistory(context.Background(), tc.repo, tc.number, tc.head); err == nil {
				t.Fatal("accepted")
			}
			if len(f.calls) != 0 {
				t.Fatalf("reached gh: %q", f.calls)
			}
		})
	}
}

// TestFetchPRHistoryFailsClosed covers every way a read can be partial,
// truncated, inconsistent or malformed. Each case must return an error and
// no history, never a partial one.
func TestFetchPRHistoryFailsClosed(t *testing.T) {
	type tweak = func(kind string, page int, resp map[string]any)
	only := func(wantKind string, wantPage int, fn func(resp map[string]any)) tweak {
		return func(kind string, page int, resp map[string]any) {
			if kind == wantKind && page == wantPage {
				fn(resp)
			}
		}
	}
	setComment := func(i int, key string, v any) tweak {
		return only("comments", 1, func(resp map[string]any) { respNodes(resp, "comments")[i][key] = v })
	}
	delComment := func(i int, key string) tweak {
		return only("comments", 1, func(resp map[string]any) { delete(respNodes(resp, "comments")[i], key) })
	}
	setLabel := func(i int, key string, v any) tweak {
		return only("labels", 1, func(resp map[string]any) { respNodes(resp, "timelineItems")[i][key] = v })
	}
	delLabel := func(i int, key string) tweak {
		return only("labels", 1, func(resp map[string]any) { delete(respNodes(resp, "timelineItems")[i], key) })
	}
	conn := func(kind string, page int, field string, fn func(c map[string]any)) tweak {
		return only(kind, page, func(resp map[string]any) { fn(respConn(resp, field)) })
	}
	pr := func(kind string, page int, fn func(pr map[string]any)) tweak {
		return only(kind, page, func(resp map[string]any) { fn(respPR(resp)) })
	}
	hugeBody := strings.Repeat("x", historyMaxCommentBytes+1)

	cases := []struct {
		name     string
		comments int
		labels   int
		tweak    tweak
		is       error // wanted sentinel; nil means any error
	}{
		// Viewer, repository, pull request and head identity.
		{"viewer missing", 2, 2, only("comments", 1, func(r map[string]any) { respData(r)["viewer"] = map[string]any{"login": ""} }), ErrIncomplete},
		{"viewer null", 2, 2, only("comments", 1, func(r map[string]any) { respData(r)["viewer"] = nil }), ErrIncomplete},
		{"viewer changes between comment pages", 150, 2, only("comments", 2, func(r map[string]any) { respData(r)["viewer"] = map[string]any{"login": "someone-else"} }), ErrInconsistent},
		{"viewer changes in label page", 2, 2, only("labels", 1, func(r map[string]any) { respData(r)["viewer"] = map[string]any{"login": "someone-else"} }), ErrInconsistent},
		{"viewer changes in closing read", 2, 2, only("final", 1, func(r map[string]any) { respData(r)["viewer"] = map[string]any{"login": "someone-else"} }), ErrInconsistent},
		{"repository wrong", 2, 2, pr("comments", 1, func(p map[string]any) { p["repository"] = map[string]any{"nameWithOwner": "x/y"} }), ErrInconsistent},
		{"repository missing", 2, 2, pr("comments", 1, func(p map[string]any) { delete(p, "repository") }), ErrIncomplete},
		{"repository changes mid-read", 150, 2, pr("comments", 2, func(p map[string]any) { p["repository"] = map[string]any{"nameWithOwner": "o/other"} }), ErrInconsistent},
		{"repository null", 2, 2, only("comments", 1, func(r map[string]any) { respData(r)["repository"] = nil }), ErrIncomplete},
		{"pull request null", 2, 2, only("comments", 1, func(r map[string]any) { respData(r)["repository"] = map[string]any{"pullRequest": nil} }), ErrIncomplete},
		{"pull number wrong", 2, 2, pr("comments", 1, func(p map[string]any) { p["number"] = 8 }), ErrInconsistent},
		{"pull number missing", 2, 2, pr("comments", 1, func(p map[string]any) { delete(p, "number") }), ErrIncomplete},
		{"pull URL wrong", 2, 2, pr("comments", 1, func(p map[string]any) { p["url"] = "https://github.com/o/r/pull/8" }), ErrInconsistent},
		{"pull URL foreign", 2, 2, pr("comments", 1, func(p map[string]any) { p["url"] = "https://github.com/x/y/pull/7" }), ErrInconsistent},
		{"pull URL missing", 2, 2, pr("comments", 1, func(p map[string]any) { delete(p, "url") }), ErrIncomplete},
		{"head differs from expectation", 2, 2, pr("comments", 1, func(p map[string]any) { p["headRefOid"] = strings.Repeat("a", 40) }), nil},
		{"head missing", 2, 2, pr("comments", 1, func(p map[string]any) { delete(p, "headRefOid") }), nil},
		{"head moves on later comment page", 150, 2, pr("comments", 2, func(p map[string]any) { p["headRefOid"] = strings.Repeat("a", 40) }), nil},
		{"head moves on label page", 2, 2, pr("labels", 1, func(p map[string]any) { p["headRefOid"] = strings.Repeat("a", 40) }), nil},
		{"head moves before closing read", 2, 2, pr("final", 1, func(p map[string]any) { p["headRefOid"] = strings.Repeat("a", 40) }), nil},

		// Pagination, truncation and counts.
		{"hasNextPage missing", 150, 2, conn("comments", 1, "comments", func(c map[string]any) { delete(c["pageInfo"].(map[string]any), "hasNextPage") }), ErrIncomplete},
		{"pageInfo missing", 2, 2, conn("comments", 1, "comments", func(c map[string]any) { delete(c, "pageInfo") }), ErrIncomplete},
		{"nodes missing", 2, 2, conn("comments", 1, "comments", func(c map[string]any) { delete(c, "nodes") }), ErrIncomplete},
		{"nodes null", 2, 2, conn("comments", 1, "comments", func(c map[string]any) { c["nodes"] = nil }), ErrIncomplete},
		{"next page without cursor", 150, 2, conn("comments", 1, "comments", func(c map[string]any) { c["pageInfo"].(map[string]any)["endCursor"] = nil }), ErrIncomplete},
		{"history ends before total", 150, 2, conn("comments", 2, "comments", func(c map[string]any) { c["nodes"] = c["nodes"].([]map[string]any)[:10] }), ErrIncomplete},
		{"first page claims no next page", 150, 2, conn("comments", 1, "comments", func(c map[string]any) { c["pageInfo"].(map[string]any)["hasNextPage"] = false }), ErrIncomplete},
		{"label history truncated", 2, 150, conn("labels", 2, "timelineItems", func(c map[string]any) { c["nodes"] = c["nodes"].([]map[string]any)[:1] }), ErrIncomplete},
		{"more nodes than total", 2, 2, conn("comments", 1, "comments", func(c map[string]any) { c["totalCount"] = 1 }), ErrInconsistent},
		{"totalCount missing", 2, 2, conn("comments", 1, "comments", func(c map[string]any) { delete(c, "totalCount") }), ErrIncomplete},
		{"totalCount negative", 2, 2, conn("comments", 1, "comments", func(c map[string]any) { c["totalCount"] = -1 }), ErrIncomplete},
		{"totalCount changes between pages", 150, 2, conn("comments", 2, "comments", func(c map[string]any) { c["totalCount"] = 151 }), ErrInconsistent},
		{"remaining label count changes between pages", 2, 150, conn("labels", 2, "timelineItems", func(c map[string]any) { c["filteredCount"] = 51 }), ErrInconsistent},
		{"label filtered count missing", 2, 2, conn("labels", 1, "timelineItems", func(c map[string]any) { delete(c, "filteredCount") }), ErrIncomplete},
		{"comment added during read", 2, 2, conn("final", 1, "comments", func(c map[string]any) { c["totalCount"] = 3 }), ErrInconsistent},
		{"label event added during read", 2, 2, conn("final", 1, "timelineItems", func(c map[string]any) { c["filteredCount"] = 3 }), ErrInconsistent},
		{"closing label filtered count missing", 2, 2, conn("final", 1, "timelineItems", func(c map[string]any) { delete(c, "filteredCount") }), ErrIncomplete},
		{"closing comment count missing", 2, 2, conn("final", 1, "comments", func(c map[string]any) { delete(c, "totalCount") }), ErrIncomplete},
		{"closing connection missing", 2, 2, pr("final", 1, func(p map[string]any) { delete(p, "timelineItems") }), ErrIncomplete},
		{"cursor repeats", 350, 2, conn("comments", 2, "comments", func(c map[string]any) { c["pageInfo"].(map[string]any)["endCursor"] = "o100" }), ErrInconsistent},
		{"page repeats", 350, 2, conn("comments", 2, "comments", func(c map[string]any) {
			var again []map[string]any
			for i := 0; i < 100; i++ {
				again = append(again, commentFixture(i))
			}
			c["nodes"] = again
		}), ErrInconsistent},
		{"empty page claims a next page", 150, 2, conn("comments", 2, "comments", func(c map[string]any) {
			c["nodes"] = []map[string]any{}
			c["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "o150"}
		}), ErrInconsistent},
		{"page larger than requested", 150, 2, conn("comments", 1, "comments", func(c map[string]any) {
			c["nodes"] = append(c["nodes"].([]map[string]any), commentFixture(999))
		}), ErrInconsistent},
		{"never ending history", historyMaxComments, 2, conn("comments", 10, "comments", func(c map[string]any) {
			c["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "o1000"}
		}), ErrInconsistent},

		// Excessive sizes.
		{"too many comments", historyMaxComments + 1, 2, nil, ErrIncomplete},
		{"too many label events", 2, historyMaxLabelEvents + 1, nil, ErrIncomplete},
		{"comment body too large", 2, 2, setComment(1, "body", hugeBody), ErrIncomplete},
		{"total body bytes too large", 40, 2, func(kind string, page int, resp map[string]any) {
			if kind == "comments" && page == 1 {
				body := strings.Repeat("y", historyMaxCommentBytes)
				for _, n := range respNodes(resp, "comments") {
					n["body"] = body
				}
			}
		}, ErrIncomplete},

		// Comment fields.
		{"comment id missing", 2, 2, delComment(1, "id"), ErrIncomplete},
		{"comment id empty", 2, 2, setComment(1, "id", ""), ErrIncomplete},
		{"comment body missing", 2, 2, delComment(1, "body"), ErrIncomplete},
		{"comment body null", 2, 2, setComment(1, "body", nil), ErrIncomplete},
		{"comment createdAt missing", 2, 2, delComment(1, "createdAt"), ErrIncomplete},
		{"comment createdAt malformed", 2, 2, setComment(1, "createdAt", "yesterday"), ErrIncomplete},
		{"comment lastEditedAt missing", 2, 2, delComment(1, "lastEditedAt"), ErrIncomplete},
		{"comment lastEditedAt malformed", 2, 2, setComment(1, "lastEditedAt", "later"), ErrIncomplete},
		{"comment edited before creation", 2, 2, setComment(1, "lastEditedAt", stamp(-5)), ErrInconsistent},
		{"comment author missing", 2, 2, delComment(1, "author"), ErrIncomplete},
		{"comment author null", 2, 2, setComment(1, "author", nil), ErrIncomplete},
		{"comment author login empty", 2, 2, setComment(1, "author", map[string]any{"__typename": "User", "login": ""}), ErrIncomplete},
		{"comment author type missing", 2, 2, setComment(1, "author", map[string]any{"login": "factory-bot"}), ErrIncomplete},
		{"comment not an object", 2, 2, only("comments", 1, func(r map[string]any) { respConn(r, "comments")["nodes"].([]map[string]any)[1] = nil }), ErrIncomplete},
		{"duplicate comment id", 3, 2, setComment(2, "id", "IC_0"), ErrInconsistent},
		{"comments out of order", 3, 2, setComment(2, "createdAt", stamp(-9)), ErrInconsistent},

		// Label event fields.
		{"label event type missing", 2, 2, delLabel(0, "__typename"), ErrIncomplete},
		{"label event type unknown", 2, 2, setLabel(0, "__typename", "ClosedEvent"), ErrIncomplete},
		{"label event id missing", 2, 2, delLabel(0, "id"), ErrIncomplete},
		{"label event createdAt missing", 2, 2, delLabel(0, "createdAt"), ErrIncomplete},
		{"label event createdAt malformed", 2, 2, setLabel(0, "createdAt", "x"), ErrIncomplete},
		{"label event actor null", 2, 2, setLabel(0, "actor", nil), ErrIncomplete},
		{"label event actor missing", 2, 2, delLabel(0, "actor"), ErrIncomplete},
		{"label event actor type missing", 2, 2, setLabel(0, "actor", map[string]any{"login": "reviewer"}), ErrIncomplete},
		{"label event label null", 2, 2, setLabel(0, "label", nil), ErrIncomplete},
		{"label event label name empty", 2, 2, setLabel(0, "label", map[string]any{"name": ""}), ErrIncomplete},
		{"duplicate label event id", 3, 3, setLabel(2, "id", "LE_0"), ErrInconsistent},
		{"label events out of order", 2, 3, setLabel(2, "createdAt", stamp(-9)), ErrInconsistent},

		// Response shape.
		{"GraphQL errors", 2, 2, only("comments", 1, func(r map[string]any) { r["errors"] = []map[string]any{{"message": "partial"}} }), ErrIncomplete},
		{"GraphQL errors on closing read", 2, 2, only("final", 1, func(r map[string]any) { r["errors"] = []map[string]any{{"message": "partial"}} }), ErrIncomplete},
		{"data missing", 2, 2, only("comments", 1, func(r map[string]any) { delete(r, "data") }), ErrIncomplete},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newHistoryFake(t, tc.comments, tc.labels)
			f.tweak = tc.tweak
			h, err := f.fetch()
			if err == nil {
				t.Fatalf("accepted: %d comments, %d label events", len(h.Comments), len(h.LabelEvents))
			}
			if h.Comments != nil || h.LabelEvents != nil || h.HeadSHA != "" {
				t.Fatalf("partial history returned with error: %+v", h)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("error = %v, want %v", err, tc.is)
			}
		})
	}
}

func TestFetchPRHistoryHeadMismatchIsTyped(t *testing.T) {
	f := newHistoryFake(t, 1, 1)
	other := strings.Repeat("b", 40)
	f.tweak = func(_ string, _ int, resp map[string]any) { respPR(resp)["headRefOid"] = other }
	_, err := f.fetch()
	var mismatch *HeadMismatchError
	if !errors.As(err, &mismatch) || mismatch.Published != other || mismatch.Local != historyHead ||
		mismatch.URL != "https://github.com/o/r/pull/7" {
		t.Fatalf("error = %v, want HeadMismatchError against the expected head", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("kept reading after a head mismatch: %d calls", len(f.calls))
	}
}

func TestFetchPRHistoryLaterPageFailureDiscardsEverything(t *testing.T) {
	lost := errors.New("connection reset")
	for _, tc := range []struct {
		kind string
		page int
	}{{"comments", 2}, {"labels", 1}, {"labels", 2}, {"final", 1}} {
		t.Run(fmt.Sprintf("%s page %d", tc.kind, tc.page), func(t *testing.T) {
			f := newHistoryFake(t, 150, 150)
			f.err = func(kind string, page int) error {
				if kind == tc.kind && page == tc.page {
					return lost
				}
				return nil
			}
			h, err := f.fetch()
			if !errors.Is(err, lost) || h.Comments != nil || h.LabelEvents != nil {
				t.Fatalf("history = %+v, error = %v", h, err)
			}
		})
	}
}

func TestFetchPRHistoryUndecodableOutputIsIncomplete(t *testing.T) {
	for name, out := range map[string]string{
		"empty": "", "not JSON": "<html>", "array": "[]", "null data": `{"data":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			gh := NewClient(func(context.Context, ...string) (string, error) { return out, nil })
			h, err := gh.FetchPRHistory(context.Background(), historyRepo, historyPR, historyHead)
			if !errors.Is(err, ErrIncomplete) || h.Comments != nil {
				t.Fatalf("history = %+v, error = %v", h, err)
			}
		})
	}
}

func TestFetchPRHistoryStopsOnCancellation(t *testing.T) {
	t.Run("before the first call", func(t *testing.T) {
		f := newHistoryFake(t, 250, 1)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		h, err := f.client().FetchPRHistory(ctx, historyRepo, historyPR, historyHead)
		if !errors.Is(err, context.Canceled) || h.Comments != nil || len(f.calls) != 0 {
			t.Fatalf("history = %+v, error = %v, calls = %d", h, err, len(f.calls))
		}
	})
	// 250 comments are three pages and 150 label events two, then one closing
	// read; cancellation must stop the very next call.
	for _, tc := range []struct {
		kind  string
		page  int
		calls int
	}{{"comments", 2, 2}, {"labels", 1, 4}, {"labels", 2, 5}, {"final", 1, 6}} {
		t.Run(fmt.Sprintf("during %s page %d", tc.kind, tc.page), func(t *testing.T) {
			f := newHistoryFake(t, 250, 150)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.tweak = func(kind string, page int, _ map[string]any) {
				// The response is valid and arrives after cancellation.
				if kind == tc.kind && page == tc.page {
					cancel()
				}
			}
			h, err := f.client().FetchPRHistory(ctx, historyRepo, historyPR, historyHead)
			if !errors.Is(err, context.Canceled) || h.Comments != nil || h.LabelEvents != nil {
				t.Fatalf("history = %+v, error = %v", h, err)
			}
			if len(f.calls) != tc.calls {
				t.Fatalf("%d gh calls, want %d: cancellation did not stop reading", len(f.calls), tc.calls)
			}
		})
	}
}

func TestFetchPRHistoryClientsAreIndependent(t *testing.T) {
	a, b := newHistoryFake(t, 2, 1), newHistoryFake(t, 5, 4)
	ha, errA := a.fetch()
	hb, errB := b.fetch()
	if errA != nil || errB != nil || len(ha.Comments) != 2 || len(hb.Comments) != 5 || len(a.calls) != 3 || len(b.calls) != 3 {
		t.Fatalf("a = %+v %v, b = %+v %v", ha, errA, hb, errB)
	}
}
