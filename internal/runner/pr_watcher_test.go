package runner

import (
	"log/slog"
	"testing"
)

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
