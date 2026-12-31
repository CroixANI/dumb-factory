package delivery

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
)

func checkCommentBytes(t *testing.T, name, got string) {
	t.Helper()
	path := "testdata/comments/" + name + ".golden"
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s: got %q, want %q", name, got, want)
	}
}

func TestReviewCommentBytes(t *testing.T) {
	checkCommentBytes(t, "approval", formatReviewComment(1, 3, " claude ", " opus ", " "+strings.Repeat("a", 40), "approve", " Looks good.\n", nil))
	checkCommentBytes(t, "findings", formatReviewComment(2, 3, "codex", "", "bad", "request_changes", " ", []runner.ReviewComment{
		{File: " a.go ", Line: 4, Severity: " error ", Comment: "a\n b {{.Reviewer}}"},
		{Line: 3, Comment: "more"},
	}))
	checkCommentBytes(t, "empty", formatReviewComment(1, 1, "", "", "", "", "", nil))
	checkCommentBytes(t, "review-stopped", escalationNote(2, 3, fixFailed))
}

func TestConflictCommentBytes(t *testing.T) {
	for name, reason := range map[string]escalationReason{"conflict-stopped": "blocked", "ci-stopped": ciUnsafe, "repair-stopped": repairQuotaExhausted} {
		var got string
		ok := escalateConflict(context.Background(), slog.Default(), "o/r", "pr", reason,
			func(_ context.Context, _, _, body string) error { got = body; return nil },
			func(context.Context, string, string, string) error { return nil })
		if !ok {
			t.Fatalf("escalation failed for %s", name)
		}
		checkCommentBytes(t, name, got)
	}
}
