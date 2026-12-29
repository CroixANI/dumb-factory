package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func sampleArchiveComparison() ArchiveComparison {
	return ArchiveComparison{
		Outcome: ArchiveComparisonMismatch, MilestoneNumber: 12,
		BaseSHA: strings.Repeat("a", 40), ArchiveSHA: strings.Repeat("b", 64), Resumed: true,
		Differences: 3, Missing: 1, Unexpected: 1, Content: 1, Mode: 1,
		Reasons: []string{"unchecked-task"},
	}
}

func TestArchiveComparisonRoundTripAndLegacySummary(t *testing.T) {
	s, _ := openTest(t)
	r := identitySummary()
	comparison := sampleArchiveComparison()
	r.ArchiveComparison = &comparison
	written, err := s.StartRun(r, t0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadSummary(written.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ArchiveComparison == nil || !reflect.DeepEqual(*got.ArchiveComparison, comparison) {
		t.Fatalf("comparison round trip = %+v, want %+v", got.ArchiveComparison, comparison)
	}
	data, err := json.Marshal(ArchiveComparison{Outcome: ArchiveComparisonMatch})
	if err != nil || string(data) != `{"outcome":"match"}` {
		t.Fatalf("minimal comparison JSON = %s, %v", data, err)
	}

	writeRawSummary(t, s, "legacy-1", legacySummaryJSON)
	legacy, err := s.ReadSummary("legacy-1")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.ArchiveComparison != nil {
		t.Fatalf("legacy run invented a comparison: %+v", legacy.ArchiveComparison)
	}
}

func TestNormalizeArchiveComparison(t *testing.T) {
	valid := sampleArchiveComparison()
	for _, tc := range []struct {
		name   string
		mutate func(*ArchiveComparison)
		want   func(*ArchiveComparison)
		ok     bool
	}{
		{name: "valid", mutate: func(*ArchiveComparison) {}, want: func(*ArchiveComparison) {}, ok: true},
		{name: "unknown outcome", mutate: func(c *ArchiveComparison) { c.Outcome = "applied" }},
		{name: "negative count", mutate: func(c *ArchiveComparison) { c.Missing = -1 }},
		{name: "match with differences", mutate: func(c *ArchiveComparison) { c.Outcome = ArchiveComparisonMatch }},
		{name: "mismatch without differences", mutate: func(c *ArchiveComparison) {
			c.Differences, c.Missing, c.Unexpected, c.Content, c.Mode = 0, 0, 0, 0, 0
		}},
		{name: "classified beyond total", mutate: func(c *ArchiveComparison) { c.Missing, c.Unexpected = 2, 2 }},
		{name: "skip with counts", mutate: func(c *ArchiveComparison) { c.Outcome = ArchiveComparisonSkipped }},
		{name: "unsafe identities", mutate: func(c *ArchiveComparison) { c.BaseSHA, c.ArchiveSHA = "main", strings.Repeat("A", 40) },
			want: func(c *ArchiveComparison) { c.BaseSHA, c.ArchiveSHA = "", "" }, ok: true},
		{name: "redacted reasons", mutate: func(c *ArchiveComparison) {
			c.Reasons = []string{"work-limit", "openspec/changes/secret/tasks.md", "token=abc", "Has Space", "work-limit",
				strings.Repeat("a", 41), "a", "b", "c", "d", "e", "f", "g", "h"}
		}, want: func(c *ArchiveComparison) {
			c.Reasons = []string{"a", "b", "c", "d", "e", "f", "g", "h"}
		}, ok: true},
		{name: "empty reasons", mutate: func(c *ArchiveComparison) { c.Reasons = []string{"Raw detail"} },
			want: func(c *ArchiveComparison) { c.Reasons = nil }, ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := valid
			input.Reasons = append([]string(nil), valid.Reasons...)
			tc.mutate(&input)
			got, ok := NormalizeArchiveComparison(input)
			if ok != tc.ok {
				t.Fatalf("normalize ok = %v, want %v for %+v", ok, tc.ok, input)
			}
			if !ok {
				return
			}
			want := valid
			want.Reasons = append([]string(nil), valid.Reasons...)
			tc.mutate(&want)
			tc.want(&want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("normalized = %+v, want %+v", got, want)
			}
		})
	}
}

func TestWriterKeepsFirstArchiveComparison(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	r, err := w.Begin(RunSummary{Kind: KindArchive, MilestoneNumber: 12, Stage: StageArchiving})
	if err != nil {
		t.Fatal(err)
	}
	invalid := ArchiveComparison{Outcome: "applied"}
	r.ArchiveComparison = &invalid
	w.Update(r, nil)
	r.ArchiveComparison = nil
	r.ProgressNote = "invalid dropped"
	w.Update(r, nil)
	waitFor(t, w, "invalid comparison", func(s *Snapshot) bool {
		return len(s.Active) == 1 && s.Active[0].ProgressNote == "invalid dropped"
	})
	if got := w.Snapshot().Active[0].ArchiveComparison; got != nil {
		t.Fatalf("writer kept an invalid comparison: %+v", got)
	}

	first := sampleArchiveComparison()
	r.ArchiveComparison = &first
	w.Update(r, nil)
	second := ArchiveComparison{Outcome: ArchiveComparisonMatch}
	r.ArchiveComparison = &second
	w.Update(r, nil)
	r.ArchiveComparison = nil
	r.ProgressNote = "later update"
	w.Update(r, nil)
	snap := waitFor(t, w, "later update", func(s *Snapshot) bool {
		return len(s.Active) == 1 && s.Active[0].ProgressNote == "later update"
	})
	got := snap.Active[0].ArchiveComparison
	if got == nil || !reflect.DeepEqual(*got, first) {
		t.Fatalf("active comparison = %+v, want the first %+v", got, first)
	}
	got.Reasons[0] = "reader"
	first.Reasons[0] = "caller"
	var persisted *ArchiveComparison
	be.set(func(f *fakeBackend) { persisted = cloneArchiveComparison(f.summaries[r.RunID].ArchiveComparison) })
	if persisted == nil || !reflect.DeepEqual(*persisted, sampleArchiveComparison()) {
		t.Fatalf("persisted comparison = %+v, want %+v", persisted, sampleArchiveComparison())
	}
}
