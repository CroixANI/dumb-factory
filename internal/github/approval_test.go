package github

import (
	"context"
	_ "embed"
	"errors"
	"strings"
	"testing"
)

//go:embed testdata/launch-approval.json
var launchApprovalJSON string

func TestLaunchApproval(t *testing.T) {
	response := launchApprovalJSON
	for _, tc := range []struct {
		name, from, to string
		allow          bool
	}{
		{"fresh", "", "", true},
		{"private", "PUBLIC", "PRIVATE", true},
		{"missing visibility", "PUBLIC", "", false},
		{"foreign repository", "o/r", "o/s", false},
		{"wrong actor", `"actor":{"login":"maintainer"`, `"actor":{"login":"other"`, false},
		{"read only", "WRITE", "READ", false},
		{"edited", "null", `"2026-01-03T00:00:00Z"`, false},
		{"same second", "null", `"2026-01-02T00:00:00Z"`, false},
		{"earlier edit", "null", `"2026-01-01T00:00:00Z"`, true},
		{"missing edit field", "lastEditedAt", "unknown", false},
		{"renamed", "LabeledEvent", "RenamedTitleEvent", false},
		{"reopened", "LabeledEvent", "ReopenedEvent", false},
		{"removed", "LabeledEvent", "UnlabeledEvent", false},
		{"missing label", "agent:ready", "type:task", false},
		{"snapshot mismatch", "details", "changed", false},
		{"closed", "OPEN", "CLOSED", false},
		{"partial", "false", "true", false},
		{"comment", "LabeledEvent", "IssueComment", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewClient(func(context.Context, ...string) (string, error) {
				return strings.Replace(response, tc.from, tc.to, 1), nil
			})
			err := c.AuthorizeLaunch(context.Background(), "o", "r", Issue{Number: 7, Title: "task", Body: "details"})
			if (err == nil) != tc.allow {
				t.Fatalf("allow=%t, err=%v", tc.allow, err)
			}
		})
	}
}

func TestUnboundLaunch(t *testing.T) {
	for _, visibility := range []string{"PRIVATE", "INTERNAL", "PUBLIC", ""} {
		c := NewClient(func(context.Context, ...string) (string, error) {
			return `{"data":{"repository":{"nameWithOwner":"o/r","visibility":"` + visibility + `"}}}`, nil
		})
		err := c.AuthorizeLaunch(context.Background(), "o", "r", Issue{})
		if (err == nil) != (visibility == "PRIVATE") {
			t.Errorf("visibility %q: %v", visibility, err)
		}
	}
}

//go:embed testdata/archive-approval.json
var archiveApprovalJSON string

func TestArchiveApproval(t *testing.T) {
	ms := MilestoneInfo{Number: 7, Title: "release/0.0.8", Description: "scope", State: "open", ClosedIssues: 1}
	for _, tc := range []struct {
		name, from, to string
		allow          bool
	}{
		{"completed release", "", "", true},
		{"internal", "PUBLIC", "INTERNAL", true},
		{"private", "PUBLIC", "PRIVATE", true},
		{"wrong repository", "o/r", "o/s", false},
		{"unknown visibility", "PUBLIC", "", false},
		{"no viewer", "maintainer", "", false},
		{"read only", "WRITE", "READ", false},
		{"wrong number", `"number":7`, `"number":8`, false},
		{"renamed", "release/0.0.8", "release/0.0.9", false},
		{"edited", "scope", "other", false},
		{"missing description", "description", "other", false},
		{"closed", "OPEN", "CLOSED", false},
		{"incomplete", "totalCount", "missing", false},
		{"reopened task", `"totalCount":0`, `"totalCount":1`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				if !strings.Contains(strings.Join(args, " "), "ArchiveApproval") {
					t.Fatal("expected archive authorization query")
				}
				return strings.Replace(archiveApprovalJSON, tc.from, tc.to, 1), nil
			})
			if err := c.AuthorizeArchive(context.Background(), "o", "r", ms); (err == nil) != tc.allow {
				t.Fatalf("allow=%t err=%v", tc.allow, err)
			}
		})
	}
}

func TestFreeSlotApprovalErrors(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		want     error
	}{
		{"WRITE", "READ", ErrApprovalRefused},
		{"LabeledEvent", "UnlabeledEvent", ErrApprovalRefused},
		{"details", "edited", ErrApprovalRefused},
		{"lastEditedAt", "missing", ErrIncomplete},
		{"timelineItems", "missing", ErrIncomplete},
		{"hasNextPage", "missing", ErrIncomplete},
	} {
		calls := 0
		c := NewClient(func(context.Context, ...string) (string, error) {
			calls++
			return strings.Replace(launchApprovalJSON, tc.from, tc.to, 1), nil
		})
		err := c.AuthorizeLaunch(context.Background(), "o", "r", Issue{Number: 7, Title: "task", Body: "details"})
		if !errors.Is(err, tc.want) || calls != 1 {
			t.Errorf("%s: got %v after %d calls, want %v", tc.from, err, calls, tc.want)
		}
	}
}
