package github

import (
	"context"
	"errors"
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

// TestDispatchState checks that fresh dispatch state is returned only when
// GitHub reports a complete, matching issue.
func TestDispatchState(t *testing.T) {
	tests := []struct {
		name      string
		resp      string
		wantCount int
		wantOpen  bool
		wantErr   bool
	}{
		{name: "open reopened", resp: `{"number":6,"state":"OPEN","timelineItems":{"totalCount":2}}`, wantCount: 2, wantOpen: true},
		{name: "closed", resp: `{"number":6,"state":"CLOSED","timelineItems":{"totalCount":1}}`, wantCount: 1},
		{name: "missing issue", resp: `null`, wantErr: true},
		{name: "missing count", resp: `{"number":6,"state":"OPEN"}`, wantErr: true},
		{name: "other issue", resp: `{"number":7,"state":"OPEN","timelineItems":{"totalCount":0}}`, wantErr: true},
		{name: "unknown state", resp: `{"number":6,"state":"MERGED","timelineItems":{"totalCount":0}}`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gh, calls := routeGH(t, func([]string) (string, error) {
				return `{"data":{"repository":{"issue":` + tc.resp + `}}}`, nil
			})
			count, open, err := gh.DispatchState(context.Background(), "o", "r", 6)
			if (err != nil) != tc.wantErr || count != tc.wantCount || open != tc.wantOpen {
				t.Errorf("DispatchState = %d, %v, %v; want %d, %v, error=%v",
					count, open, err, tc.wantCount, tc.wantOpen, tc.wantErr)
			}
			if tc.wantErr && !errors.Is(err, ErrIncomplete) {
				t.Errorf("error = %v, want ErrIncomplete", err)
			}
			if len(*calls) != 1 || argValue((*calls)[0], "number") != "6" {
				t.Errorf("gh calls = %v, want one query for issue 6", *calls)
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
