package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func installGH(t *testing.T, fn func(args []string) (string, error)) *[][]string {
	t.Helper()
	var calls [][]string
	orig := ghRunner
	ghRunner = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, args)
		return fn(args)
	}
	t.Cleanup(func() { ghRunner = orig })
	return &calls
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
	calls := installGH(t, func(args []string) (string, error) {
		if strings.HasSuffix(args[1], "&page=1") {
			return "[" + strings.Join(first, ",") + "]", nil
		}
		return "[" + restPRJSON(500, true) + `,{"number":501,"html_url":"u","head":{"ref":"x","sha":"d","repo":null},"base":{"ref":"main"}}]`, nil
	})
	prs, err := ListOpenPRs(context.Background(), "o", "r")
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
	installGH(t, func([]string) (string, error) { return "", errors.New("HTTP 502") })
	if _, err := ListOpenPRs(context.Background(), "o", "r"); err == nil {
		t.Fatal("failed page accepted")
	}
}

func TestListOpenPRsKeepsDraftAndMilestoneEvidence(t *testing.T) {
	ready := restPRJSON(1, false)
	missingDraft := strings.Replace(restPRJSON(2, false), `"draft":false,`, "", 1)
	nullDraft := strings.Replace(restPRJSON(3, false), `"draft":false`, `"draft":null`, 1)
	archive := strings.TrimSuffix(ready, "}") + `,"milestone":{"number":5}}`
	installGH(t, func([]string) (string, error) {
		return "[" + strings.Join([]string{archive, missingDraft, nullDraft}, ",") + "]", nil
	})
	prs, err := ListOpenPRs(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 3 || !prs[0].DraftKnown || prs[0].Draft || prs[0].MilestoneNumber != 5 ||
		prs[1].DraftKnown || prs[2].DraftKnown || prs[1].MilestoneNumber != 0 {
		t.Fatalf("listing = %+v", prs)
	}
}

func TestGetIssue(t *testing.T) {
	calls := installGH(t, func([]string) (string, error) {
		return `{"number":7,"title":"Do X","body":"b","state":"OPEN","labels":[],"milestone":{"title":"release/0.0.5"}}`, nil
	})
	iss, err := GetIssue(context.Background(), "o", "r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if iss.Title != "Do X" || iss.MilestoneTitle() != "release/0.0.5" {
		t.Fatalf("issue = %+v", iss)
	}
	if got := strings.Join((*calls)[0], " "); !strings.Contains(got, "issue view 7 --repo o/r") {
		t.Fatalf("args = %s", got)
	}
	if _, err := GetIssue(context.Background(), "o", "r", 8); err == nil {
		t.Fatal("mismatched issue number accepted")
	}
}
