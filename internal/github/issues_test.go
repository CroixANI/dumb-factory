package github

import (
	"reflect"
	"testing"
)

func TestBlockedByInBody(t *testing.T) {
	open := map[int]bool{
		2: true,
		5: true,
		9: true,
	}

	tests := []struct {
		name string
		body string
		want []int
	}{
		{
			name: "no blockers",
			body: "Regular task description without dependencies.",
			want: nil,
		},
		{
			name: "single open blocker",
			body: "### Dependencies\nBlocked by #5\n",
			want: []int{5},
		},
		{
			name: "case insensitive and multiple blockers with closed and duplicates",
			body: "blocked by #9\nBlocked   by #2\nBlocked by #99\nBLOCKED BY #2",
			want: []int{2, 9},
		},
		{
			name: "only closed blockers",
			body: "Blocked by #1\nBlocked by #3",
			want: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := BlockedByInBody(tc.body, open)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("BlockedByInBody() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSkipReason(t *testing.T) {
	tests := []struct {
		name          string
		labels        []Label
		requiredLabel string
		wantSkip      bool
	}{
		{
			name:     "skips parent feature even without required label",
			labels:   []Label{{Name: "type:feature"}},
			wantSkip: true,
		},
		{
			name:          "skips parent feature even if required label present",
			labels:        []Label{{Name: "TYPE:FEATURE"}, {Name: "agent:ready"}},
			requiredLabel: "agent:ready",
			wantSkip:      true,
		},
		{
			name:     "allows task without required label",
			labels:   []Label{{Name: "type:task"}},
			wantSkip: false,
		},
		{
			name:          "skips task missing required label",
			labels:        []Label{{Name: "type:task"}},
			requiredLabel: "agent:ready",
			wantSkip:      true,
		},
		{
			name:          "allows task with required label case-insensitive",
			labels:        []Label{{Name: "type:task"}, {Name: "Agent:Ready"}},
			requiredLabel: "agent:ready",
			wantSkip:      false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			iss := Issue{Number: 10, Title: "Test", Labels: tc.labels}
			reason := skipReason(iss, tc.requiredLabel)
			if gotSkip := reason != ""; gotSkip != tc.wantSkip {
				t.Errorf("skipReason() = %q (skip=%v), want skip=%v", reason, gotSkip, tc.wantSkip)
			}
		})
	}
}

func TestMergeUniqueInts(t *testing.T) {
	got := mergeUniqueInts([]int{5, 2}, []int{2, 9, 5})
	want := []int{2, 5, 9}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mergeUniqueInts() = %v, want %v", got, want)
	}
}
