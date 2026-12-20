package github

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// closingResponse is a healthy closing read: the eligibility fields of
// eligResponse, two comments (the first edited), three label events and the
// version data of the two requested comments.
func closingResponse() map[string]any {
	resp := eligResponse()
	pr := eligPRNode(resp)
	pr["comments"] = map[string]any{"totalCount": 2, "nodes": []any{map[string]any{"id": "IC_2"}}}
	pr["timelineItems"] = map[string]any{"totalCount": 27, "filteredCount": 3, "nodes": []any{map[string]any{"__typename": "UnlabeledEvent", "id": "LE_3"}}}
	author := map[string]any{"__typename": "User", "login": "factory-bot"}
	resp["data"].(map[string]any)["nodes"] = []any{
		map[string]any{"__typename": "IssueComment", "id": "IC_1", "createdAt": "2026-01-02T03:04:05Z", "lastEditedAt": "2026-01-02T04:00:00Z", "author": author},
		map[string]any{"__typename": "IssueComment", "id": "IC_2", "createdAt": "2026-01-02T03:05:05Z", "lastEditedAt": nil, "author": author},
	}
	return resp
}

func closingFetch(t *testing.T, ids []string, tweak func(resp map[string]any)) (PRClosingEvidence, []string, error) {
	t.Helper()
	resp := closingResponse()
	if tweak != nil {
		tweak(resp)
	}
	out, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	gh, calls := routeGH(t, func([]string) (string, error) { return string(out), nil })
	ev, err := gh.FetchPRClosingEvidence(context.Background(), eligRepo, eligPR, ids)
	var query string
	if len(*calls) == 1 {
		query = argValue((*calls)[0], "query")
	}
	return ev, []string{query}, err
}

func TestFetchPRClosingEvidenceReadsEligibilityAndIdentities(t *testing.T) {
	ev, q, err := closingFetch(t, []string{"IC_1", "IC_2"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Evidence.HeadSHA != eligHead || ev.Evidence.Viewer.Login != "factory-bot" || !ev.Evidence.Draft || ev.Evidence.Mergeable != MergeableClean {
		t.Fatalf("evidence = %+v", ev.Evidence)
	}
	if ev.CommentCount != 2 || ev.LastCommentID != "IC_2" || ev.LabelEventCount != 3 || ev.LastLabelEventID != "LE_3" {
		t.Fatalf("identities = %+v", ev)
	}
	want := []PRCommentVersion{
		{ID: "IC_1", Author: PRActor{Login: "factory-bot", Type: "User"}, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Edited: true, LastEditedAt: time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)},
		{ID: "IC_2", Author: PRActor{Login: "factory-bot", Type: "User"}, CreatedAt: time.Date(2026, 1, 2, 3, 5, 5, 0, time.UTC)},
	}
	if !reflect.DeepEqual(ev.Comments, want) {
		t.Fatalf("versions = %+v\nwant      %+v", ev.Comments, want)
	}
	if !strings.Contains(q[0], `nodes(ids: ["IC_1", "IC_2"])`) || !strings.Contains(q[0], "latestOpinionatedReviews") {
		t.Errorf("query = %s", q[0])
	}
	if !strings.Contains(strings.Join(strings.Fields(q[0]), ""), "timelineItems(itemTypes:[LABELED_EVENT,UNLABELED_EVENT],last:1){filteredCountnodes{") {
		t.Errorf("label count must select filteredCount: %s", q[0])
	}
}

func TestFetchPRClosingEvidenceWithoutHistory(t *testing.T) {
	ev, q, err := closingFetch(t, nil, func(resp map[string]any) {
		pr := eligPRNode(resp)
		pr["comments"] = map[string]any{"totalCount": 0, "nodes": []any{}}
		pr["timelineItems"] = map[string]any{"totalCount": 5, "filteredCount": 0, "nodes": []any{}}
		delete(resp["data"].(map[string]any), "nodes")
	})
	if err != nil || ev.CommentCount != 0 || ev.LastCommentID != "" || ev.LabelEventCount != 0 || ev.LastLabelEventID != "" || len(ev.Comments) != 0 {
		t.Fatalf("evidence = %+v, %v", ev, err)
	}
	if strings.Contains(q[0], "nodes(ids") {
		t.Errorf("a query without comments selects nodes(ids:): %s", q[0])
	}
}

func TestFetchPRPromotionClosingEvidenceUsesFilteredCountAndReviewSubmission(t *testing.T) {
	for _, tc := range []struct {
		name         string
		state        string
		submittedAt  any
		lastEditedAt any
		wantErr      error
	}{
		{"submitted after label", "COMMENTED", stamp(3), nil, nil},
		{"edited review", "COMMENTED", stamp(3), stamp(4), nil},
		{"submission out of order", "COMMENTED", stamp(1), nil, ErrInconsistent},
		{"pending review", "PENDING", stamp(3), nil, ErrIncomplete},
		{"no submission", "COMMENTED", nil, nil, ErrIncomplete},
		{"missing edit field", "COMMENTED", stamp(3), nil, ErrIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := closingResponse()
			review := map[string]any{
				"id": "R_1", "__typename": "PullRequestReview",
				"createdAt": stamp(0), "submittedAt": tc.submittedAt, "state": tc.state, "lastEditedAt": tc.lastEditedAt,
			}
			if tc.name == "missing edit field" {
				delete(review, "lastEditedAt")
			}
			// The production query aliases the filtered count to totalCount,
			// which lets the regular single-page bounds check decode it.
			eligPRNode(resp)["promotionEvents"] = map[string]any{
				"totalCount": 2, "pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{labelFixture(2, false), review},
			}
			out, err := json.Marshal(resp)
			if err != nil {
				t.Fatal(err)
			}
			gh, calls := routeGH(t, func([]string) (string, error) { return string(out), nil })
			got, err := gh.FetchPRPromotionClosingEvidence(context.Background(), eligRepo, eligPR, []string{"IC_1", "IC_2"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("read = %+v, %v, want %v", got, err, tc.wantErr)
			}
			if tc.wantErr == nil {
				if len(got.PromotionEvents) != 2 || got.PromotionEvents[1].At.Format(time.RFC3339) != tc.submittedAt {
					t.Fatalf("timeline = %+v", got.PromotionEvents)
				}
				edit := got.PromotionEvents[1].LastEditedAt
				if tc.lastEditedAt == nil && !edit.IsZero() || tc.lastEditedAt != nil && edit.Format(time.RFC3339) != tc.lastEditedAt {
					t.Errorf("last edit = %v, want %v", edit, tc.lastEditedAt)
				}
			} else if !reflect.DeepEqual(got, PRClosingEvidence{}) {
				t.Fatalf("a failed read returned %+v", got)
			}
			q := strings.Join(strings.Fields(argValue((*calls)[0], "query")), "")
			if !strings.Contains(q, "PULL_REQUEST_REVIEW]){totalCount:filteredCountpageInfo{") ||
				!strings.Contains(q, "...onPullRequestReview{submittedAtstatelastEditedAt}") {
				t.Errorf("promotion query must select the filtered count, review submission and review edit: %s", q)
			}
		})
	}
}

func TestFetchPRClosingEvidenceFailsClosed(t *testing.T) {
	ids := []string{"IC_1", "IC_2"}
	for name, tc := range map[string]struct {
		tweak func(map[string]any)
		want  error
	}{
		"deleted comment":      {func(r map[string]any) { r["data"].(map[string]any)["nodes"].([]any)[1] = nil }, ErrIncomplete},
		"missing comment node": {func(r map[string]any) { n := r["data"].(map[string]any); n["nodes"] = n["nodes"].([]any)[:1] }, ErrIncomplete},
		"not an issue comment": {func(r map[string]any) {
			r["data"].(map[string]any)["nodes"].([]any)[0].(map[string]any)["__typename"] = "PullRequest"
		}, ErrInconsistent},
		"another comment": {func(r map[string]any) { r["data"].(map[string]any)["nodes"].([]any)[0].(map[string]any)["id"] = "IC_9" }, ErrInconsistent},
		"no edit field": {func(r map[string]any) {
			delete(r["data"].(map[string]any)["nodes"].([]any)[0].(map[string]any), "lastEditedAt")
		}, ErrIncomplete},
		"no author": {func(r map[string]any) {
			r["data"].(map[string]any)["nodes"].([]any)[0].(map[string]any)["author"] = nil
		}, ErrIncomplete},
		"bad time": {func(r map[string]any) {
			r["data"].(map[string]any)["nodes"].([]any)[0].(map[string]any)["createdAt"] = "yesterday"
		}, ErrIncomplete},
		"edited before created": {func(r map[string]any) {
			r["data"].(map[string]any)["nodes"].([]any)[0].(map[string]any)["lastEditedAt"] = "2025-01-01T00:00:00Z"
		}, ErrInconsistent},
		"comment count missing":  {func(r map[string]any) { eligPRNode(r)["comments"] = map[string]any{"nodes": []any{}} }, ErrIncomplete},
		"newest comment missing": {func(r map[string]any) { eligPRNode(r)["comments"].(map[string]any)["nodes"] = []any{} }, ErrIncomplete},
		"newest comment no ID": {func(r map[string]any) {
			eligPRNode(r)["comments"].(map[string]any)["nodes"] = []any{map[string]any{"id": ""}}
		}, ErrIncomplete},
		"history identities gone": {func(r map[string]any) { delete(eligPRNode(r), "timelineItems") }, ErrIncomplete},
		"label filtered count missing": {func(r map[string]any) {
			delete(eligPRNode(r)["timelineItems"].(map[string]any), "filteredCount")
		}, ErrIncomplete},
		"newest item not a label": {func(r map[string]any) {
			eligPRNode(r)["timelineItems"].(map[string]any)["nodes"].([]any)[0].(map[string]any)["__typename"] = "ClosedEvent"
		}, ErrInconsistent},
		"eligibility incomplete": {func(r map[string]any) { delete(eligPRNode(r), "mergeable") }, ErrIncomplete},
		"other pull request":     {func(r map[string]any) { eligPRNode(r)["number"] = 8 }, ErrInconsistent},
	} {
		t.Run(name, func(t *testing.T) {
			ev, _, err := closingFetch(t, ids, tc.tweak)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !reflect.DeepEqual(ev, PRClosingEvidence{}) {
				t.Errorf("a failed read returned %+v", ev)
			}
			// Only a deleted comment is settled by reading the history again.
			if got := errors.Is(err, ErrCommentMissing); got != (name == "deleted comment") {
				t.Errorf("errors.Is(err, ErrCommentMissing) = %v", got)
			}
		})
	}
}

func TestFetchPRClosingEvidenceRejectsBadRequests(t *testing.T) {
	many := make([]string, ClosingMaxComments+1)
	for i := range many {
		many[i] = "IC_" + strings.Repeat("a", 3) + string(rune('A'+i%26)) + string(rune('a'+i/26))
	}
	for name, ids := range map[string][]string{
		"too many":     many,
		"repeated":     {"IC_1", "IC_1"},
		"quote":        {`IC_1"`},
		"space":        {"IC 1"},
		"empty":        {""},
		"brace":        {"IC_1}"},
		"newline":      {"IC_1\n"},
		"too long":     {strings.Repeat("a", 201)},
		"backslash":    {`IC_\1`},
		"unicode":      {"IC_é"},
		"injection":    {`x"]) { id } } query { viewer { login`},
		"closing quot": {`"`},
	} {
		t.Run(name, func(t *testing.T) {
			gh, calls := routeGH(t, func([]string) (string, error) { t.Fatal("a bad request reached gh"); return "", nil })
			if _, err := gh.FetchPRClosingEvidence(context.Background(), eligRepo, eligPR, ids); err == nil {
				t.Error("accepted")
			}
			if len(*calls) != 0 {
				t.Errorf("calls = %v", *calls)
			}
		})
	}
	gh, _ := routeGH(t, func([]string) (string, error) { return "", nil })
	if _, err := gh.FetchPRClosingEvidence(context.Background(), "bad", eligPR, nil); err == nil {
		t.Error("bad repository accepted")
	}
	if _, err := gh.FetchPRClosingEvidence(context.Background(), eligRepo, 0, nil); err == nil {
		t.Error("bad number accepted")
	}
}

func TestFetchPRClosingEvidenceCancellationAndFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	gh, calls := routeGH(t, func([]string) (string, error) { return "", nil })
	if _, err := gh.FetchPRClosingEvidence(ctx, eligRepo, eligPR, nil); !errors.Is(err, context.Canceled) || len(*calls) != 0 {
		t.Errorf("err = %v, calls = %v", err, *calls)
	}
	boom := errors.New("gh: HTTP 502")
	gh, _ = routeGH(t, func([]string) (string, error) { return "", boom })
	ev, err := gh.FetchPRClosingEvidence(context.Background(), eligRepo, eligPR, nil)
	if !errors.Is(err, boom) || !reflect.DeepEqual(ev, PRClosingEvidence{}) {
		t.Errorf("ev = %+v, err = %v", ev, err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	out, _ := json.Marshal(closingResponse())
	gh, _ = routeGH(t, func([]string) (string, error) { cancel(); return string(out), nil })
	if _, err := gh.FetchPRClosingEvidence(ctx, eligRepo, eligPR, []string{"IC_1", "IC_2"}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel during the read: err = %v", err)
	}
}
