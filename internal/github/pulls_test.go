package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func installGH(t *testing.T, fn func(args []string) (string, error)) (*Client, *[][]string) {
	t.Helper()
	var calls [][]string
	return NewClient(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, args)
		return fn(args)
	}), &calls
}

func restPRJSON(n int, draft bool) string {
	return fmt.Sprintf(`{"number":%d,"html_url":"https://github.com/o/r/pull/%d","draft":%t,`+
		`"head":{"ref":"feat/issue-%d-x","sha":"ABC","repo":{"full_name":"o/r"}},"base":{"ref":"main"},`+
		`"labels":[{"name":"agent:claude"}]}`, n, n, draft, n)
}

func TestListOpenPRsFollowsEveryPage(t *testing.T) {
	first := make([]string, restPerPage)
	for i := range first {
		first[i] = restPRJSON(restPerPage+1-i, false)
	}
	gh, calls := installGH(t, func(args []string) (string, error) {
		if strings.HasSuffix(args[1], "&page=1") {
			return "[" + strings.Join(first, ",") + "]", nil
		}
		return "[" + restPRJSON(500, true) + `,{"number":501,"html_url":"u","head":{"ref":"x","sha":"d","repo":null},"base":{"ref":"main"}}]`, nil
	})
	prs, err := gh.ListOpenPRs(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != restPerPage+2 || len(*calls) != 2 {
		t.Fatalf("got %d PRs in %d calls", len(prs), len(*calls))
	}
	if prs[0].Number != 2 || prs[len(prs)-1].Number != 501 {
		t.Fatalf("not sorted: first=%d last=%d", prs[0].Number, prs[len(prs)-1].Number)
	}
	p := prs[0]
	if p.HeadRef != "feat/issue-2-x" || p.HeadSHA != "abc" || p.HeadRepo != "o/r" || p.BaseRef != "main" ||
		!p.HasLabel("AGENT:CLAUDE") || !p.HasLabelPrefix("agent:") || p.HasLabel("other") {
		t.Fatalf("pr = %+v", p)
	}
	if !prs[len(prs)-2].Draft || prs[len(prs)-1].HeadRepo != "" {
		t.Fatalf("draft or deleted head repo not decoded: %+v", prs[len(prs)-2:])
	}
}

func TestListOpenPRsFailsOnPartialData(t *testing.T) {
	gh, _ := installGH(t, func([]string) (string, error) { return "", errors.New("HTTP 502") })
	if _, err := gh.ListOpenPRs(context.Background(), "o", "r"); err == nil {
		t.Fatal("failed page accepted")
	}
}

func TestListOpenPRsKeepsDraftAndMilestoneEvidence(t *testing.T) {
	ready := restPRJSON(1, false)
	missingDraft := strings.Replace(restPRJSON(2, false), `"draft":false,`, "", 1)
	nullDraft := strings.Replace(restPRJSON(3, false), `"draft":false`, `"draft":null`, 1)
	archive := strings.TrimSuffix(ready, "}") + `,"milestone":{"number":5}}`
	gh, _ := installGH(t, func([]string) (string, error) {
		return "[" + strings.Join([]string{archive, missingDraft, nullDraft}, ",") + "]", nil
	})
	prs, err := gh.ListOpenPRs(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 3 || !prs[0].DraftKnown || prs[0].Draft || prs[0].MilestoneNumber != 5 ||
		prs[1].DraftKnown || prs[2].DraftKnown || prs[1].MilestoneNumber != 0 {
		t.Fatalf("listing = %+v", prs)
	}
}

func TestListOpenPRsTellsMissingFieldsFromEmptyOnes(t *testing.T) {
	const pr = `{"number":1,"head":{"ref":"x","repo":{"full_name":"Example-Org/Widget-App"}},"labels":[{"name":"archive"}]}`
	cases := map[string]struct {
		old, replacement string
		headRepo         string
		headRepoKnown    bool
		labelsKnown      bool
	}{
		"complete":        {"", "", "Example-Org/Widget-App", true, true},
		"deleted fork":    {`{"full_name":"Example-Org/Widget-App"}`, "null", "", true, true},
		"no repository":   {`,"repo":{"full_name":"Example-Org/Widget-App"}`, "", "", false, true},
		"nameless":        {`"full_name":"Example-Org/Widget-App"`, "", "", false, true},
		"empty labels":    {`{"name":"archive"}`, "", "Example-Org/Widget-App", true, true},
		"no labels":       {`,"labels":[{"name":"archive"}]`, "", "Example-Org/Widget-App", true, false},
		"null labels":     {`[{"name":"archive"}]`, "null", "Example-Org/Widget-App", true, false},
		"unreadable name": {`{"name":"archive"}`, `{"name":"archive"},null`, "Example-Org/Widget-App", true, false},
	}
	for name, tc := range cases {
		gh, _ := installGH(t, func([]string) (string, error) { return "[" + strings.Replace(pr, tc.old, tc.replacement, 1) + "]", nil })
		prs, err := gh.ListOpenPRs(context.Background(), "Example-Org", "Widget-App")
		if err != nil || len(prs) != 1 {
			t.Fatalf("%s: %+v, %v", name, prs, err)
		}
		if got := prs[0]; got.HeadRepo != tc.headRepo || got.HeadRepoKnown != tc.headRepoKnown || got.LabelsKnown != tc.labelsKnown {
			t.Errorf("%s: pull request = %+v", name, got)
		}
	}
}

func TestGetIssue(t *testing.T) {
	gh, calls := installGH(t, func([]string) (string, error) {
		return `{"number":7,"title":"Do X","body":"b","state":"OPEN","labels":[],"milestone":{"title":"release/0.0.5"}}`, nil
	})
	iss, err := gh.GetIssue(context.Background(), "o", "r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if iss.Title != "Do X" || iss.MilestoneTitle() != "release/0.0.5" {
		t.Fatalf("issue = %+v", iss)
	}
	if got := strings.Join((*calls)[0], " "); !strings.Contains(got, "issue view 7 --repo o/r") {
		t.Fatalf("args = %s", got)
	}
	if _, err := gh.GetIssue(context.Background(), "o", "r", 8); err == nil {
		t.Fatal("mismatched issue number accepted")
	}
}
