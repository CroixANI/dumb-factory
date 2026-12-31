package github

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	branchRulesCall = "repos/o/r/rules/branches/main"
	protectionCall  = "repos/o/r/branches/main/protection/required_status_checks"
)

func TestRequiresUpToDateMain(t *testing.T) {
	const (
		strictRule  = `[{"type":"deletion"},{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[{"context":"test"}]}}]`
		emptyRule   = `[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[]}}]`
		looseRule   = `[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"test"}]}}]`
		unprotected = "gh: Branch not protected (HTTP 404)"
	)
	for name, tc := range map[string]struct {
		rules, rulesErr, protection, protectionErr string
		want                                       bool
		wantErr                                    error
	}{
		"strict ruleset":                    {rules: strictRule, want: true},
		"strict classic protection":         {rules: "[]", protection: `{"strict":true}`, want: true},
		"strict ruleset without checks":     {rules: emptyRule, protectionErr: unprotected},
		"no ruleset checks, strict classic": {rules: emptyRule, protection: `{"strict":true}`, want: true},
		"unreadable rulesets, strict":       {rulesErr: "gh: Not Found (HTTP 404)", protection: `{"strict":true}`, want: true},
		"loose rules":                       {rules: looseRule, protection: `{"strict":false}`},
		"no protection":                     {rules: "[]", protectionErr: unprotected},
		"no required checks":                {rules: "[]", protectionErr: "gh: Required status checks not enabled (HTTP 404)"},
		"classic needs admin":               {rules: looseRule, protectionErr: "gh: Resource not accessible by personal access token (HTTP 403)", wantErr: ErrForbidden},
		"classic hidden":                    {rules: "[]", protectionErr: "gh: Not Found (HTTP 404)", wantErr: ErrNotFound},
		"unreadable rulesets":               {rulesErr: "gh: Not Found (HTTP 404)", protectionErr: unprotected, wantErr: ErrNotFound},
		"incomplete protection":             {rules: "[]", protection: "{}", wantErr: ErrIncomplete},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				call := strings.Join(args, " ")
				out, failure := tc.protection, tc.protectionErr
				switch {
				case strings.Contains(call, branchRulesCall):
					out, failure = tc.rules, tc.rulesErr
				case !strings.Contains(call, protectionCall):
					t.Fatalf("unexpected call %q", call)
				}
				if failure != "" {
					return "", errors.New(failure)
				}
				return out, nil
			})
			got, err := c.RequiresUpToDateMain(context.Background(), "o/r")
			if got != tc.want || !errors.Is(err, tc.wantErr) || (err != nil) != (tc.wantErr != nil) {
				t.Fatalf("strict = %v, %v, want %v, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestCommitsBehindMain(t *testing.T) {
	head, main := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for name, tc := range map[string]struct {
		out    string
		fail   error
		behind int
		ok     bool
	}{
		"behind":     {out: `{"behind":3,"main":"` + main + `"}`, behind: 3, ok: true},
		"up to date": {out: `{"behind":0,"main":"` + main + `"}`, ok: true},
		"incomplete": {out: `{"behind":null,"main":"` + main + `"}`},
		"no main":    {out: `{"behind":1,"main":null}`},
		"failed":     {fail: errors.New("gh: Bad Gateway (HTTP 502)")},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				if want := "repos/o/r/compare/main..." + head + "?per_page=1"; !hasSeq(args, "api", want) {
					t.Fatalf("call = %q, want %s", args, want)
				}
				return tc.out, tc.fail
			})
			behind, got, err := c.CommitsBehindMain(context.Background(), "o/r", head)
			if (err == nil) != tc.ok || behind != tc.behind || tc.ok && got != main {
				t.Fatalf("behind = %d, main = %q, err = %v", behind, got, err)
			}
		})
	}
	if _, _, err := NewClient(okRunner(t)).CommitsBehindMain(context.Background(), "o/r", "main"); err == nil {
		t.Fatal("accepted a head that is not a commit id")
	}
}

func TestUpdatePRBranch(t *testing.T) {
	head := strings.Repeat("a", 40)
	for name, tc := range map[string]struct {
		fail string
		want error
	}{
		"accepted":     {},
		"head changed": {fail: "gh: expected head sha didn’t match current head ref. (HTTP 422)", want: ErrUpdateRejected},
		"conflict":     {fail: "gh: merge conflict between base and head (HTTP 422)", want: ErrUpdateRejected},
		"forbidden":    {fail: "gh: Resource not accessible by integration (HTTP 403)", want: ErrUpdateRejected},
		"server error": {fail: "gh: Bad Gateway (HTTP 502)"},
		"reset":        {fail: `Put "https://api.github.com/repos/o/r/pulls/9/update-branch": read tcp 10.0.0.2:5000->10.0.0.1:443: read: connection reset by peer`},
		"no answer":    {fail: "net/http: timeout awaiting response headers"},
		"no handshake": {fail: "net/http: TLS handshake timeout", want: ErrUpdateNotStarted},
		"no route":     {fail: "dial tcp 10.0.0.1:443: connect: connection refused", want: ErrUpdateNotStarted},
		"no DNS":       {fail: "error connecting to api.github.com", want: ErrUpdateNotStarted},
		"rate limited": {fail: "gh: API rate limit exceeded (HTTP 403)", want: ErrUpdateNotStarted},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				if !hasSeq(args, "--method", "PUT", "repos/o/r/pulls/9/update-branch", "-f", "expected_head_sha="+head) {
					t.Fatalf("call = %q", args)
				}
				if tc.fail != "" {
					return "", errors.New(tc.fail)
				}
				return `{"message":"Updating pull request branch."}`, nil
			})
			err := c.UpdatePRBranch(context.Background(), "o/r", 9, head)
			if (err != nil) != (tc.fail != "") {
				t.Fatalf("update = %v", err)
			}
			for _, kind := range []error{ErrUpdateRejected, ErrUpdateNotStarted} {
				if errors.Is(err, kind) != errors.Is(tc.want, kind) {
					t.Fatalf("update = %v, want %v", err, tc.want)
				}
			}
		})
	}
	if err := NewClient(okRunner(t)).UpdatePRBranch(context.Background(), "o/r", 9, ""); err == nil {
		t.Fatal("sent an update without the expected head")
	}
}

func TestConfirmBranchUpdate(t *testing.T) {
	commit := strings.Repeat("c", 40)
	from := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	until := from.Add(time.Minute)
	signedResponse := func(author, date, signature string) string {
		return `{"data":{"repository":{"object":{"oid":"` + commit + `","committedDate":"` + date + `","author":{"user":` + author + `},"signature":` + signature + `}}}}`
	}
	response := func(author, date string) string {
		return signedResponse(author, date, `{"state":"VALID","wasSignedByGitHub":true}`)
	}
	const account = 7
	factory := `{"databaseId":7}`
	signedBy := func(signature string) string {
		return signedResponse(factory, "2026-12-31T10:00:20Z", signature)
	}
	for name, tc := range map[string]struct {
		out     string
		fail    error
		want    error
		failure bool
	}{
		"requested":              {out: response(factory, "2026-12-31T10:00:20Z")},
		"clock tolerance":        {out: response(factory, "2026-12-31T09:59:56Z")},
		"later":                  {out: response(factory, "2026-12-31T11:00:00Z"), want: ErrUpdateNotRequested},
		"earlier":                {out: response(factory, "2026-12-31T09:59:00Z"), want: ErrUpdateNotRequested},
		"another account":        {out: response(`{"databaseId":8}`, "2026-12-31T10:00:20Z"), want: ErrUpdateNotRequested},
		"unknown account":        {out: response("null", "2026-12-31T10:00:20Z"), want: ErrUpdateNotRequested},
		"unsigned local merge":   {out: signedBy("null"), want: ErrUpdateNotRequested},
		"signed by a person":     {out: signedBy(`{"state":"VALID","wasSignedByGitHub":false}`), want: ErrUpdateNotRequested},
		"invalid signature":      {out: signedBy(`{"state":"INVALID","wasSignedByGitHub":true}`), want: ErrUpdateNotRequested},
		"signature check down":   {out: signedBy(`{"state":"GPGVERIFY_UNAVAILABLE","wasSignedByGitHub":false}`), want: ErrIncomplete},
		"signature check failed": {out: signedBy(`{"state":"GPGVERIFY_ERROR","wasSignedByGitHub":true}`), want: ErrIncomplete},
		"author without an id":   {out: response("{}", "2026-12-31T10:00:20Z"), want: ErrUpdateNotRequested},
		"no commit":              {out: `{"data":{"repository":{"object":null}}}`, want: ErrIncomplete},
		"read failure":           {fail: errors.New("gh: Bad Gateway (HTTP 502)"), failure: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				if !hasSeq(args, "-f", "query="+branchUpdateQuery, "-f", "owner=o", "-f", "name=r", "-f", "commit="+commit) ||
					!strings.Contains(branchUpdateQuery, "signature{state wasSignedByGitHub}") {
					t.Fatalf("call = %q", args)
				}
				return tc.out, tc.fail
			})
			err := c.ConfirmBranchUpdate(context.Background(), "o/r", commit, account, from, until)
			if !tc.failure && !errors.Is(err, tc.want) || (err != nil) != (tc.failure || tc.want != nil) ||
				tc.failure && errors.Is(err, ErrUpdateNotRequested) {
				t.Fatalf("confirm = %v, want %v", err, tc.want)
			}
		})
	}
	if err := NewClient(okRunner(t)).ConfirmBranchUpdate(context.Background(), "o/r", commit, account, time.Time{}, until); err == nil {
		t.Fatal("confirmed an update without a request")
	}
	if err := NewClient(okRunner(t)).ConfirmBranchUpdate(context.Background(), "o/r", commit, 0, from, until); err == nil {
		t.Fatal("confirmed an update without a requesting account")
	}
}

func TestAccountID(t *testing.T) {
	for name, tc := range map[string]struct {
		out  string
		fail error
		want int64
	}{
		"known":        {out: `{"data":{"viewer":{"databaseId":7}}}`, want: 7},
		"missing":      {out: `{"data":{"viewer":{"databaseId":null}}}`},
		"partial":      {out: `{"data":{"viewer":{"databaseId":7}},"errors":[{"message":"timeout"}]}`},
		"read failure": {fail: errors.New("gh: Bad Gateway (HTTP 502)")},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				if !hasSeq(args, "--hostname", "github.com", "graphql", "-f", "query="+accountQuery) {
					t.Fatalf("call = %q", args)
				}
				return tc.out, tc.fail
			})
			if got, err := c.AccountID(context.Background()); got != tc.want || (err == nil) != (tc.want != 0) {
				t.Fatalf("account = %d, %v, want %d", got, err, tc.want)
			}
		})
	}
}

func okRunner(t *testing.T) func(context.Context, ...string) (string, error) {
	return func(_ context.Context, args ...string) (string, error) {
		t.Fatalf("unexpected call %q", args)
		return "", nil
	}
}
