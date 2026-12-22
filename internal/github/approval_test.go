package github

import (
	"context"
	_ "embed"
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
