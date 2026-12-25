package github

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func hasArgs(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		if reflect.DeepEqual(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

func snapshotJSON(mergeable, state, mergedAt string, draft, cross bool) string {
	c := "false"
	if cross {
		c = "true"
	}
	d := "false"
	if draft {
		d = "true"
	}
	return `{"number":9,"url":"https://github.com/o/r/pull/9","state":"` + state + `","mergedAt":"` + mergedAt +
		`","isDraft":` + d + `,"isCrossRepository":` + c + `,"baseRefName":"main","headRefName":"feat/issue-7-x",` +
		`"headRefOid":"` + strings.ToUpper(testSHA) + `","headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"},` +
		`"mergeable":"` + mergeable + `","mergeStateStatus":"DIRTY","labels":[{"name":"agent:claude"}]}`
}

func TestFetchPRSnapshot(t *testing.T) {
	gh, calls := installGH(t, func([]string) (string, error) {
		return snapshotJSON("CONFLICTING", "OPEN", "", false, false), nil
	})
	s, err := gh.FetchPRSnapshot(context.Background(), "o/r", "https://github.com/o/r/pull/9")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Conflicting() || !s.MergeableKnown() || s.IsMerged() || s.IsClosed() || !s.SameRepo ||
		s.HeadSHA != testSHA || !s.HasLabel("AGENT:CLAUDE") || !s.URLVerified || !s.DraftKnown || s.IsDraft || !s.LabelsComplete {
		t.Fatalf("snapshot = %+v", s)
	}
	if !hasArgs((*calls)[0], "pr", "view", "9", "--repo", "o/r", "--json", prSnapshotFields) {
		t.Fatalf("args = %v", (*calls)[0])
	}
	_, err = gh.FetchPRSnapshot(context.Background(), "o/r", "https://github.com/x/y/pull/9")
	if err == nil || err.Error() != "PR https://github.com/x/y/pull/9 belongs to x/y, not configured repository o/r" {
		t.Fatalf("foreign PR error = %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("foreign PR reached gh: %v", *calls)
	}
}

func TestParsePRSnapshotStates(t *testing.T) {
	cases := []struct {
		name                      string
		raw                       string
		merged, closed, known, cf bool
		same                      bool
	}{
		{"unknown", snapshotJSON("UNKNOWN", "OPEN", "", false, false), false, false, false, false, true},
		{"clean", snapshotJSON("MERGEABLE", "OPEN", "", false, false), false, false, true, false, true},
		{"merged", snapshotJSON("UNKNOWN", "MERGED", "2026-01-01T00:00:00Z", false, false), true, false, false, false, true},
		{"merged by mergedAt only", snapshotJSON("UNKNOWN", "OPEN", "2026-01-01T00:00:00Z", false, false), true, false, false, false, true},
		{"closed", snapshotJSON("CONFLICTING", "CLOSED", "", false, false), false, true, true, true, true},
		{"cross repository", snapshotJSON("CONFLICTING", "OPEN", "", false, true), false, false, true, true, false},
	}
	for _, c := range cases {
		s, err := parsePRSnapshot(c.raw, "o/r", "https://github.com/o/r/pull/9", 9)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if s.IsMerged() != c.merged || s.IsClosed() != c.closed || s.MergeableKnown() != c.known ||
			s.Conflicting() != c.cf || s.SameRepo != c.same {
			t.Errorf("%s: snapshot = %+v", c.name, s)
		}
	}
	if _, err := parsePRSnapshot(`{"number":8,"state":"OPEN"}`, "o/r", "u", 9); err == nil {
		t.Error("mismatched number accepted")
	}
	if _, err := parsePRSnapshot(`{"number":9}`, "o/r", "u", 9); err == nil {
		t.Error("missing state accepted")
	}
	if _, err := parsePRSnapshot(`not json`, "o/r", "u", 9); err == nil {
		t.Error("invalid JSON accepted")
	}
}

func TestParsePRSnapshotMergedAt(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want time.Time
	}{
		{"2026-12-24T23:59:30+02:00", time.Date(2026, 12, 24, 21, 59, 30, 0, time.UTC)},
		{"2026-12-25T00:00:00Z", time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)},
		{"", time.Time{}},
		{"yesterday", time.Time{}},
	} {
		s, err := parsePRSnapshot(snapshotJSON("UNKNOWN", "MERGED", c.raw, false, false), "o/r", "https://github.com/o/r/pull/9", 9)
		if err != nil {
			t.Fatalf("%q: %v", c.raw, err)
		}
		if !s.MergedAt.Equal(c.want) || s.MergedAt.Location() != time.UTC || !s.IsMerged() {
			t.Errorf("%q: merged at %v, want %v", c.raw, s.MergedAt, c.want)
		}
	}
}

func TestParsePRSnapshotClosedAt(t *testing.T) {
	closed := strings.Replace(snapshotJSON("UNKNOWN", "CLOSED", "", false, false), `"mergedAt":""`, `"mergedAt":"","closedAt":"2026-12-24T23:00:00+01:00"`, 1)
	s, err := parsePRSnapshot(closed, "o/r", "https://github.com/o/r/pull/9", 9)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 24, 22, 0, 0, 0, time.UTC); !s.ClosedAt.Equal(want) || s.ClosedAt.Location() != time.UTC || !s.IsClosed() || s.IsMerged() {
		t.Errorf("closed snapshot = %+v, want closed at %v without merge", s, want)
	}
	open, err := parsePRSnapshot(snapshotJSON("UNKNOWN", "OPEN", "", false, false), "o/r", "https://github.com/o/r/pull/9", 9)
	if err != nil {
		t.Fatal(err)
	}
	if !open.ClosedAt.IsZero() {
		t.Errorf("open PR closed at %v", open.ClosedAt)
	}
}

func TestParsePRSnapshotKeepsIdleAdmissionEvidence(t *testing.T) {
	const url = "https://github.com/o/r/pull/9"
	full := snapshotJSON("CONFLICTING", "OPEN", "", false, false)
	for _, tc := range []struct {
		name, raw                         string
		urlVerified, draftKnown, complete bool
		milestone                         int
	}{
		{"attached milestone", strings.TrimSuffix(full, "}") + `,"milestone":{"number":5}}`, true, true, true, 5},
		{"Draft missing", strings.Replace(full, `"isDraft":false,`, "", 1), true, false, true, 0},
		{"Draft null", strings.Replace(full, `"isDraft":false`, `"isDraft":null`, 1), true, false, true, 0},
		{"URL missing", strings.Replace(full, `"url":"`+url+`",`, "", 1), false, true, true, 0},
		{"URL mismatch", strings.Replace(full, url, "https://github.com/other/r/pull/9", 1), false, true, true, 0},
		{"labels missing", strings.Replace(full, `,"labels":[{"name":"agent:claude"}]`, "", 1), true, true, false, 0},
		{"labels null", strings.Replace(full, `[{"name":"agent:claude"}]`, "null", 1), true, true, false, 0},
		{"labels empty", strings.Replace(full, `[{"name":"agent:claude"}]`, "[]", 1), true, true, true, 0},
		{"labels at export limit", strings.Replace(full, `{"name":"agent:claude"}`,
			strings.Repeat(`{"name":"other"},`, 99)+`{"name":"agent:claude"}`, 1), true, true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := parsePRSnapshot(tc.raw, "o/r", url, 9)
			if err != nil {
				t.Fatal(err)
			}
			if s.URL != url || s.URLVerified != tc.urlVerified || s.DraftKnown != tc.draftKnown ||
				s.LabelsComplete != tc.complete || s.MilestoneNumber != tc.milestone {
				t.Errorf("snapshot = %+v", s)
			}
		})
	}
}

func TestDraftPR(t *testing.T) {
	gh, calls := installGH(t, func([]string) (string, error) { return "", nil })
	if err := gh.DraftPR(context.Background(), "o/r", "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	want := []string{"pr", "ready", "https://github.com/o/r/pull/9", "--repo", "o/r", "--undo"}
	if len(*calls) != 1 || !reflect.DeepEqual((*calls)[0], want) {
		t.Fatalf("calls = %v, want [%v]", *calls, want)
	}
}

func TestPRSnapshotErrorsKeepGHContext(t *testing.T) {
	const url = "https://github.com/o/r/pull/9"
	boom := errors.New("gh failed")
	gh, _ := installGH(t, func([]string) (string, error) { return "", boom })
	if _, err := gh.FetchPRSnapshot(context.Background(), "o/r", url); !errors.Is(err, boom) ||
		err.Error() != "gh pr view "+url+": gh failed" {
		t.Errorf("FetchPRSnapshot error = %v", err)
	}
	if err := gh.DraftPR(context.Background(), "o/r", url); !errors.Is(err, boom) ||
		err.Error() != "gh pr ready --undo "+url+": gh failed" {
		t.Errorf("DraftPR error = %v", err)
	}
	if _, err := gh.FetchPRSnapshot(context.Background(), "o/r", "not a url"); err == nil {
		t.Error("invalid URL accepted")
	}
}

func TestPRSnapshotPassesContextToGH(t *testing.T) {
	type ctxKey struct{}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "marker"))
	cancel()
	c := NewClient(func(ctx context.Context, _ ...string) (string, error) {
		if ctx.Value(ctxKey{}) != "marker" {
			t.Error("context value lost")
		}
		return "", ctx.Err()
	})
	const url = "https://github.com/o/r/pull/9"
	if _, err := c.FetchPRSnapshot(ctx, "o/r", url); !errors.Is(err, context.Canceled) {
		t.Errorf("FetchPRSnapshot error = %v, want cancellation", err)
	}
	if err := c.DraftPR(ctx, "o/r", url); !errors.Is(err, context.Canceled) {
		t.Errorf("DraftPR error = %v, want cancellation", err)
	}
}

func TestFetchPRSnapshotCancelsStalledQuery(t *testing.T) {
	started := make(chan struct{})
	c := NewClient(func(ctx context.Context, _ ...string) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.FetchPRSnapshot(ctx, "o/r", "https://github.com/o/r/pull/9")
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("FetchPRSnapshot error = %v, want cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FetchPRSnapshot did not return after cancellation")
	}
}

func TestPRSnapshotIndependentClients(t *testing.T) {
	const workers = 8
	var wg sync.WaitGroup
	for i := 1; i <= workers; i++ {
		wg.Add(1)
		go func(number int) {
			defer wg.Done()
			url := fmt.Sprintf("https://github.com/o/r/pull/%d", number)
			var calls [][]string
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, args)
				return fmt.Sprintf(`{"number":%d,"url":%q,"state":"OPEN","headRefOid":"%d"}`, number, url, number), nil
			})
			for n := 0; n < 20; n++ {
				s, err := c.FetchPRSnapshot(context.Background(), "o/r", url)
				if err != nil || s.Number != number || s.HeadSHA != fmt.Sprint(number) || !s.URLVerified {
					t.Errorf("client %d: snapshot = %+v, %v", number, s, err)
					return
				}
				if err := c.DraftPR(context.Background(), "o/r", url); err != nil {
					t.Errorf("client %d: DraftPR: %v", number, err)
					return
				}
			}
			if len(calls) != 40 {
				t.Errorf("client %d: %d calls, want 40", number, len(calls))
			}
			for _, call := range calls {
				if !hasArgs(call, "--repo", "o/r") || (!hasArgs(call, "view", fmt.Sprint(number)) && !hasArgs(call, "ready", url)) {
					t.Errorf("client %d: foreign call %v", number, call)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestParsePRURL(t *testing.T) {
	repo, n, err := ParsePRURL("https://github.com/o/r/pull/12")
	if err != nil || repo != "o/r" || n != 12 {
		t.Fatalf("ParsePRURL = %q, %d, %v", repo, n, err)
	}
	for _, in := range []string{
		"http://github.com/o/r/pull/12", "https://evil.com/o/r/pull/12", "https://github.com/o/r/issues/12",
		"https://github.com/o/r/pull/0", "https://github.com/o/r/pull/012", "https://github.com/o/r/pull/12/files",
		"https://github.com/o/r/pull/12?x=1", "o/r#12", "",
	} {
		if _, _, err := ParsePRURL(in); err == nil {
			t.Errorf("ParsePRURL(%q) succeeded, want error", in)
		}
	}
}
