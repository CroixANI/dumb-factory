package github

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const (
	branchRulesCall = "repos/o/r/rules/branches/main"
	protectionCall  = "repos/o/r/branches/main/protection/required_status_checks"
)

func TestRequiresUpToDateMain(t *testing.T) {
	const (
		strictRule  = `[{"type":"deletion"},{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true}}]`
		looseRule   = `[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false}}]`
		unprotected = "gh: Branch not protected (HTTP 404)"
	)
	for name, tc := range map[string]struct {
		rules, rulesErr, protection, protectionErr string
		want                                       bool
		wantErr                                    error
	}{
		"strict ruleset":              {rules: strictRule, want: true},
		"strict classic protection":   {rules: "[]", protection: `{"strict":true}`, want: true},
		"unreadable rulesets, strict": {rulesErr: "gh: Not Found (HTTP 404)", protection: `{"strict":true}`, want: true},
		"loose rules":                 {rules: looseRule, protection: `{"strict":false}`},
		"no protection":               {rules: "[]", protectionErr: unprotected},
		"no required checks":          {rules: "[]", protectionErr: "gh: Required status checks not enabled (HTTP 404)"},
		"classic needs admin":         {rules: looseRule, protectionErr: "gh: Resource not accessible by personal access token (HTTP 403)", wantErr: ErrForbidden},
		"classic hidden":              {rules: "[]", protectionErr: "gh: Not Found (HTTP 404)", wantErr: ErrNotFound},
		"unreadable rulesets":         {rulesErr: "gh: Not Found (HTTP 404)", protectionErr: unprotected, wantErr: ErrNotFound},
		"incomplete protection":       {rules: "[]", protection: "{}", wantErr: ErrIncomplete},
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
		fail               string
		failed, isRejected bool
	}{
		"accepted":     {},
		"head changed": {fail: "gh: expected head sha didn’t match current head ref. (HTTP 422)", failed: true, isRejected: true},
		"conflict":     {fail: "gh: merge conflict between base and head (HTTP 422)", failed: true, isRejected: true},
		"forbidden":    {fail: "gh: Resource not accessible by integration (HTTP 403)", failed: true, isRejected: true},
		"server error": {fail: "gh: Bad Gateway (HTTP 502)", failed: true},
		"timeout":      {fail: "net/http: TLS handshake timeout", failed: true},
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
			if (err != nil) != tc.failed || errors.Is(err, ErrUpdateRejected) != tc.isRejected {
				t.Fatalf("update = %v", err)
			}
		})
	}
	if err := NewClient(okRunner(t)).UpdatePRBranch(context.Background(), "o/r", 9, ""); err == nil {
		t.Fatal("sent an update without the expected head")
	}
}

func okRunner(t *testing.T) func(context.Context, ...string) (string, error) {
	return func(_ context.Context, args ...string) (string, error) {
		t.Fatalf("unexpected call %q", args)
		return "", nil
	}
}
