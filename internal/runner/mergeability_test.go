package runner

import (
	"context"
	"strings"
	"testing"
)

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
	gh := &fakeRunner{respond: func([]string) (string, error) {
		return snapshotJSON("CONFLICTING", "OPEN", "", false, false), nil
	}}
	installFakes(t, gh, nil)
	s, err := FetchPRSnapshot(context.Background(), "o/r", "https://github.com/o/r/pull/9")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Conflicting() || !s.MergeableKnown() || s.IsMerged() || s.IsClosed() || !s.SameRepo ||
		s.HeadSHA != testSHA || !s.HasLabel("AGENT:CLAUDE") || !s.URLVerified || !s.DraftKnown || s.IsDraft || !s.LabelsComplete {
		t.Fatalf("snapshot = %+v", s)
	}
	if !hasArgs(gh.calls[0], "pr", "view", "9", "--repo", "o/r") {
		t.Fatalf("args = %v", gh.calls[0])
	}
	if _, err := FetchPRSnapshot(context.Background(), "o/r", "https://github.com/x/y/pull/9"); err == nil {
		t.Fatal("foreign PR accepted")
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
	gh := &fakeRunner{}
	installFakes(t, gh, nil)
	if err := DraftPR(context.Background(), "o/r", "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	if !hasArgs(gh.calls[0], "pr", "ready", "https://github.com/o/r/pull/9", "--repo", "o/r", "--undo") {
		t.Fatalf("args = %v", gh.calls[0])
	}
	if hasArgs(gh.calls[0], "--force") {
		t.Fatal("unexpected --force")
	}
}
