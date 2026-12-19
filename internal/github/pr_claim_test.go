package github

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const (
	claimHead   = "0123456789abcdef0123456789abcdef01234567"
	claimTarget = 5
	claimIssue  = 7
)

func claimPRURL(n int) string { return "https://github.com/o/r/pull/" + strconv.Itoa(n) }

// TestClaimsFromPRsCharacterization pins the discovery semantics that PR
// resume claim verification reuses: closing references, body keywords and
// branch names all claim, other repositories do not, and the lowest-numbered
// PR wins each issue.
func TestClaimsFromPRsCharacterization(t *testing.T) {
	pr := func(n int, body, branch string, refs ...relatedNode) openPR {
		return openPR{
			Number: n, URL: claimPRURL(n), Body: &body, HeadRefName: &branch,
			ClosingIssuesReferences: &connection[relatedNode]{Nodes: refs},
		}
	}
	ref := func(repo string, n int) relatedNode {
		r := relatedNode{Number: n}
		r.Repository = &struct {
			NameWithOwner string `json:"nameWithOwner"`
		}{repo}
		return r
	}
	prs := []openPR{
		pr(30, "Closes #5", "issue-5-again"),
		pr(10, "", "feat/issue-5-first", ref("o/r", 6), ref("other/repo", 7)),
		pr(20, "fixes #7 and resolves #8", "misc", ref("O/R", 5)),
	}
	want := map[int]string{5: claimPRURL(10), 6: claimPRURL(10), 7: claimPRURL(20), 8: claimPRURL(20)}
	if got := claimsFromPRs(prs, "o", "r"); !reflect.DeepEqual(got, want) {
		t.Errorf("claims = %v, want %v", got, want)
	}
}

// claimSpec describes one open PR of the fake listing.
type claimSpec struct {
	n            int
	body, branch string
	head         string // default claimHead; "-" omits the field
	refs         string // closing connection JSON; default empty
	url          string // default claimPRURL(n)
}

func (s claimSpec) json() string {
	head, url, refs := s.head, s.url, s.refs
	if head == "" {
		head = claimHead
	}
	if url == "" {
		url = claimPRURL(s.n)
	}
	if refs == "" {
		refs = claimRefs("o/r")
	}
	headField := fmt.Sprintf(`,"headRefOid":%q`, head)
	if head == "-" {
		headField = ""
	}
	return fmt.Sprintf(`{"number":%d,"url":%q,"body":%q,"headRefName":%q%s,"closingIssuesReferences":%s}`,
		s.n, url, s.body, s.branch, headField, refs)
}

// withTotal adds a totalCount to a connPage.
func withTotal(total int, conn string) string {
	return strings.Replace(conn, "{", fmt.Sprintf(`{"totalCount":%d,`, total), 1)
}

// claimListing is one listing page: total is the reported totalCount.
func claimListing(repo string, total int, next string, specs ...claimSpec) string {
	var nodes []string
	for _, s := range specs {
		nodes = append(nodes, s.json())
	}
	return fmt.Sprintf(`{"data":{"repository":{"nameWithOwner":%q,"pullRequests":%s}}}`, repo, withTotal(total, connPage(next, nodes...)))
}

// claimRefs is a complete closing reference connection.
func claimRefs(repo string, nums ...int) string { return claimRefsPage(repo, len(nums), "", nums...) }

func claimRefsPage(repo string, total int, next string, nums ...int) string {
	var nodes []string
	for _, n := range nums {
		nodes = append(nodes, fmt.Sprintf(`{"number":%d,"repository":{"nameWithOwner":%q}}`, n, repo))
	}
	return withTotal(total, connPage(next, nodes...))
}

// laterRefs is a later closing reference page of a PR, with its identity.
func laterRefs(repo string, number int, url, head, refs string) string {
	return fmt.Sprintf(`{"data":{"repository":{"nameWithOwner":%q,"pullRequest":{"number":%d,"url":%q,"headRefOid":%q,"closingIssuesReferences":%s}}}}`,
		repo, number, url, head, refs)
}

func claimIssueReply(n int, state, repo string) string {
	return fmt.Sprintf(`{"data":{"repository":{"issue":{"number":%d,"state":%q,"repository":{"nameWithOwner":%q}}}}}`, n, state, repo)
}

var openIssueReply = claimIssueReply(claimIssue, "OPEN", "o/r")

// claimGH routes the three query kinds: listing pages by cursor, closing
// reference pages by "number@cursor" and the issue read.
type claimGH struct {
	pages map[string]string
	refs  map[string]string
	issue string
}

func (g claimGH) client(t *testing.T) (*Client, *[][]string) {
	t.Helper()
	return routeGH(t, func(args []string) (string, error) {
		q, cursor := argValue(args, "query"), argValue(args, "endCursor")
		switch {
		case strings.Contains(q, "pullRequest(number:"):
			if out, ok := g.refs[argValue(args, "number")+"@"+cursor]; ok {
				return out, nil
			}
		case strings.Contains(q, "issue(number:"):
			return g.issue, nil
		case strings.Contains(q, "pullRequests(states: OPEN"):
			if out, ok := g.pages[cursor]; ok {
				return out, nil
			}
		}
		return "", errors.New("HTTP 502")
	})
}

// singlePage lists specs on one complete page of o/r with an open issue #7.
func singlePage(specs ...claimSpec) claimGH {
	return claimGH{pages: map[string]string{"": claimListing("o/r", len(specs), "", specs...)}, issue: openIssueReply}
}

func verify(gh *Client) (PRIssueClaim, error) {
	return gh.VerifyPRIssueClaim(context.Background(), "o/r", claimTarget, claimHead)
}

// unrelatedPRs claim other issues, including look-alikes that must not
// contend for #7: a longer number, another repository and plain mentions.
func unrelatedPRs() []claimSpec {
	return []claimSpec{
		{n: 1, body: "Closes #9", branch: "x"},
		{n: 2, body: "Closes #70 and mentions #7", branch: "feat/issue-70", refs: claimRefs("other/repo", 7)},
		{n: 8, body: "Refs #7", branch: "tissue-7"},
	}
}

func TestVerifyPRIssueClaimAcceptsEachHint(t *testing.T) {
	tests := map[string]claimSpec{
		"closing reference": {n: claimTarget, branch: "x", refs: claimRefs("o/r", 7)},
		"body keyword":      {n: claimTarget, body: "Fixes #7", branch: "x"},
		"branch name":       {n: claimTarget, branch: "feat/Issue-7-x"},
		"all agreeing":      {n: claimTarget, body: "Closes #7. Resolves: #7", branch: "issue-7", refs: claimRefs("O/R", 7), head: strings.ToUpper(claimHead)},
	}
	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			gh, calls := singlePage(append(unrelatedPRs(), spec)...).client(t)
			got, err := verify(gh)
			want := PRIssueClaim{Repo: "o/r", PRNumber: claimTarget, PRURL: claimPRURL(claimTarget), HeadRef: spec.branch, HeadSHA: claimHead, IssueNumber: claimIssue}
			if err != nil || got != want {
				t.Fatalf("claim = %+v, %v; want %+v", got, err, want)
			}
			for _, call := range *calls {
				if len(call) < 3 || call[0] != "api" || call[1] != "graphql" || strings.Contains(argValue(call, "query"), "mutation") {
					t.Errorf("not a read-only GraphQL query: %v", call)
				}
			}
		})
	}
}

// pagedClaimGH lists PRs 1, 2, 5 and 9 on three pages. PR 1 has closing
// references on two pages; refs is the second page's reference list.
func pagedClaimGH(laterRef int) claimGH {
	return claimGH{
		pages: map[string]string{
			"":   claimListing("o/r", 4, "p2", claimSpec{n: 1, branch: "a", refs: claimRefsPage("o/r", 2, "r2", 3)}),
			"p2": claimListing("o/r", 4, "p3", claimSpec{n: 2, branch: "b"}),
			"p3": claimListing("o/r", 4, "", claimSpec{n: claimTarget, branch: "issue-7"}, claimSpec{n: 9, branch: "y"}),
		},
		refs:  map[string]string{"1@r2": laterRefs("o/r", 1, claimPRURL(1), claimHead, claimRefsPage("o/r", 2, "", laterRef))},
		issue: openIssueReply,
	}
}

// TestVerifyPRIssueClaimReadsEveryPage checks that every listing page and
// every closing reference page is read, so a contender found only on the
// last closing page is not missed.
func TestVerifyPRIssueClaimReadsEveryPage(t *testing.T) {
	gh, calls := pagedClaimGH(4).client(t)
	if got, err := verify(gh); err != nil || got.IssueNumber != claimIssue {
		t.Fatalf("claim = %+v, %v", got, err)
	}
	if len(*calls) != 5 {
		t.Errorf("gh calls = %d, want 3 listing pages + 1 closing page + 1 issue", len(*calls))
	}

	gh, _ = pagedClaimGH(7).client(t)
	var contended *ClaimContendedError
	if got, err := verify(gh); !errors.As(err, &contended) || !reflect.DeepEqual(contended.Numbers, []int{1}) || got != (PRIssueClaim{}) {
		t.Fatalf("claim = %+v, %v; want contender #1 from the later closing page", got, err)
	}
}

// TestVerifyPRIssueClaimKeepsEveryContender checks contenders below and above
// the target, by each hint, are all reported, never only the first.
func TestVerifyPRIssueClaimKeepsEveryContender(t *testing.T) {
	gh, _ := singlePage(
		claimSpec{n: 12, branch: "issue-7"},
		claimSpec{n: claimTarget, body: "Closes #7", branch: "x"},
		claimSpec{n: 9, body: "resolves #7", branch: "y"},
		claimSpec{n: 3, branch: "z", refs: claimRefs("o/r", 7)},
		claimSpec{n: 4, body: "Closes #8", branch: "w"},
	).client(t)
	got, err := verify(gh)
	var contended *ClaimContendedError
	if !errors.As(err, &contended) || !errors.Is(err, ErrUnverifiedClaim) ||
		contended.Issue != claimIssue || !reflect.DeepEqual(contended.Numbers, []int{3, 9, 12}) || got != (PRIssueClaim{}) {
		t.Fatalf("claim = %+v, %v; want contenders [3 9 12] of #7", got, err)
	}
}

// TestVerifyPRIssueClaimSeesAdjacentBranchHints checks that a competitor
// whose branch names several issues back to back is found for each of them.
func TestVerifyPRIssueClaimSeesAdjacentBranchHints(t *testing.T) {
	gh, _ := singlePage(
		claimSpec{n: claimTarget, branch: "issue-7"},
		claimSpec{n: 3, branch: "feat/issue-3-issue-7-issue-9"},
		claimSpec{n: 4, branch: "tissue-7-issue7"},
	).client(t)
	var contended *ClaimContendedError
	if got, err := verify(gh); !errors.As(err, &contended) || !reflect.DeepEqual(contended.Numbers, []int{3}) || got != (PRIssueClaim{}) {
		t.Fatalf("claim = %+v, %v; want contender #3 only", got, err)
	}
}

func TestVerifyPRIssueClaimRejectsLinkage(t *testing.T) {
	foreignAndLocal := claimRefsPage("other/repo", 2, "", 9)
	foreignAndLocal = strings.Replace(foreignAndLocal, `]}`, `,{"number":7,"repository":{"nameWithOwner":"o/r"}}]}`, 1)
	tests := map[string]struct {
		spec claimSpec
		want string
	}{
		"no linked issue":     {claimSpec{n: claimTarget, body: "Refs #7", branch: "x"}, "no linked issue"},
		"closing vs branch":   {claimSpec{n: claimTarget, branch: "issue-8", refs: claimRefs("o/r", 7)}, "conflicting hints"},
		"body vs closing":     {claimSpec{n: claimTarget, body: "Closes #8", branch: "x", refs: claimRefs("o/r", 7)}, "conflicting hints"},
		"body vs branch":      {claimSpec{n: claimTarget, body: "Closes #7", branch: "issue-8"}, "conflicting hints"},
		"several in body":     {claimSpec{n: claimTarget, body: "Closes #7, fixes #8", branch: "x"}, "ambiguous"},
		"several in branch":   {claimSpec{n: claimTarget, branch: "issue-7-x-issue-8"}, "ambiguous"},
		"adjacent in branch":  {claimSpec{n: claimTarget, branch: "issue-7-issue-8"}, "ambiguous"},
		"several closing":     {claimSpec{n: claimTarget, branch: "x", refs: claimRefs("o/r", 7, 8)}, "ambiguous"},
		"external only":       {claimSpec{n: claimTarget, branch: "x", refs: claimRefs("other/repo", 7)}, "other repositories"},
		"external with local": {claimSpec{n: claimTarget, body: "Closes #7", branch: "x", refs: foreignAndLocal}, "other repositories"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			gh, calls := singlePage(tc.spec).client(t)
			got, err := verify(gh)
			if !errors.Is(err, ErrUnverifiedClaim) || !strings.Contains(err.Error(), tc.want) || got != (PRIssueClaim{}) {
				t.Fatalf("claim = %+v, %v; want %q", got, err, tc.want)
			}
			if len(*calls) != 1 {
				t.Errorf("gh calls = %d; the issue must not be read for rejected linkage", len(*calls))
			}
		})
	}
}

func TestVerifyPRIssueClaimRejectsTargetAndIssue(t *testing.T) {
	target := claimSpec{n: claimTarget, branch: "issue-7"}
	tests := map[string]struct {
		specs []claimSpec
		issue string
		check func(error) bool
	}{
		"target not open": {
			specs: unrelatedPRs(),
			check: func(err error) bool {
				var e *PRNotOpenError
				return errors.As(err, &e) && e.URL == claimPRURL(claimTarget)
			},
		},
		"head moved": {
			specs: []claimSpec{{n: claimTarget, branch: "issue-7", head: strings.Repeat("a", 40)}},
			check: func(err error) bool { var e *HeadMismatchError; return errors.As(err, &e) },
		},
		"head missing": {
			specs: []claimSpec{{n: claimTarget, branch: "issue-7", head: "-"}},
			check: func(err error) bool { return errors.Is(err, ErrIncomplete) },
		},
		"head not a commit": {
			specs: []claimSpec{{n: claimTarget, branch: "issue-7", head: "main"}},
			check: func(err error) bool { return errors.Is(err, ErrInconsistent) },
		},
		"issue closed": {
			specs: []claimSpec{target}, issue: claimIssueReply(claimIssue, "CLOSED", "o/r"),
			check: func(err error) bool {
				return errors.Is(err, ErrUnverifiedClaim) && strings.Contains(err.Error(), "closed")
			},
		},
		"issue state unknown": {
			specs: []claimSpec{target}, issue: claimIssueReply(claimIssue, "", "o/r"),
			check: func(err error) bool { return errors.Is(err, ErrIncomplete) },
		},
		"issue of another repository": {
			specs: []claimSpec{target}, issue: claimIssueReply(claimIssue, "OPEN", "other/repo"),
			check: func(err error) bool { return errors.Is(err, ErrInconsistent) },
		},
		"another issue number": {
			specs: []claimSpec{target}, issue: claimIssueReply(8, "OPEN", "o/r"),
			check: func(err error) bool { return errors.Is(err, ErrInconsistent) },
		},
		"issue is not an issue": {
			specs: []claimSpec{target}, issue: `{"data":{"repository":{"issue":null}}}`,
			check: func(err error) bool { return errors.Is(err, ErrIncomplete) },
		},
		"issue query error": {
			specs: []claimSpec{target}, issue: `{"errors":[{"message":"Could not resolve to an Issue"}]}`,
			check: func(err error) bool { return errors.Is(err, ErrIncomplete) },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			g := singlePage(tc.specs...)
			if tc.issue != "" {
				g.issue = tc.issue
			}
			gh, _ := g.client(t)
			got, err := verify(gh)
			if err == nil || !tc.check(err) || got != (PRIssueClaim{}) {
				t.Fatalf("claim = %+v, %v", got, err)
			}
		})
	}
}

// TestVerifyPRIssueClaimRejectsBrokenListings checks that a listing that
// could hide a competitor is refused: wrong or unstable identity, a repeated
// PR, a totalCount that is missing, unstable or not met by the distinct PRs
// read, and a node that is not a complete pull request.
func TestVerifyPRIssueClaimRejectsBrokenListings(t *testing.T) {
	target := claimSpec{n: claimTarget, branch: "issue-7"}
	other := claimSpec{n: 6, branch: "z"}
	page := func(body string) claimGH {
		return claimGH{pages: map[string]string{"": body}, issue: openIssueReply}
	}
	twoPages := func(second string) claimGH {
		return claimGH{pages: map[string]string{"": claimListing("o/r", 2, "p2", target), "p2": second}, issue: openIssueReply}
	}
	noTotal := strings.Replace(claimListing("o/r", 1, "", target), `"totalCount":1,`, "", 1)
	tests := map[string]struct {
		g    claimGH
		want error
	}{
		"other repository":           {page(claimListing("x/y", 1, "", target)), ErrInconsistent},
		"repository name missing":    {page(claimListing("", 1, "", target)), ErrIncomplete},
		"target URL of another PR":   {page(claimListing("o/r", 1, "", claimSpec{n: claimTarget, branch: "issue-7", url: claimPRURL(6)})), ErrInconsistent},
		"target URL of another repo": {page(claimListing("o/r", 1, "", claimSpec{n: claimTarget, branch: "issue-7", url: "https://github.com/x/y/pull/5"})), ErrInconsistent},
		"other PR URL contradicts":   {page(claimListing("o/r", 2, "", target, claimSpec{n: 6, branch: "z", url: claimPRURL(60)})), ErrInconsistent},
		"target listed twice":        {page(claimListing("o/r", 2, "", target, target)), ErrInconsistent},
		"other PR listed twice":      {page(claimListing("o/r", 3, "", target, other, other)), ErrInconsistent},
		"repeated across pages":      {twoPages(claimListing("o/r", 2, "", target)), ErrInconsistent},
		"repository changes":         {twoPages(claimListing("O/R", 2, "", other)), ErrInconsistent},
		"totalCount missing":         {page(noTotal), ErrIncomplete},
		"totalCount changes":         {twoPages(claimListing("o/r", 3, "", other)), ErrInconsistent},
		"competitor dropped":         {page(claimListing("o/r", 2, "", target)), ErrIncomplete},
		"dropped on a later page":    {twoPages(claimListing("o/r", 2, "")), ErrIncomplete},
		"more than totalCount":       {page(claimListing("o/r", 1, "", target, other)), ErrInconsistent},
		"empty page with a cursor":   {twoPages(claimListing("o/r", 2, "p3")), ErrInconsistent},
		"next page at the total":     {page(claimListing("o/r", 1, "p2", target)), ErrInconsistent},
		"pullRequests null":          {page(`{"data":{"repository":{"nameWithOwner":"o/r","pullRequests":null}}}`), ErrIncomplete},
		"pullRequests missing":       {page(`{"data":{"repository":{"nameWithOwner":"o/r"}}}`), ErrIncomplete},
		"pullRequests missing late":  {twoPages(`{"data":{"repository":{"nameWithOwner":"o/r"}}}`), ErrIncomplete},
		"blank branch":               {page(claimListing("o/r", 1, "", claimSpec{n: claimTarget, branch: " \t"})), ErrIncomplete},
		"blank branch of other PR":   {page(claimListing("o/r", 2, "", target, claimSpec{n: 6})), ErrIncomplete},
		"missing pageInfo":           {page(`{"data":{"repository":{"nameWithOwner":"o/r","pullRequests":{"totalCount":0,"nodes":[]}}}}`), ErrIncomplete},
		"missing nodes":              {page(`{"data":{"repository":{"nameWithOwner":"o/r","pullRequests":{"totalCount":0,"pageInfo":{"hasNextPage":false}}}}}`), ErrIncomplete},
		"next page without cursor":   {page(`{"data":{"repository":{"nameWithOwner":"o/r","pullRequests":{"totalCount":1,"pageInfo":{"hasNextPage":true},"nodes":[]}}}}`), ErrIncomplete},
		"repository null":            {page(`{"data":{"repository":null}}`), ErrIncomplete},
		"null body":                  {page(`{"data":{"repository":{"nameWithOwner":"o/r","pullRequests":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"number":5,"url":"` + claimPRURL(5) + `","body":null,"headRefName":"x","headRefOid":"` + claimHead + `"}]}}}}`), ErrIncomplete},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			gh, _ := tc.g.client(t)
			if got, err := verify(gh); !errors.Is(err, tc.want) || got != (PRIssueClaim{}) {
				t.Fatalf("claim = %+v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// TestVerifyPRIssueClaimRejectsBrokenClosingPages checks closing reference
// pages: counts must match, and every later page must repeat the identity of
// the PR it continues, so references of another PR or head are never merged.
func TestVerifyPRIssueClaimRejectsBrokenClosingPages(t *testing.T) {
	first := func(refs string) claimGH {
		return claimGH{
			pages: map[string]string{"": claimListing("o/r", 1, "", claimSpec{n: claimTarget, branch: "x", refs: claimRefsPage("o/r", 2, "r2", 7)})},
			refs:  map[string]string{"5@r2": refs}, issue: openIssueReply,
		}
	}
	later := claimRefsPage("o/r", 2, "", 7)
	other := strings.Repeat("b", 40)
	tests := map[string]struct {
		g    claimGH
		want error
	}{
		"later page fails":       {claimGH{pages: first("").pages, issue: openIssueReply}, nil},
		"PR missing":             {first(`{"data":{"repository":{"pullRequest":null}}}`), ErrIncomplete},
		"another PR number":      {first(laterRefs("o/r", 6, claimPRURL(6), claimHead, later)), ErrInconsistent},
		"another PR URL":         {first(laterRefs("o/r", 5, claimPRURL(6), claimHead, later)), ErrInconsistent},
		"another head":           {first(laterRefs("o/r", 5, claimPRURL(5), other, later)), ErrInconsistent},
		"another repository":     {first(laterRefs("x/y", 5, claimPRURL(5), claimHead, later)), ErrInconsistent},
		"totalCount changes":     {first(laterRefs("o/r", 5, claimPRURL(5), claimHead, claimRefsPage("o/r", 3, "", 7))), ErrInconsistent},
		"fewer than totalCount":  {first(laterRefs("o/r", 5, claimPRURL(5), claimHead, claimRefsPage("o/r", 2, ""))), ErrIncomplete},
		"more than totalCount":   {first(laterRefs("o/r", 5, claimPRURL(5), claimHead, claimRefsPage("o/r", 2, "", 7, 8))), ErrInconsistent},
		"totalCount missing":     {first(laterRefs("o/r", 5, claimPRURL(5), claimHead, connPage(""))), ErrIncomplete},
		"repeated across pages":  {first(laterRefs("o/r", 5, claimPRURL(5), claimHead, claimRefsPage("O/R", 2, "", 7))), ErrInconsistent},
		"null connection":        {first(`{"data":{"repository":{"nameWithOwner":"o/r","pullRequest":{"number":5,"url":"` + claimPRURL(5) + `","headRefOid":"` + claimHead + `","closingIssuesReferences":null}}}}`), ErrIncomplete},
		"missing connection":     {first(`{"data":{"repository":{"nameWithOwner":"o/r","pullRequest":{"number":5,"url":"` + claimPRURL(5) + `","headRefOid":"` + claimHead + `"}}}}`), ErrIncomplete},
		"repeated cursor":        {first(laterRefs("o/r", 5, claimPRURL(5), claimHead, claimRefsPage("o/r", 4, "r2", 8))), ErrInconsistent},
		"next page at the total": {first(laterRefs("o/r", 5, claimPRURL(5), claimHead, claimRefsPage("o/r", 2, "r3", 8))), ErrInconsistent},
		"empty page with cursor": {first(laterRefs("o/r", 5, claimPRURL(5), claimHead, claimRefsPage("o/r", 2, "r3"))), ErrInconsistent},
		"duplicate within a page": {claimGH{
			pages: map[string]string{"": claimListing("o/r", 1, "", claimSpec{n: claimTarget, branch: "x", refs: claimRefsPage("o/r", 2, "", 7, 7)})}, issue: openIssueReply,
		}, ErrInconsistent},
		"short last page": {claimGH{
			pages: map[string]string{"": claimListing("o/r", 1, "", claimSpec{n: claimTarget, branch: "x", refs: claimRefsPage("o/r", 3, "", 7)})}, issue: openIssueReply,
		}, ErrIncomplete},
		"first page without count": {claimGH{
			pages: map[string]string{"": claimListing("o/r", 1, "", claimSpec{n: claimTarget, branch: "x", refs: connPage("")})}, issue: openIssueReply,
		}, ErrIncomplete},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			gh, _ := tc.g.client(t)
			got, err := verify(gh)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || got != (PRIssueClaim{}) {
				t.Fatalf("claim = %+v, %v; want %v", got, err, tc.want)
			}
		})
	}

	// A complete later page that repeats the identity in another case is accepted.
	g := pagedClaimGH(4)
	g.refs["1@r2"] = laterRefs("O/R", 1, claimPRURL(1), strings.ToUpper(claimHead), claimRefsPage("o/r", 2, "", 4))
	gh, _ := g.client(t)
	if got, err := verify(gh); err != nil || got.IssueNumber != claimIssue {
		t.Fatalf("claim = %+v, %v", got, err)
	}
}

// TestVerifyPRIssueClaimBoundsReads checks that endless pagination, which
// reports an ever larger totalCount, stops at claimMaxReads.
func TestVerifyPRIssueClaimBoundsReads(t *testing.T) {
	endless := map[string]func(call int, args []string) string{
		"listing pages": func(call int, _ []string) string {
			return claimListing("o/r", 1<<20, "c"+strconv.Itoa(call), claimSpec{n: call, branch: "x"})
		},
		"closing pages": func(call int, args []string) string {
			next := "c" + strconv.Itoa(call)
			if strings.Contains(argValue(args, "query"), "pullRequest(number:") {
				return laterRefs("o/r", 1, claimPRURL(1), claimHead, claimRefsPage("o/r", 1<<20, next, call))
			}
			return claimListing("o/r", 1, "", claimSpec{n: 1, branch: "x", refs: claimRefsPage("o/r", 1<<20, next, 99)})
		},
	}
	for name, reply := range endless {
		t.Run(name, func(t *testing.T) {
			n := 0
			gh, calls := routeGH(t, func(args []string) (string, error) { n++; return reply(n, args), nil })
			if got, err := verify(gh); !errors.Is(err, ErrIncomplete) || got != (PRIssueClaim{}) {
				t.Fatalf("claim = %+v, %v; want ErrIncomplete", got, err)
			}
			if len(*calls) != claimMaxReads {
				t.Errorf("gh calls = %d, want exactly the %d allowed", len(*calls), claimMaxReads)
			}
		})
	}
}

// TestVerifyPRIssueClaimRejectsRepeatedListingCursor checks that a cursor
// that comes back is refused at once, although every page has new PRs.
func TestVerifyPRIssueClaimRejectsRepeatedListingCursor(t *testing.T) {
	n := 0
	gh, calls := routeGH(t, func([]string) (string, error) {
		n++
		return claimListing("o/r", 100, "same", claimSpec{n: n, branch: "x"}), nil
	})
	if got, err := verify(gh); !errors.Is(err, ErrInconsistent) || got != (PRIssueClaim{}) || len(*calls) != 2 {
		t.Fatalf("claim = %+v, %v after %d calls; want ErrInconsistent after 2", got, err, len(*calls))
	}
}

// TestVerifyPRIssueClaimStopsOnCancellation cancels after every possible
// call, including the last, and expects no claim and no later call.
func TestVerifyPRIssueClaimStopsOnCancellation(t *testing.T) {
	g := pagedClaimGH(4)
	inner, calls := g.client(t)
	if _, err := verify(inner); err != nil {
		t.Fatal(err)
	}
	total := len(*calls)

	for cancelAt := 1; cancelAt <= total; cancelAt++ {
		ctx, cancel := context.WithCancel(context.Background())
		n := 0
		gh := NewClient(func(c context.Context, args ...string) (string, error) {
			if n++; n == cancelAt {
				cancel()
			}
			return inner.run(c, args...)
		})
		got, err := gh.VerifyPRIssueClaim(ctx, "o/r", claimTarget, claimHead)
		if !errors.Is(err, context.Canceled) || got != (PRIssueClaim{}) || n != cancelAt {
			t.Errorf("cancel after call %d: claim = %+v, %v after %d calls", cancelAt, got, err, n)
		}
		cancel()
	}
}

func TestVerifyPRIssueClaimRejectsBadInputWithoutCallingGH(t *testing.T) {
	gh, calls := singlePage(claimSpec{n: claimTarget, branch: "issue-7"}).client(t)
	for name, tc := range map[string]struct {
		repo   string
		number int
		head   string
	}{
		"repository":     {"o", claimTarget, claimHead},
		"number":         {"o/r", 0, claimHead},
		"short head":     {"o/r", claimTarget, claimHead[:12]},
		"uppercase head": {"o/r", claimTarget, strings.ToUpper(claimHead)},
	} {
		if got, err := gh.VerifyPRIssueClaim(context.Background(), tc.repo, tc.number, tc.head); err == nil || got != (PRIssueClaim{}) {
			t.Errorf("%s: claim = %+v, %v; want error", name, got, err)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("gh was called for invalid input: %v", *calls)
	}
}
