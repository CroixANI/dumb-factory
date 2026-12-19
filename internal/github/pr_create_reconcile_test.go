package github

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

const reconcileSHA = "0123456789abcdef0123456789abcdef01234567"

var reconcileStart = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

// reconcileNode renders one candidate; each key of drop is removed from it.
func reconcileNode(created time.Time, drop ...string) string {
	fields := map[string]string{
		"number": "16", "url": `"` + createdURL + `"`, "state": `"OPEN"`, "title": `"feat: x"`,
		"body": `"body\n\nCloses #5"`, "isDraft": "false", "isCrossRepository": "false",
		"baseRefName": `"main"`, "headRefName": `"feat/x"`, "headRefOid": `"` + reconcileSHA + `"`,
		"createdAt": `"` + created.Format(time.RFC3339) + `"`, "author": `{"login":"Me"}`,
		"headRepository": `{"nameWithOwner":"o/r"}`, "milestone": "null",
	}
	for _, k := range drop {
		delete(fields, k)
	}
	var parts []string
	for k, v := range fields {
		parts = append(parts, fmt.Sprintf("%q:%s", k, v))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func reconcileResponse(pageInfo string, nodes ...string) string {
	return `{"data":{"viewer":{"login":"me"},"repository":{"pullRequests":{"pageInfo":` + pageInfo +
		`,"nodes":[` + strings.Join(nodes, ",") + `]}}}}`
}

func TestConfirmCreatedPRReadsOnceWithBoundedQuery(t *testing.T) {
	gh, calls := installGH(t, func([]string) (string, error) {
		return reconcileResponse(`{"hasNextPage":false}`, reconcileNode(reconcileStart)), nil
	})
	url, err := gh.ConfirmCreatedPR(context.Background(), baseCreateRequest(), reconcileSHA, reconcileStart, reconcileStart)
	if err != nil || url != createdURL {
		t.Fatalf("ConfirmCreatedPR = %q, %v", url, err)
	}
	if len(*calls) != 1 {
		t.Fatalf("calls = %q, want one read", *calls)
	}
	args := (*calls)[0]
	if strings.Join(args[:3], " ") != "api graphql -f" || !strings.HasPrefix(args[3], "query=") {
		t.Fatalf("args = %q", args)
	}
	for _, want := range []string{"viewer{login}", "first:2", "pageInfo{hasNextPage}", "states:OPEN", "author{login}"} {
		if !strings.Contains(args[3], want) {
			t.Errorf("query lacks %q", want)
		}
	}
	for _, want := range []string{"owner=o", "name=r", "head=feat/x", "base=main"} {
		if !strings.Contains(strings.Join(args[4:], " "), want) {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	for _, a := range args {
		if a == "-F" || strings.Contains(a, "mutation") {
			t.Errorf("unexpected argument %q", a)
		}
	}
}

func TestConfirmCreatedPRFailsClosed(t *testing.T) {
	req := baseCreateRequest()
	node := reconcileNode(reconcileStart)
	ok := reconcileResponse(`{"hasNextPage":false}`, node)
	tests := map[string]string{
		"missing pageInfo":  reconcileResponse(`{}`, node),
		"null pageInfo":     reconcileResponse(`null`, node),
		"more pages":        reconcileResponse(`{"hasNextPage":true}`, node),
		"missing isDraft":   reconcileResponse(`{"hasNextPage":false}`, reconcileNode(reconcileStart, "isDraft")),
		"missing cross":     reconcileResponse(`{"hasNextPage":false}`, reconcileNode(reconcileStart, "isCrossRepository")),
		"missing createdAt": reconcileResponse(`{"hasNextPage":false}`, reconcileNode(reconcileStart, "createdAt")),
		"before the window": reconcileResponse(`{"hasNextPage":false}`, reconcileNode(reconcileStart.Add(-createdPRClockSkew-time.Second))),
		"after the window":  reconcileResponse(`{"hasNextPage":false}`, reconcileNode(reconcileStart.Add(createdPRClockSkew+time.Second))),
		"distant future":    reconcileResponse(`{"hasNextPage":false}`, reconcileNode(reconcileStart.AddDate(10, 0, 0))),
		"missing viewer":    strings.Replace(ok, `"viewer":{"login":"me"}`, `"viewer":null`, 1),
		"graphql errors":    strings.Replace(ok, `{"data"`, `{"errors":[{"message":"x"}],"data"`, 1),
		"no repository":     `{"data":{"viewer":{"login":"me"},"repository":null}}`,
		"trailing garbage":  ok + "{",
		"empty":             "",
	}
	for name, out := range tests {
		t.Run(name, func(t *testing.T) {
			gh, calls := installGH(t, func([]string) (string, error) { return out, nil })
			if url, err := gh.ConfirmCreatedPR(context.Background(), req, reconcileSHA, reconcileStart, reconcileStart); err == nil || url != "" {
				t.Fatalf("ConfirmCreatedPR = %q, %v; want a refusal", url, err)
			}
			if len(*calls) != 1 {
				t.Errorf("calls = %q", *calls)
			}
		})
	}
	t.Run("window edges are inclusive", func(t *testing.T) {
		for _, at := range []time.Time{reconcileStart.Add(-createdPRClockSkew), reconcileStart.Add(time.Minute + createdPRClockSkew)} {
			gh, _ := installGH(t, func([]string) (string, error) {
				return reconcileResponse(`{"hasNextPage":false}`, reconcileNode(at)), nil
			})
			if _, err := gh.ConfirmCreatedPR(context.Background(), req, reconcileSHA, reconcileStart, reconcileStart.Add(time.Minute)); err != nil {
				t.Errorf("created at %v: %v", at, err)
			}
		}
	})
}

func TestConfirmCreatedPRRefusesBeforeReading(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	bad := func(f func(*CreatePRRequest)) CreatePRRequest {
		r := baseCreateRequest()
		f(&r)
		return r
	}
	tests := map[string]struct {
		ctx  context.Context
		req  CreatePRRequest
		sha  string
		from time.Time
	}{
		"canceled":   {canceled, baseCreateRequest(), reconcileSHA, reconcileStart},
		"bad repo":   {context.Background(), bad(func(r *CreatePRRequest) { r.Repo = "o" }), reconcileSHA, reconcileStart},
		"no head":    {context.Background(), bad(func(r *CreatePRRequest) { r.Head = "" }), reconcileSHA, reconcileStart},
		"no base":    {context.Background(), bad(func(r *CreatePRRequest) { r.Base = "" }), reconcileSHA, reconcileStart},
		"short head": {context.Background(), baseCreateRequest(), reconcileSHA[:7], reconcileStart},
		"zero start": {context.Background(), baseCreateRequest(), reconcileSHA, time.Time{}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			gh, calls := installGH(t, func([]string) (string, error) { return "", nil })
			if _, err := gh.ConfirmCreatedPR(tc.ctx, tc.req, tc.sha, tc.from, reconcileStart); err == nil {
				t.Fatal("want an error")
			}
			if len(*calls) != 0 {
				t.Errorf("calls = %q, want none", *calls)
			}
		})
	}
	t.Run("finish before start", func(t *testing.T) {
		gh, calls := installGH(t, func([]string) (string, error) { return "", nil })
		if _, err := gh.ConfirmCreatedPR(context.Background(), baseCreateRequest(), reconcileSHA, reconcileStart, reconcileStart.Add(-time.Hour)); err == nil || len(*calls) != 0 {
			t.Fatalf("err = %v, calls %q", err, *calls)
		}
	})
}
