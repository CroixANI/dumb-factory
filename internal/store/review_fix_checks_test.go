package store

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
)

func preservedFixRecord(t *testing.T, recs *ReviewRecords, pr int, checks *ReviewFixChecks) ReviewRecord {
	t.Helper()
	rec := baseRecord(pr)
	rec.Phase, rec.Verdict = ReviewPhaseFix, requestChanges()
	rec = mustSave(t, recs, rec)
	rec.Phase, rec.FixSHA = ReviewPhasePush, testSHA2
	rec.PreservedFixRef = "refs/dumb-factory/preserved/resume-fix-" + rec.FixSHA
	rec.FixChecks = checks
	rec.Effects = []ReviewEffect{resumeFixEffect(rec, ReviewEffectAbsent)}
	return mustSave(t, recs, rec)
}

func savedChecks(sha string, names ...string) *ReviewFixChecks {
	c := &ReviewFixChecks{SHA: sha}
	for _, name := range names {
		c.Checks = append(c.Checks, ReviewCheck{Name: name, Run: []string{"npm", "run", name}})
	}
	return c
}

func TestReviewRecordSavesTheCheckResultOfAPreservedFix(t *testing.T) {
	l, recs := openRecords(t, t.TempDir(), "o", "r")
	want := savedChecks(testSHA2, "lint", "test")
	rec := preservedFixRecord(t, recs, 10, want)
	loaded, err := recs.Load(10)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.FixChecks, want) || !reflect.DeepEqual(loaded, rec) {
		t.Fatalf("loaded check result %+v, want %+v", loaded.FixChecks, want)
	}
	raw, err := os.ReadFile(recordFile(l, 10))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"fix_checks"`, `"sha": "` + testSHA2 + `"`, `"name": "lint"`, `"run": [`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("record file lacks %s:\n%s", key, raw)
		}
	}
	loaded.FixChecks.Checks[0].Run[0] = "changed"
	again, err := recs.Load(10)
	if err != nil || again.FixChecks.Checks[0].Run[0] != "npm" {
		t.Fatalf("a loaded record shares its checks: %+v, %v", again.FixChecks, err)
	}
}

func TestReviewRecordWithoutTheCheckResult(t *testing.T) {
	l, recs := openRecords(t, t.TempDir(), "o", "r")
	rec := preservedFixRecord(t, recs, 10, nil)
	raw, err := os.ReadFile(recordFile(l, 10))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "fix_checks") {
		t.Fatalf("a record without a check result names the field:\n%s", raw)
	}
	loaded, err := recs.Load(10)
	if err != nil || loaded.FixChecks != nil || loaded.PreservedFixRef != rec.PreservedFixRef {
		t.Fatalf("older record = %+v, %v", loaded, err)
	}
	ctx := context.Background()
	pending, err := recs.DispatchPreservedFix(ctx, loaded, func() error { return nil }, func() {})
	if err != nil || pending.Effects[0].State != ReviewEffectPending || pending.FixChecks != nil {
		t.Fatalf("dispatch of an older record = %+v, %v", pending, err)
	}
}

func TestReviewRecordRefusesAnInvalidCheckResult(t *testing.T) {
	for name, checks := range map[string]*ReviewFixChecks{
		"another SHA":       savedChecks(testSHA1, "test"),
		"no checks":         savedChecks(testSHA2),
		"no name":           {SHA: testSHA2, Checks: []ReviewCheck{{Run: []string{"npm"}}}},
		"no program":        {SHA: testSHA2, Checks: []ReviewCheck{{Name: "test"}}},
		"empty program arg": {SHA: testSHA2, Checks: []ReviewCheck{{Name: "test", Run: []string{" "}}}},
	} {
		t.Run(name, func(t *testing.T) {
			_, recs := openRecords(t, t.TempDir(), "o", "r")
			rec := preservedFixRecord(t, recs, 10, nil)
			rec.FixChecks = checks
			if _, err := recs.Save(rec); err == nil {
				t.Fatalf("saved check result %+v", checks)
			}
		})
	}
	t.Run("without a preserved fix", func(t *testing.T) {
		_, recs := openRecords(t, t.TempDir(), "o", "r")
		rec := baseRecord(10)
		rec.Phase, rec.Verdict, rec.FixChecks = ReviewPhaseFix, requestChanges(), savedChecks(testSHA2, "test")
		if _, err := recs.Save(rec); err == nil {
			t.Fatal("saved a check result without a preserved fix")
		}
	})
}

func TestReviewRecordReplacesTheCheckResultOnlyBeforeDispatch(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	rec := preservedFixRecord(t, recs, 10, nil)
	rec.FixChecks = savedChecks(testSHA2, "test")
	rec = mustSave(t, recs, rec)
	rec.FixChecks = savedChecks(testSHA2, "lint", "test")
	rec = mustSave(t, recs, rec)
	removed := rec
	removed.FixChecks = nil
	if _, err := recs.Save(removed); err == nil {
		t.Fatal("removed the check result of a preserved fix")
	}
	pending, err := recs.DispatchPreservedFix(context.Background(), rec, func() error { return nil }, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(pending.FixChecks, rec.FixChecks) {
		t.Fatalf("dispatch changed the check result: %+v", pending.FixChecks)
	}
	pending.FixChecks = savedChecks(testSHA2, "test")
	if _, err := recs.Save(pending); err == nil {
		t.Fatal("replaced the check result after the push was dispatched")
	}
}
