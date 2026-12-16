package runner

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestWaitForMergeCancelsStalledQuery checks that shutdown while a PR state
// query is stalled cancels the query and stops waiting.
func TestWaitForMergeCancelsStalledQuery(t *testing.T) {
	started := make(chan struct{})
	orig := ghRunner
	ghRunner = func(ctx context.Context, _ ...string) (string, error) {
		close(started)
		<-ctx.Done() // a stalled gh pr view only returns on cancellation
		return "", ctx.Err()
	}
	t.Cleanup(func() { ghRunner = orig })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan PROutcome, 1)
	go func() {
		done <- WaitForMerge(ctx, "https://github.com/o/r/pull/1", time.Hour, discardLogger())
	}()
	<-started
	cancel()
	select {
	case got := <-done:
		if got != PRCanceled {
			t.Errorf("outcome = %q, want %q", got, PRCanceled)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitForMerge did not return after cancellation")
	}
}

func TestWaitForMergeReportsMerge(t *testing.T) {
	calls := 0
	orig := ghRunner
	ghRunner = func(context.Context, ...string) (string, error) {
		calls++
		if calls == 1 {
			return `{"state":"OPEN","mergedAt":""}`, nil
		}
		return `{"state":"MERGED","mergedAt":"2026-12-16T00:00:00Z"}`, nil
	}
	t.Cleanup(func() { ghRunner = orig })

	got := WaitForMerge(context.Background(), "https://github.com/o/r/pull/1", time.Millisecond, discardLogger())
	if got != PRMerged || calls != 2 {
		t.Errorf("outcome = %q after %d queries, want merged after 2", got, calls)
	}
}

func TestParsePRState(t *testing.T) {
	logger := slog.Default()

	tests := []struct {
		name       string
		raw        string
		wantState  string
		wantMerged bool
	}{
		{
			name:       "open PR",
			raw:        `{"state":"OPEN","mergedAt":""}`,
			wantState:  "OPEN",
			wantMerged: false,
		},
		{
			name:       "merged PR",
			raw:        `{"state":"MERGED","mergedAt":"2026-12-16T00:00:00Z"}`,
			wantState:  "MERGED",
			wantMerged: true,
		},
		{
			name:       "closed unmerged PR",
			raw:        `{"state":"CLOSED","mergedAt":""}`,
			wantState:  "CLOSED",
			wantMerged: false,
		},
		{
			name:       "invalid JSON",
			raw:        `not-json`,
			wantState:  "UNKNOWN",
			wantMerged: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state, merged := parsePRState(tc.raw, "https://github.com/o/r/pull/1", logger)
			if state != tc.wantState || merged != tc.wantMerged {
				t.Errorf("parsePRState() = (%q, %v), want (%q, %v)", state, merged, tc.wantState, tc.wantMerged)
			}
		})
	}
}
