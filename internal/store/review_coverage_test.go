package store

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

// interimRecord is what the ordinary review writes: an interim record of one
// round, with the coverage the test names.
func interimRecord(pr int, coverage ReviewCoverage) ReviewRecord {
	rec := baseRecord(pr)
	rec.Interim = true
	rec.Coverage = coverage
	return rec
}

// TestReviewRecordCoverageIsOptInAndFailsClosed pins what makes a record a
// candidate for later reconciliation: only the explicit, positive coverage of
// this build. A record written before the field existed, one that names no
// coverage and one that lapsed are never candidates, and a candidate still
// never authorizes anything by itself.
func TestReviewRecordCoverageIsOptInAndFailsClosed(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	for _, tc := range []struct {
		name      string
		coverage  ReviewCoverage
		candidate bool
	}{
		{"older build without the field", ReviewCoverageNone, false},
		{"lapsed", ReviewCoverageLapsed, false},
		{"intents-v1", ReviewCoverageIntentsV1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := mustSave(t, recs, interimRecord(7, tc.coverage))
			loaded, err := recs.Load(7)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if saved.ReconciliationCandidate() != tc.candidate || loaded.ReconciliationCandidate() != tc.candidate {
				t.Errorf("candidate = %v/%v, want %v (%+v)", saved.ReconciliationCandidate(), loaded.ReconciliationCandidate(), tc.candidate, loaded)
			}
			// Whatever the coverage, an interim record is evidence to reconcile,
			// never a permission: the mark stays.
			if !loaded.Interim {
				t.Errorf("record lost its interim mark: %+v", loaded)
			}
			if err := recs.Retire(7, ReviewOutcomeClosed); err != nil {
				t.Fatal(err)
			}
		})
	}
	if (ReviewRecord{}).ReconciliationCandidate() {
		t.Error("the zero record is a candidate")
	}
}

// TestReviewRecordWithoutCoverageIsStoredWithoutTheField checks the wire form of
// an older record: no coverage key at all, which must load as not a candidate.
func TestReviewRecordWithoutCoverageIsStoredWithoutTheField(t *testing.T) {
	l, recs := openRecords(t, t.TempDir(), "o", "r")
	mustSave(t, recs, interimRecord(7, ReviewCoverageNone))
	data, err := os.ReadFile(recordFile(l, 7))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(`"coverage"`)) || bytes.Contains(data, []byte(`"escalation"`)) {
		t.Errorf("an older-style record carries the new fields:\n%s", data)
	}
	rec, err := recs.Load(7)
	if err != nil || rec.ReconciliationCandidate() {
		t.Fatalf("Load = %+v, %v; want a record that is not a candidate", rec, err)
	}
}

func TestReviewRecordUnknownCoverageIsCorrupt(t *testing.T) {
	for _, value := range []string{"intents-v2", "full", "true", "1", "INTENTS-V1"} {
		t.Run(value, func(t *testing.T) {
			l, recs := openRecords(t, t.TempDir(), "o", "r")
			mustSave(t, recs, interimRecord(7, ReviewCoverageIntentsV1))
			path := recordFile(l, 7)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			forged := bytes.Replace(data, []byte(`"coverage": "intents-v1"`), []byte(`"coverage": "`+value+`"`), 1)
			if bytes.Equal(forged, data) {
				t.Fatalf("coverage not found in:\n%s", data)
			}
			if err := os.WriteFile(path, forged, 0o600); err != nil {
				t.Fatal(err)
			}
			rec, err := recs.Load(7)
			if !errors.Is(err, ErrReviewRecordCorrupt) || rec.ReconciliationCandidate() {
				t.Fatalf("Load = %+v, %v; want ErrReviewRecordCorrupt and no candidate", rec, err)
			}
			// The damaged evidence is never replaced by a save.
			if _, err := recs.Save(interimRecord(7, ReviewCoverageIntentsV1)); !errors.Is(err, ErrReviewRecordCorrupt) {
				t.Errorf("Save over unknown coverage = %v, want ErrReviewRecordCorrupt", err)
			}
			if after, _ := os.ReadFile(path); !bytes.Equal(after, forged) {
				t.Error("the damaged record was rewritten")
			}
		})
	}
}

func TestReviewRecordUnknownCoverageIsRefusedOnSave(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	if _, err := recs.Save(interimRecord(7, ReviewCoverage("intents-v2"))); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("Save = %v, want ErrReviewRecordInvalid", err)
	}
	if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordMissing) {
		t.Fatalf("a refused save left a record: %v", err)
	}
}

// TestReviewRecordCoverageOnlyLapses checks that coverage can be given up but
// never regained: a later save cannot promote an older or lapsed record, and
// positive coverage cannot be dropped silently either.
func TestReviewRecordCoverageOnlyLapses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		from, to   ReviewCoverage
		wantErr    bool
		wantStored ReviewCoverage
	}{
		{"stay positive", ReviewCoverageIntentsV1, ReviewCoverageIntentsV1, false, ReviewCoverageIntentsV1},
		{"lapse", ReviewCoverageIntentsV1, ReviewCoverageLapsed, false, ReviewCoverageLapsed},
		{"stay lapsed", ReviewCoverageLapsed, ReviewCoverageLapsed, false, ReviewCoverageLapsed},
		{"stay unknown", ReviewCoverageNone, ReviewCoverageNone, false, ReviewCoverageNone},
		{"promote unknown", ReviewCoverageNone, ReviewCoverageIntentsV1, true, ReviewCoverageNone},
		{"promote lapsed", ReviewCoverageLapsed, ReviewCoverageIntentsV1, true, ReviewCoverageLapsed},
		{"drop positive", ReviewCoverageIntentsV1, ReviewCoverageNone, true, ReviewCoverageIntentsV1},
		{"lapse unknown", ReviewCoverageNone, ReviewCoverageLapsed, true, ReviewCoverageNone},
		{"unlapse", ReviewCoverageLapsed, ReviewCoverageNone, true, ReviewCoverageLapsed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, recs := openRecords(t, t.TempDir(), "o", "r")
			first := mustSave(t, recs, interimRecord(7, tc.from))
			next := interimRecord(7, tc.to)
			next.Revision = first.Revision
			next.Round = 1
			_, err := recs.Save(next)
			if tc.wantErr != errors.Is(err, ErrReviewRecordInvalid) || (!tc.wantErr && err != nil) {
				t.Fatalf("Save = %v, wantErr %v", err, tc.wantErr)
			}
			got, err := recs.Load(7)
			if err != nil || got.Coverage != tc.wantStored {
				t.Fatalf("stored coverage = %q (%v), want %q", got.Coverage, err, tc.wantStored)
			}
		})
	}
}

func technical(reason string) *ReviewEscalation {
	return &ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: reason}
}

// TestReviewRecordEscalationKeepsTheKindOfHandoff checks that a record can say
// why the factory stopped, in a closed set of kinds: a technical failure that a
// later explicit retry may continue, or a handoff that is a person's decision.
// Nothing about a label is stored here: the label is a separate effect and
// never says which of the two it was.
func TestReviewRecordEscalationKeepsTheKindOfHandoff(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	for _, esc := range []*ReviewEscalation{
		technical("the reviewer failed"),
		{Kind: ReviewEscalationHandoff, Reason: "the reviewer still requests changes after the final round"},
	} {
		rec := interimRecord(7, ReviewCoverageIntentsV1)
		rec.Escalation = esc
		saved := mustSave(t, recs, rec)
		loaded, err := recs.Load(7)
		if err != nil || loaded.Escalation == nil || *loaded.Escalation != *esc || saved.Escalation == esc {
			t.Fatalf("escalation round trip = %+v (%v), want a copy of %+v", loaded.Escalation, err, esc)
		}
		if err := recs.Retire(7, ReviewOutcomeClosed); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReviewRecordEscalationIsValidated(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	for name, esc := range map[string]*ReviewEscalation{
		"unknown kind":  {Kind: "risk", Reason: "x"},
		"no kind":       {Reason: "x"},
		"no reason":     {Kind: ReviewEscalationTechnical},
		"control chars": technical("bad\x00reason"),
		"newline":       technical("two\nlines"),
		"invalid UTF-8": technical("bad\xffreason"),
		"too long":      technical(strings.Repeat("x", MaxReviewReasonBytes+1)),
	} {
		rec := interimRecord(7, ReviewCoverageIntentsV1)
		rec.Escalation = esc
		if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Errorf("%s: Save = %v, want ErrReviewRecordInvalid", name, err)
		}
	}
	if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordMissing) {
		t.Fatalf("a refused save left a record: %v", err)
	}
	rec := interimRecord(7, ReviewCoverageIntentsV1)
	rec.Escalation = technical(strings.Repeat("x", MaxReviewReasonBytes))
	mustSave(t, recs, rec)
}

// TestReviewRecordEscalationIsFixedWithinARound checks that the reason of a
// round, once recorded, can be neither dropped nor rewritten, while a new round
// starts without one.
func TestReviewRecordEscalationIsFixedWithinARound(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	first := interimRecord(7, ReviewCoverageIntentsV1)
	first.Escalation = technical("the reviewer failed")
	saved := mustSave(t, recs, first)

	for name, esc := range map[string]*ReviewEscalation{
		"dropped":   nil,
		"rewritten": technical("the coder reported an unsuccessful fix"),
		"reclassified": {
			Kind: ReviewEscalationHandoff, Reason: "the reviewer failed",
		},
	} {
		next := interimRecord(7, ReviewCoverageIntentsV1)
		next.Revision = saved.Revision
		next.Escalation = esc
		if _, err := recs.Save(next); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Errorf("%s: Save = %v, want ErrReviewRecordInvalid", name, err)
		}
	}
	same := interimRecord(7, ReviewCoverageIntentsV1)
	same.Revision = saved.Revision
	same.Escalation = technical("the reviewer failed")
	saved = mustSave(t, recs, same)

	nextRound := interimRecord(7, ReviewCoverageIntentsV1)
	nextRound.Revision = saved.Revision
	nextRound.Round = 2
	got := mustSave(t, recs, nextRound)
	if got.Escalation != nil {
		t.Errorf("a new round carries the old escalation: %+v", got.Escalation)
	}
}

// TestReviewRecordEscalationCanBeAddedToARound checks the usual order: the
// round exists first and the escalation is added to it.
func TestReviewRecordEscalationCanBeAddedToARound(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	saved := mustSave(t, recs, interimRecord(7, ReviewCoverageIntentsV1))
	next := saved
	next.Escalation = technical("pushing review fixes failed")
	got := mustSave(t, recs, next)
	if got.Escalation == nil || got.Escalation.Kind != ReviewEscalationTechnical || got.Revision != saved.Revision+1 {
		t.Fatalf("saved = %+v", got)
	}
}
