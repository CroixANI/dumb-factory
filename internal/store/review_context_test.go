package store

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestReviewContextSurvivesReadyButCannotResumeAPullRequest(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	key := ReviewContextKey{Repository: "o/r", PR: 9, Issue: 5, Branch: "issue-5", Head: testSHA2}
	rounds := []ReviewExcerpt{
		{Round: 1, Head: testSHA1, Fix: testSHA2, Findings: "missing test"},
		{Round: 2, Head: testSHA2, Approved: true, Findings: "tested"},
	}
	mustSave(t, records, baseRecord(9))
	if err := records.SaveReviewContext(key, rounds); err != nil {
		t.Fatal(err)
	}
	if err := records.Retire(9, ReviewOutcomeReady); err != nil {
		t.Fatal(err)
	}
	if got, err := records.LoadReviewContext(key); err != nil || !slices.Equal(got, rounds) {
		t.Fatalf("context = %+v, %v", got, err)
	}
	if prs, err := records.List(); err != nil || len(prs) != 0 {
		t.Fatalf("resumable PRs = %v, %v", prs, err)
	}
	for _, change := range []func(*ReviewContextKey){
		func(k *ReviewContextKey) { k.Head = testSHA1 },
		func(k *ReviewContextKey) { k.PR++ },
		func(k *ReviewContextKey) { k.Issue++ },
		func(k *ReviewContextKey) { k.Repository = "o/other" },
		func(k *ReviewContextKey) { k.Branch = "other" },
	} {
		other := key
		change(&other)
		if got, err := records.LoadReviewContext(other); err != nil || len(got) != 0 {
			t.Errorf("unexpected context for %+v: %v, %v", other, got, err)
		}
	}
}

func TestReviewContextRejectsInvalidExcerpts(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	key := ReviewContextKey{Repository: "o/r", PR: 9, Issue: 5, Branch: "issue-5", Head: testSHA2}

	for _, bad := range []ReviewExcerpt{
		{Head: "invalid", Fix: testSHA2, CIRun: 7},
		{Head: testSHA1, Fix: testSHA2, CIRun: 7, Approved: true},
		{Head: testSHA1, Round: 1, Approved: true},
		{Head: testSHA1, Fix: testSHA2, CIRun: 7, Findings: strings.Repeat("x", 4096)},
	} {
		if err := records.SaveReviewContext(key, []ReviewExcerpt{bad}); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("invalid latest entry = %v", err)
		}
	}
	if err := os.WriteFile(records.contextPath(9), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := records.LoadReviewContext(key); !errors.Is(err, ErrReviewRecordCorrupt) {
		t.Fatalf("corrupt context = %v", err)
	}
}
