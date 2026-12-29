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

func TestFeatureArchiveBranchName(t *testing.T) {
	if got := FeatureArchiveBranchName(42); got != "spec/archive-feature-42" {
		t.Fatalf("branch = %q", got)
	}
	for branch, want := range map[string]int{
		"spec/archive-feature-42":   42,
		"spec/archive-feature-042":  0,
		"spec/archive-feature-0":    0,
		"spec/archive-feature-x":    0,
		"spec/archive-milestone-42": 0,
	} {
		if got := ParseFeatureArchiveBranch(branch); got != want {
			t.Errorf("ParseFeatureArchiveBranch(%q) = %d, want %d", branch, got, want)
		}
	}
}

func TestFeatureArchiveAccess(t *testing.T) {
	const response = `{"data":{"viewer":{"login":"maintainer"},"repository":{"nameWithOwner":"o/r","visibility":"PUBLIC","viewerPermission":"WRITE"}}}`
	for _, tc := range []struct {
		name, from, to  string
		allow, explicit bool
		incomplete      bool
	}{
		{name: "public writer", allow: true, explicit: true},
		{name: "internal", from: "PUBLIC", to: "INTERNAL", allow: true, explicit: true},
		{name: "private", from: "PUBLIC", to: "PRIVATE", allow: true},
		{name: "maintainer", from: "WRITE", to: "MAINTAIN", allow: true, explicit: true},
		{name: "admin", from: "WRITE", to: "ADMIN", allow: true, explicit: true},
		{name: "private read only", from: `"PUBLIC","viewerPermission":"WRITE"`, to: `"PRIVATE","viewerPermission":"READ"`},
		{name: "triage", from: "WRITE", to: "TRIAGE"},
		{name: "unknown permission", from: "WRITE", to: "", incomplete: true},
		{name: "no viewer", from: "maintainer", to: "", incomplete: true},
		{name: "wrong repository", from: "o/r", to: "o/s"},
		{name: "unknown visibility", from: "PUBLIC", to: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, strings.Join(args, " "))
				return strings.Replace(response, tc.from, tc.to, 1), nil
			})
			access, err := c.FeatureArchiveAccess(context.Background(), "o", "r")
			if (err == nil) != tc.allow {
				t.Fatalf("allow=%t, err=%v", tc.allow, err)
			}
			if len(calls) != 1 || !strings.Contains(calls[0], "query=query FeatureArchiveAccess") {
				t.Fatalf("calls = %q", calls)
			}
			if err != nil {
				if !errors.Is(err, ErrFeatureArchiveAuthority) || errors.Is(err, ErrIncomplete) != tc.incomplete {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if access.Repository != "o/r" || access.Viewer != "maintainer" || access.RequiresExplicitChanges() != tc.explicit {
				t.Fatalf("access = %+v", access)
			}
		})
	}
}

func featureArchivePRJSON(t *testing.T, items ...map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func featureArchivePRItem(number int, state string, merged bool, head string) map[string]any {
	item := map[string]any{
		"number":   number,
		"html_url": fmt.Sprintf("https://github.com/o/r/pull/%d", number),
		"state":    state,
		"head":     map[string]any{"ref": "spec/archive-feature-7", "sha": head, "repo": map[string]any{"full_name": "o/r"}},
		"base":     map[string]any{"ref": "main", "sha": strings.Repeat("0", 40), "repo": map[string]any{"full_name": "o/r"}},
	}
	if merged {
		item["merged_at"] = "2026-12-29T10:00:00Z"
	} else {
		item["merged_at"] = nil
	}
	return item
}

func TestFeatureArchivePRs(t *testing.T) {
	headA, headB, headC := strings.Repeat("a", 40), strings.Repeat("B", 40), strings.Repeat("c", 40)
	foreign := featureArchivePRItem(40, "open", false, headA)
	foreign["head"].(map[string]any)["repo"] = map[string]any{"full_name": "fork/r"}
	other := featureArchivePRItem(41, "open", false, headA)
	other["head"].(map[string]any)["ref"] = "spec/archive-feature-70"
	body := featureArchivePRJSON(t,
		featureArchivePRItem(12, "open", false, headB),
		featureArchivePRItem(9, "closed", true, headA),
		featureArchivePRItem(10, "closed", false, headC),
		foreign, other,
	)
	var calls []string
	c := NewClient(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return body, nil
	})
	got, err := c.FeatureArchivePRs(context.Background(), "o", "r", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := []FeatureArchivePR{
		{URL: "https://github.com/o/r/pull/9", Number: 9, Branch: "spec/archive-feature-7", HeadSHA: headA, State: PRStateMerged},
		{URL: "https://github.com/o/r/pull/10", Number: 10, Branch: "spec/archive-feature-7", HeadSHA: headC, State: PRStateClosed},
		{URL: "https://github.com/o/r/pull/12", Number: 12, Branch: "spec/archive-feature-7", HeadSHA: strings.ToLower(headB), State: PRStateOpen},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PRs = %+v", got)
	}
	wantCall := "api repos/o/r/pulls?state=all&base=main&head=o%3Aspec%2Farchive-feature-7&per_page=100&page=1"
	if len(calls) != 1 || calls[0] != wantCall {
		t.Fatalf("calls = %q", calls)
	}
}

func TestFeatureArchivePRsRejectsUnverifiedIdentity(t *testing.T) {
	head := strings.Repeat("a", 40)
	for name, mutate := range map[string]func(map[string]any){
		"missing head ref":     func(m map[string]any) { m["head"].(map[string]any)["ref"] = "" },
		"deleted head repo":    func(m map[string]any) { m["head"].(map[string]any)["repo"] = nil },
		"missing merged state": func(m map[string]any) { delete(m, "merged_at") },
		"invalid state":        func(m map[string]any) { m["state"] = "draft" },
		"open and merged":      func(m map[string]any) { m["merged_at"] = "2026-12-29T10:00:00Z" },
		"short head":           func(m map[string]any) { m["head"].(map[string]any)["sha"] = "abc" },
		"other base":           func(m map[string]any) { m["base"].(map[string]any)["ref"] = "release" },
		"foreign base":         func(m map[string]any) { m["base"].(map[string]any)["repo"] = map[string]any{"full_name": "o/s"} },
		"foreign URL":          func(m map[string]any) { m["html_url"] = "https://github.com/o/s/pull/5" },
		"missing number":       func(m map[string]any) { m["number"] = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			item := featureArchivePRItem(5, "open", false, head)
			mutate(item)
			body := featureArchivePRJSON(t, item)
			c := NewClient(func(context.Context, ...string) (string, error) { return body, nil })
			if got, err := c.FeatureArchivePRs(context.Background(), "o", "r", 7); err == nil {
				t.Fatalf("PRs = %+v, want error", got)
			}
		})
	}
}

func TestBranchHead(t *testing.T) {
	head := strings.Repeat("d", 40)
	for _, tc := range []struct {
		name, out, want string
		err             error
		fail            bool
	}{
		{name: "present", out: `{"ref":"refs/heads/spec/archive-feature-7","object":{"sha":"` + head + `"}}`, want: head},
		{name: "absent", err: errors.New("gh: Not Found (HTTP 404)")},
		{name: "forbidden", err: errors.New("gh: Forbidden (HTTP 403)"), fail: true},
		{name: "other ref", out: `{"ref":"refs/heads/main","object":{"sha":"` + head + `"}}`, fail: true},
		{name: "missing sha", out: `{"ref":"refs/heads/spec/archive-feature-7","object":{}}`, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, strings.Join(args, " "))
				return tc.out, tc.err
			})
			got, err := c.BranchHead(context.Background(), "o", "r", FeatureArchiveBranchName(7))
			if (err != nil) != tc.fail || got != tc.want {
				t.Fatalf("head = %q, err = %v", got, err)
			}
			if len(calls) != 1 || calls[0] != "api repos/o/r/git/ref/heads/spec/archive-feature-7" {
				t.Fatalf("calls = %q", calls)
			}
		})
	}
}

func TestBranchHeadEscapesEachSegment(t *testing.T) {
	var calls []string
	c := NewClient(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", errors.New("gh: Not Found (HTTP 404)")
	})
	if got, err := c.BranchHead(context.Background(), "o", "r", "spec/a b#c"); err != nil || got != "" {
		t.Fatalf("head = %q, err = %v", got, err)
	}
	if len(calls) != 1 || calls[0] != "api repos/o/r/git/ref/heads/spec/a%20b%23c" {
		t.Fatalf("calls = %q", calls)
	}
	for _, branch := range []string{"", " ", "spec//x", "/spec", "spec/"} {
		calls = nil
		if _, err := c.BranchHead(context.Background(), "o", "r", branch); err == nil || len(calls) != 0 {
			t.Errorf("branch %q: err = %v, calls = %q", branch, err, calls)
		}
	}
}
