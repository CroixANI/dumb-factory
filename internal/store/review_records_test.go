package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testSHA1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testSHA2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// openRecords acquires owner/repo under root and returns its record handle.
func openRecords(t *testing.T, root, owner, repo string) (*RepoLock, *ReviewRecords) {
	t.Helper()
	l := mustAcquire(t, root, owner, repo)
	recs, err := l.ReviewRecords()
	if err != nil {
		t.Fatalf("ReviewRecords: %v", err)
	}
	return l, recs
}

func baseRecord(pr int) ReviewRecord {
	return ReviewRecord{
		Repository: "o/r",
		Issue:      5,
		PR:         pr,
		Branch:     "issue-5",
		HeadSHA:    testSHA1,
		Round:      1,
		MaxRounds:  3,
		Phase:      ReviewPhaseReview,
	}
}

func requestChanges() *ReviewVerdict {
	return &ReviewVerdict{
		Verdict:  ReviewVerdictRequestChanges,
		Provider: "claude",
		Model:    "opus",
		Summary:  "needs a fix",
		Findings: []ReviewFinding{
			{File: "main.go", Line: 12, Severity: "high", Comment: "handle the error"},
			{File: "util/x.go", Line: 0, Severity: "low", Comment: "rename"},
		},
	}
}

func approval() *ReviewVerdict {
	return &ReviewVerdict{Verdict: ReviewVerdictApprove, Summary: "looks good"}
}

func mustSave(t *testing.T, recs *ReviewRecords, rec ReviewRecord) ReviewRecord {
	t.Helper()
	got, err := recs.Save(rec)
	if err != nil {
		t.Fatalf("Save(pr %d, phase %s): %v", rec.PR, rec.Phase, err)
	}
	return got
}

func legacyFixRecord(pr int) ReviewRecord {
	start := baseRecord(pr)
	start.Phase, start.Verdict, start.Interim = ReviewPhaseFix, requestChanges(), false
	start.ResumeHandoff = &ReviewResumeHandoff{
		EscalationCommentID: "IC_2", LabelEventID: "LE_1",
		LegacyFix: &ReviewResumeLegacyFix{
			Label: "needs-human-review", ReviewCommentID: "IC_1",
			ReviewBodySHA256: strings.Repeat("a", 64), EscalationBodySHA256: strings.Repeat("b", 64),
		},
	}
	return start
}

func TestReviewRecordLegacyFixIsBoundThroughItsNextReview(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	start := legacyFixRecord(116)
	toPush := func(rec ReviewRecord) ReviewRecord {
		rec.Phase, rec.FixSHA = ReviewPhasePush, testSHA2
		rec.Effects = []ReviewEffect{{Key: "push:" + testSHA1 + ":" + testSHA2, Kind: ReviewEffectPush, State: ReviewEffectPending,
			Round: 1, HeadSHA: testSHA1, Target: testSHA2}}
		return rec
	}
	invalid := func(rec ReviewRecord) {
		t.Helper()
		if _, err := records.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("Save = %v, want invalid record", err)
		}
	}
	invalid(toPush(start))
	saved := mustSave(t, records, start)
	if _, err := records.Save(start); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("second create = %v, want stale", err)
	}
	for _, change := range []func(*ReviewRecord){
		func(r *ReviewRecord) { r.ResumeHandoff.LegacyFix.ReviewCommentID = "IC_other" },
		func(r *ReviewRecord) { r.ResumeHandoff.LegacyFix.EscalationBodySHA256 = strings.Repeat("c", 64) },
		func(r *ReviewRecord) { r.Verdict.Summary = "different verdict" },
		func(r *ReviewRecord) { r.Coverage = ReviewCoverageIntentsV1 },
		func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectAbsent },
		func(r *ReviewRecord) { r.Effects[0].Key = "repair:" + testSHA1 + ":" + testSHA2 },
	} {
		changed := toPush(cloneReviewRecord(saved))
		change(&changed)
		invalid(changed)
	}
	finished := mustSave(t, records, toPush(saved))
	got, err := records.Load(start.PR)
	if err != nil || !reflect.DeepEqual(got, finished) || !reflect.DeepEqual(got.ResumeHandoff, start.ResumeHandoff) {
		t.Fatalf("Load = %+v, %v, want %+v with the original binding", got, err, finished)
	}

	review := cloneReviewRecord(finished)
	review.HeadSHA, review.Round, review.Phase = testSHA2, 2, ReviewPhaseReview
	review.FixSHA, review.Verdict, review.Effects = "", nil, nil
	review.ResumeHandoff.LandedFix = &ReviewResumeLandedFix{ReviewedSHA: testSHA1, FixSHA: testSHA2}
	for _, change := range []func(*ReviewRecord){
		func(r *ReviewRecord) { r.Round++ },
		func(r *ReviewRecord) { r.MaxRounds-- },
		func(r *ReviewRecord) {
			r.HeadSHA, r.ResumeHandoff.LandedFix.FixSHA = strings.Repeat("c", 40), strings.Repeat("c", 40)
		},
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.ReviewedSHA = strings.Repeat("c", 40) },
		func(r *ReviewRecord) { r.ResumeHandoff.LegacyFix.ReviewCommentID = "IC_replaced" },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.ReviewCommentID = "IC_marked" },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.Preserved = true },
		func(r *ReviewRecord) { r.Phase, r.Verdict = ReviewPhaseVerdict, approval() },
	} {
		changed := cloneReviewRecord(review)
		change(&changed)
		invalid(changed)
	}
	review = mustSave(t, records, review)
	verdict := cloneReviewRecord(review)
	verdict.Phase, verdict.Verdict = ReviewPhaseVerdict, approval()
	verdict.Effects = []ReviewEffect{{Key: "round-2", Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: 2, HeadSHA: testSHA2}}
	invalid(verdict)
	verdict.Effects = nil
	verdict = mustSave(t, records, verdict)
	got, err = records.Load(start.PR)
	if err != nil || !reflect.DeepEqual(got, verdict) {
		t.Fatalf("Load = %+v, %v, want %+v with the next review verdict", got, err, verdict)
	}
}

func TestReviewRecordLegacyApprovalTransitions(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	for _, tc := range []struct {
		name string
		pr   int
	}{
		{"new verdict with intent", 116},
		{"inherited verdict", 117},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := func(rec ReviewRecord) {
				t.Helper()
				if _, err := records.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
					t.Fatalf("Save = %v, want invalid record", err)
				}
			}
			push := mustSave(t, records, legacyFixRecord(tc.pr))
			push.Phase, push.FixSHA = ReviewPhasePush, testSHA2
			push.PreservedFixRef = "refs/dumb-factory/preserved/resume-fix-" + testSHA2
			push.Effects = []ReviewEffect{resumeFixEffect(push, ReviewEffectAbsent)}
			push = mustSave(t, records, push)
			review := cloneReviewRecord(push)
			review.HeadSHA, review.Round, review.Phase = testSHA2, 2, ReviewPhaseReview
			review.FixSHA, review.PreservedFixRef, review.Verdict, review.Effects = "", "", nil, nil
			review.ResumeHandoff.LandedFix = &ReviewResumeLandedFix{ReviewedSHA: testSHA1, FixSHA: testSHA2, Preserved: true}
			invalid(review) // The preserved push is still absent.
			push.Effects[0].State = ReviewEffectConfirmed
			push = mustSave(t, records, push)
			review.Revision = push.Revision
			review = mustSave(t, records, review)

			verdict := cloneReviewRecord(review)
			verdict.Phase, verdict.Verdict = ReviewPhaseVerdict, approval()
			effect := ReviewEffect{Key: "df:v1:review:" + strings.Repeat("a", 64),
				Kind: ReviewEffectComment, HeadSHA: testSHA2, Round: 2, State: ReviewEffectAbsent}
			if tc.pr == 117 {
				verdict = mustSave(t, records, verdict)
				verdict.Effects = []ReviewEffect{effect}
				invalid(verdict)
				return
			}
			verdict.Effects = []ReviewEffect{effect}
			for _, change := range []func(*ReviewRecord){
				func(r *ReviewRecord) { r.Verdict = requestChanges() },
				func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectPending },
				func(r *ReviewRecord) { r.Effects[0].State, r.Effects[0].CommentID = ReviewEffectConfirmed, "IC_3" },
				func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.Preserved = false },
			} {
				rec := cloneReviewRecord(verdict)
				change(&rec)
				invalid(rec)
			}
			verdict = mustSave(t, records, verdict)
			confirmed := cloneReviewRecord(verdict)
			confirmed.Effects[0].State, confirmed.Effects[0].CommentID = ReviewEffectConfirmed, "IC_3"
			invalid(confirmed) // Absent may only advance through Pending.
			pending, err := records.DispatchReviewComment(context.Background(), verdict, effect.Key, func() error { return nil }, func() {})
			if err != nil {
				t.Fatal(err)
			}
			reset := cloneReviewRecord(pending)
			reset.Effects[0].State = ReviewEffectAbsent
			invalid(reset)
			confirmed.Revision = pending.Revision
			confirmed.Effects[0].CommentID = review.ResumeHandoff.LegacyFix.ReviewCommentID
			invalid(confirmed)
			confirmed.Effects[0].CommentID = "IC_3"
			confirmed = mustSave(t, records, confirmed)
			confirmed.Effects[0].CommentID = "IC_reposted"
			invalid(confirmed)
		})
	}
}

func TestCreateReviewRecordDoesNotClobberAPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-116.json")
	if err := createReviewRecord(path, []byte("first record")); err != nil {
		t.Fatal(err)
	}
	if err := createReviewRecord(path, []byte("second record")); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("second create = %v, want stale", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "first record" {
		t.Fatalf("record = %q, %v", got, err)
	}
}

func TestReviewResumeHandoffIsAdoptedAndImmutable(t *testing.T) {
	lock, recs := openRecords(t, t.TempDir(), "o", "r")
	rec := baseRecord(7)
	rec.Phase, rec.Verdict, rec.Coverage = ReviewPhaseFix, requestChanges(), ReviewCoverageIntentsV1
	rec.Escalation = &ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: "fix failed"}
	rec.Effects = []ReviewEffect{
		{Key: "review", Kind: ReviewEffectComment, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1, CommentID: "IC_1"},
		{Key: "escalation", Kind: ReviewEffectComment, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1, CommentID: "IC_2"},
		{Key: "label", Kind: ReviewEffectLabel, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1, Target: "automation-stopped"},
	}
	binding := ReviewResumeHandoff{EscalationCommentID: "IC_2", LabelEventID: "LE_1"}
	rec.ResumeHandoff = &binding
	invalid := func(rec ReviewRecord) {
		t.Helper()
		if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("Save = %v, want invalid record", err)
		}
	}
	invalid(rec)
	rec.ResumeHandoff = nil
	rec = mustSave(t, recs, rec)
	rec.ResumeHandoff = &binding
	toPush := func(rec ReviewRecord) ReviewRecord {
		rec.Phase, rec.FixSHA = ReviewPhasePush, testSHA2
		rec.Effects = append(rec.Effects, ReviewEffect{Key: "push:" + testSHA1 + ":" + testSHA2, Kind: ReviewEffectPush, State: ReviewEffectPending,
			Round: 1, HeadSHA: testSHA1, Target: testSHA2})
		return rec
	}
	invalid(toPush(rec))
	rec = mustSave(t, recs, rec)
	binding.LabelEventID = "LE_other"
	if got := rec.ResumeHandoff.LabelEventID; got != "LE_1" {
		t.Errorf("saved binding aliases its input: %q", got)
	}
	for _, change := range []func(*ReviewRecord){
		func(r *ReviewRecord) { r.ResumeHandoff.LabelEventID = "LE_other" },
		func(r *ReviewRecord) { r.ResumeHandoff.EscalationCommentID = "IC_other" },
		func(r *ReviewRecord) { r.ResumeHandoff = nil },
		func(r *ReviewRecord) { r.Verdict.Summary = "different verdict" },
		func(r *ReviewRecord) { r.MaxRounds-- },
		func(r *ReviewRecord) {
			r.Round++
			for i := range r.Effects {
				r.Effects[i].Round = r.Round
			}
		},
	} {
		changed := cloneReviewRecord(rec)
		change(&changed)
		invalid(changed)
	}
	push := toPush(rec)
	push.Effects[3].State = ReviewEffectConfirmed
	invalid(push)
	push.Effects[3].State = ReviewEffectPending
	push = mustSave(t, recs, push)
	got, err := recs.Load(push.PR)
	if err != nil || !reflect.DeepEqual(got, push) {
		t.Fatalf("Load = %+v, %v, want %+v", got, err, push)
	}

	start := cloneReviewRecord(push)
	start.HeadSHA, start.Round, start.Phase = testSHA2, 2, ReviewPhaseReview
	start.Verdict, start.FixSHA, start.Effects, start.Escalation = nil, "", nil, nil
	start.ResumeHandoff.LandedFix = &ReviewResumeLandedFix{
		ReviewedSHA: testSHA1, FixSHA: testSHA2, ReviewCommentID: "IC_1",
		ReviewBodySHA256: strings.Repeat("c", 64), EscalationReason: push.Escalation.Reason,
	}
	for _, change := range []func(*ReviewRecord){
		func(r *ReviewRecord) { r.Round++ },
		func(r *ReviewRecord) { r.MaxRounds-- },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.ReviewedSHA = strings.Repeat("d", 40) },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.ReviewCommentID = "IC_other" },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.EscalationReason = "other" },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.ReviewBodySHA256 = testSHA1 },
		func(r *ReviewRecord) { r.Coverage = ReviewCoverageLapsed },
		func(r *ReviewRecord) { r.Phase, r.Verdict = ReviewPhaseVerdict, approval() },
	} {
		changed := cloneReviewRecord(start)
		change(&changed)
		invalid(changed)
	}
	saved := mustSave(t, recs, start)
	start.ResumeHandoff.LandedFix.ReviewCommentID = "IC_changed"
	if got := saved.ResumeHandoff.LandedFix.ReviewCommentID; got != "IC_1" {
		t.Errorf("saved binding aliases its landed fix input: %q", got)
	}
	for _, change := range []func(*ReviewRecord){
		func(r *ReviewRecord) { r.ResumeHandoff = nil },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix = nil },
		func(r *ReviewRecord) { r.ResumeHandoff.LandedFix.ReviewBodySHA256 = strings.Repeat("d", 64) },
		func(r *ReviewRecord) { r.ResumeHandoff.LabelEventID = "LE_other" },
		func(r *ReviewRecord) { r.Round++ },
		func(r *ReviewRecord) {
			r.HeadSHA = strings.Repeat("d", 40)
			r.ResumeHandoff.LandedFix.FixSHA = r.HeadSHA
		},
		func(r *ReviewRecord) {
			r.Effects = []ReviewEffect{{Key: "next", Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: 2, HeadSHA: r.HeadSHA}}
		},
	} {
		changed := cloneReviewRecord(saved)
		change(&changed)
		invalid(changed)
	}
	saved.Phase, saved.Verdict = ReviewPhaseVerdict, approval()
	saved = mustSave(t, recs, saved)
	got, err = recs.Load(saved.PR)
	if err != nil || !reflect.DeepEqual(got, saved) {
		t.Fatalf("Load verdict = %+v, %v, want %+v", got, err, saved)
	}
	changed := cloneReviewRecord(saved)
	changed.Verdict.Summary = "different verdict"
	invalid(changed)
	changed = cloneReviewRecord(saved)
	changed.ResumeHandoff.LandedFix.FixSHA = testSHA1
	data, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordFile(lock, got.PR), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := recs.Load(got.PR); !errors.Is(err, ErrReviewRecordCorrupt) {
		t.Fatalf("Load after corruption = %v", err)
	}
	if _, err := recs.Save(got); !errors.Is(err, ErrReviewRecordCorrupt) {
		t.Fatalf("Save over corrupt record = %v", err)
	}
}

func recordFile(l *RepoLock, pr int) string {
	return filepath.Join(filepath.Dir(l.Path()), ReviewRecordsDirName, fmt.Sprintf("pr-%d.json", pr))
}

func TestReviewRecordsMissingIsNotCorrupt(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	_, err := recs.Load(7)
	if !errors.Is(err, ErrReviewRecordMissing) {
		t.Fatalf("Load = %v, want ErrReviewRecordMissing", err)
	}
	for _, other := range []error{ErrReviewRecordCorrupt, ErrReviewRecordVersion, ErrReviewRecordIdentity, ErrReviewRecordUnsafe, ErrReviewRecordTooLarge} {
		if errors.Is(err, other) {
			t.Errorf("missing record also matches %v", other)
		}
	}
	ids, err := recs.List()
	if err != nil || len(ids) != 0 {
		t.Fatalf("List = %v, %v; want none", ids, err)
	}
}

func TestReviewRecordsRoundTripAndLayout(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "O", "R")
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
	recs.now = func() time.Time { return fixed }

	rec := baseRecord(7)
	rec.Phase = ReviewPhaseVerdict
	rec.Verdict = requestChanges()
	rec.Effects = []ReviewEffect{{
		Key: "o/r#7@" + testSHA1 + "/1/comment", Kind: ReviewEffectComment, State: ReviewEffectPending,
		Round: 1, HeadSHA: testSHA1,
	}}
	saved := mustSave(t, recs, rec)
	if saved.SchemaVersion != ReviewRecordSchemaVersion || saved.Revision != 1 {
		t.Fatalf("saved version/revision = %d/%d", saved.SchemaVersion, saved.Revision)
	}
	if !saved.UpdatedAt.Equal(fixed) || saved.UpdatedAt.Location() != time.UTC {
		t.Errorf("UpdatedAt = %v, want %v in UTC", saved.UpdatedAt, fixed)
	}
	got, err := recs.Load(7)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, saved) {
		t.Errorf("Load = %+v\nwant %+v", got, saved)
	}

	// The record lives next to the lock, apart from telemetry, with private
	// permissions where the platform supports them.
	path := recordFile(l, 7)
	if want := filepath.Join(root, AppDirName, "o", "r", ReviewRecordsDirName, "pr-7.json"); path != want {
		t.Fatalf("record path = %q, want %q", path, want)
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{path: FilePerm, filepath.Dir(path): DirPerm} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != want {
				t.Errorf("%s mode = %v, want %v", p, fi.Mode().Perm(), want)
			}
		}
	}

	// A later save advances the revision from the revision it was based on.
	got.Phase = ReviewPhaseFix
	got.Effects[0].State = ReviewEffectConfirmed
	got.Effects[0].CommentID = "IC_kwDOabc123"
	next := mustSave(t, recs, got)
	if next.Revision != 2 {
		t.Errorf("revision = %d, want 2", next.Revision)
	}
}

// TestReviewRecordJSONFields pins the stored field names. Nothing that could
// hold raw agent output, a prompt or a credential may appear in a record.
func TestReviewRecordJSONFields(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	rec := baseRecord(7)
	rec.Phase = ReviewPhasePush
	rec.FixSHA = testSHA2
	rec.Verdict = requestChanges()
	rec.Effects = []ReviewEffect{{
		Key: "k1", Kind: ReviewEffectComment, State: ReviewEffectConfirmed,
		Round: 1, HeadSHA: testSHA1, CommentID: "IC_1",
	}, {
		Key: "k2", Kind: ReviewEffectPush, State: ReviewEffectPending,
		Round: 1, HeadSHA: testSHA1, Target: testSHA2,
	}}
	mustSave(t, recs, rec)
	data, err := os.ReadFile(recordFile(recs.lock, 7))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	keys := func(m map[string]json.RawMessage) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	wantTop := []string{
		"branch", "effects", "fix_sha", "head_sha", "issue", "max_rounds", "phase", "pr",
		"repository", "revision", "round", "schema_version", "updated_at", "verdict",
	}
	if got := keys(top); !reflect.DeepEqual(got, wantTop) {
		t.Errorf("record fields = %v\nwant %v", got, wantTop)
	}
	var verdict map[string]json.RawMessage
	if err := json.Unmarshal(top["verdict"], &verdict); err != nil {
		t.Fatal(err)
	}
	if got, want := keys(verdict), []string{"findings", "model", "provider", "summary", "verdict"}; !reflect.DeepEqual(got, want) {
		t.Errorf("verdict fields = %v, want %v", got, want)
	}
	var findings []map[string]json.RawMessage
	if err := json.Unmarshal(verdict["findings"], &findings); err != nil {
		t.Fatal(err)
	}
	var fkeys []string
	for k := range findings[0] {
		fkeys = append(fkeys, k)
	}
	sort.Strings(fkeys)
	if want := []string{"comment", "file", "line", "severity"}; !reflect.DeepEqual(fkeys, want) {
		t.Errorf("finding fields = %v, want %v", fkeys, want)
	}
	var effects []map[string]json.RawMessage
	if err := json.Unmarshal(top["effects"], &effects); err != nil {
		t.Fatal(err)
	}
	var ekeys []string
	for k := range effects[0] {
		ekeys = append(ekeys, k)
	}
	sort.Strings(ekeys)
	if want := []string{"comment_id", "head_sha", "key", "kind", "round", "state"}; !reflect.DeepEqual(ekeys, want) {
		t.Errorf("effect fields = %v, want %v", ekeys, want)
	}
}

// TestReviewRecordCrashBeforeComment follows the design row "valid verdict
// stored, comment missing": the verdict and the structured findings survive an
// owner restart together with the identity of the unconfirmed comment.
func TestReviewRecordCrashBeforeComment(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "o", "r")
	r := mustSave(t, recs, baseRecord(7))

	key := "o/r#7@" + testSHA1 + "/1/comment"
	r.Phase = ReviewPhaseVerdict
	r.Verdict = requestChanges()
	r.Effects = []ReviewEffect{{Key: key, Kind: ReviewEffectComment, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1}}
	want := mustSave(t, recs, r)

	// The process dies here; the next owner finds the incomplete record.
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	_, recs2 := openRecords(t, root, "o", "r")
	got, err := recs2.Load(7)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after restart = %+v\nwant %+v", got, want)
	}
	if got.Phase != ReviewPhaseVerdict || got.Verdict == nil || len(got.Verdict.Findings) != 2 {
		t.Fatalf("verdict and findings lost: %+v", got)
	}
	if e := got.Effects[0]; e.Key != key || e.State != ReviewEffectPending {
		t.Fatalf("pending effect = %+v", e)
	}

	// Confirmation is a separate write.
	got.Effects[0].State = ReviewEffectConfirmed
	got.Effects[0].CommentID = "IC_9"
	got.Phase = ReviewPhaseFix
	mustSave(t, recs2, got)
}

func TestReviewRecordPhaseShapes(t *testing.T) {
	pending := func(kind ReviewEffectKind) []ReviewEffect {
		return []ReviewEffect{{Key: "k", Kind: kind, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1}}
	}
	cases := []struct {
		name   string
		mut    func(*ReviewRecord)
		wantOK bool
	}{
		{"review without verdict", func(*ReviewRecord) {}, true},
		{"review with verdict", func(r *ReviewRecord) { r.Verdict = approval() }, false},
		{"verdict stored", func(r *ReviewRecord) { r.Phase = ReviewPhaseVerdict; r.Verdict = requestChanges() }, true},
		{"verdict phase without verdict", func(r *ReviewRecord) { r.Phase = ReviewPhaseVerdict }, false},
		{"fix after request changes", func(r *ReviewRecord) { r.Phase = ReviewPhaseFix; r.Verdict = requestChanges() }, true},
		{"fix after approval", func(r *ReviewRecord) { r.Phase = ReviewPhaseFix; r.Verdict = approval() }, false},
		{"push with commit", func(r *ReviewRecord) {
			r.Phase = ReviewPhasePush
			r.Verdict = requestChanges()
			r.FixSHA = testSHA2
		}, true},
		{"push without commit", func(r *ReviewRecord) { r.Phase = ReviewPhasePush; r.Verdict = requestChanges() }, false},
		{"push commit equals head", func(r *ReviewRecord) {
			r.Phase = ReviewPhasePush
			r.Verdict = requestChanges()
			r.FixSHA = testSHA1
		}, false},
		{"fix commit outside push", func(r *ReviewRecord) {
			r.Phase = ReviewPhaseFix
			r.Verdict = requestChanges()
			r.FixSHA = testSHA2
		}, false},
		{"approved", func(r *ReviewRecord) {
			r.Phase = ReviewPhaseApproved
			r.Verdict = approval()
			r.Effects = pending(ReviewEffectReady)
		}, true},
		{"approved with request changes", func(r *ReviewRecord) { r.Phase = ReviewPhaseApproved; r.Verdict = requestChanges() }, false},
		{"unknown phase", func(r *ReviewRecord) { r.Phase = "reviewing" }, false},
		{"empty phase", func(r *ReviewRecord) { r.Phase = "" }, false},
		{"wrong repository", func(r *ReviewRecord) { r.Repository = "o/other" }, false},
		{"empty repository", func(r *ReviewRecord) { r.Repository = "" }, false},
		{"zero issue", func(r *ReviewRecord) { r.Issue = 0 }, false},
		{"empty branch", func(r *ReviewRecord) { r.Branch = "" }, false},
		{"control char in branch", func(r *ReviewRecord) { r.Branch = "a\nb" }, false},
		{"short head", func(r *ReviewRecord) { r.HeadSHA = "abc123" }, false},
		{"uppercase head", func(r *ReviewRecord) { r.HeadSHA = strings.ToUpper(testSHA1) }, false},
		{"sha256 head", func(r *ReviewRecord) { r.HeadSHA = strings.Repeat("c", 64) }, true},
		{"round zero", func(r *ReviewRecord) { r.Round = 0 }, false},
		{"round above max", func(r *ReviewRecord) { r.Round = 4 }, false},
		{"round equals max", func(r *ReviewRecord) { r.Round = 3 }, true},
		{"max above bound", func(r *ReviewRecord) { r.MaxRounds = MaxReviewRounds + 1 }, false},
		{"revision supplied for new record", func(r *ReviewRecord) { r.Revision = 4 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, recs := openRecords(t, t.TempDir(), "o", "r")
			rec := baseRecord(7)
			tc.mut(&rec)
			_, err := recs.Save(rec)
			switch {
			case tc.wantOK && err != nil:
				t.Fatalf("Save: %v", err)
			case !tc.wantOK && !errors.Is(err, ErrReviewRecordInvalid) && !errors.Is(err, ErrReviewRecordStale):
				t.Fatalf("Save = %v, want rejection", err)
			}
			if !tc.wantOK {
				if _, lerr := recs.Load(7); !errors.Is(lerr, ErrReviewRecordMissing) {
					t.Errorf("rejected record was stored: %v", lerr)
				}
			}
		})
	}
}

func TestReviewRecordBoundsAndText(t *testing.T) {
	long := func(n int) string { return strings.Repeat("x", n) }
	verdictWith := func(f ReviewFinding) *ReviewVerdict {
		return &ReviewVerdict{Verdict: ReviewVerdictRequestChanges, Findings: []ReviewFinding{f}}
	}
	ok := ReviewFinding{File: "a.go", Line: 1, Severity: "low", Comment: "c"}
	cases := []struct {
		name   string
		mut    func(*ReviewRecord)
		wantOK bool
	}{
		{"approval with unknown severity", func(r *ReviewRecord) {
			r.Verdict = &ReviewVerdict{Verdict: ReviewVerdictApprove, Findings: []ReviewFinding{ok}}
		}, false},
		{"finding comment at bound", func(r *ReviewRecord) {
			f := ok
			f.Comment = long(MaxReviewFindingBytes)
			r.Verdict = verdictWith(f)
		}, true},
		{"finding comment over bound", func(r *ReviewRecord) {
			f := ok
			f.Comment = long(MaxReviewFindingBytes + 1)
			r.Verdict = verdictWith(f)
		}, false},
		{"finding file over bound", func(r *ReviewRecord) {
			f := ok
			f.File = long(MaxReviewFileBytes + 1)
			r.Verdict = verdictWith(f)
		}, false},
		{"finding negative line", func(r *ReviewRecord) {
			f := ok
			f.Line = -1
			r.Verdict = verdictWith(f)
		}, false},
		{"finding invalid utf8", func(r *ReviewRecord) {
			f := ok
			f.Comment = "bad \xff byte"
			r.Verdict = verdictWith(f)
		}, false},
		{"summary over bound", func(r *ReviewRecord) {
			r.Verdict = &ReviewVerdict{Verdict: ReviewVerdictApprove, Summary: long(MaxReviewSummaryBytes + 1)}
		}, false},
		{"unknown verdict", func(r *ReviewRecord) { r.Verdict = &ReviewVerdict{Verdict: "comment"} }, false},
		{"too many findings", func(r *ReviewRecord) {
			v := &ReviewVerdict{Verdict: ReviewVerdictRequestChanges}
			for i := 0; i <= MaxReviewFindings; i++ {
				v.Findings = append(v.Findings, ok)
			}
			r.Verdict = v
		}, false},
		{"findings at bound", func(r *ReviewRecord) {
			v := &ReviewVerdict{Verdict: ReviewVerdictRequestChanges}
			for i := 0; i < MaxReviewFindings; i++ {
				v.Findings = append(v.Findings, ok)
			}
			r.Verdict = v
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, recs := openRecords(t, t.TempDir(), "o", "r")
			rec := baseRecord(7)
			rec.Phase = ReviewPhaseVerdict
			tc.mut(&rec)
			_, err := recs.Save(rec)
			if tc.wantOK != (err == nil) {
				t.Fatalf("Save = %v, want ok=%v", err, tc.wantOK)
			}
		})
	}

	t.Run("file size bound", func(t *testing.T) {
		_, recs := openRecords(t, t.TempDir(), "o", "r")
		rec := baseRecord(7)
		rec.Phase = ReviewPhaseVerdict
		v := &ReviewVerdict{Verdict: ReviewVerdictRequestChanges}
		// Control characters expand to six bytes each when encoded.
		for i := 0; i < MaxReviewFindings; i++ {
			v.Findings = append(v.Findings, ReviewFinding{File: "a.go", Severity: "low", Comment: strings.Repeat("\x01", MaxReviewFindingBytes)})
		}
		rec.Verdict = v
		_, err := recs.Save(rec)
		if !errors.Is(err, ErrReviewRecordTooLarge) {
			t.Fatalf("Save = %v, want ErrReviewRecordTooLarge", err)
		}
		if _, lerr := recs.Load(7); !errors.Is(lerr, ErrReviewRecordMissing) {
			t.Errorf("oversized record was stored: %v", lerr)
		}
	})
}

func TestReviewRecordEffects(t *testing.T) {
	eff := func(key string, kind ReviewEffectKind, state ReviewEffectState) ReviewEffect {
		return ReviewEffect{Key: key, Kind: kind, State: state, Round: 1, HeadSHA: testSHA1}
	}
	confirmedComment := eff("c", ReviewEffectComment, ReviewEffectConfirmed)
	confirmedComment.CommentID = "IC_1"
	cases := []struct {
		name    string
		effects func() []ReviewEffect
		wantOK  bool
	}{
		{"one pending", func() []ReviewEffect { return []ReviewEffect{eff("a", ReviewEffectPush, ReviewEffectPending)} }, true},
		{"confirmed comment with id", func() []ReviewEffect { return []ReviewEffect{confirmedComment} }, true},
		{"confirmed comment without id", func() []ReviewEffect {
			return []ReviewEffect{eff("a", ReviewEffectComment, ReviewEffectConfirmed)}
		}, false},
		{"pending comment with id", func() []ReviewEffect {
			e := eff("a", ReviewEffectComment, ReviewEffectPending)
			e.CommentID = "IC_1"
			return []ReviewEffect{e}
		}, false},
		{"two pending", func() []ReviewEffect {
			return []ReviewEffect{eff("a", ReviewEffectPush, ReviewEffectPending), eff("b", ReviewEffectLabel, ReviewEffectPending)}
		}, false},
		{"duplicate key", func() []ReviewEffect {
			return []ReviewEffect{eff("a", ReviewEffectPush, ReviewEffectConfirmed), eff("a", ReviewEffectReady, ReviewEffectPending)}
		}, false},
		{"empty key", func() []ReviewEffect { return []ReviewEffect{eff("", ReviewEffectPush, ReviewEffectPending)} }, false},
		{"key with space", func() []ReviewEffect { return []ReviewEffect{eff("a b", ReviewEffectPush, ReviewEffectPending)} }, false},
		{"key over bound", func() []ReviewEffect {
			return []ReviewEffect{eff(strings.Repeat("k", MaxReviewKeyBytes+1), ReviewEffectPush, ReviewEffectPending)}
		}, false},
		{"unknown kind", func() []ReviewEffect { return []ReviewEffect{eff("a", "merge", ReviewEffectPending)} }, false},
		{"unknown state", func() []ReviewEffect { return []ReviewEffect{eff("a", ReviewEffectPush, "done")} }, false},
		{"effect round zero", func() []ReviewEffect {
			e := eff("a", ReviewEffectPush, ReviewEffectPending)
			e.Round = 0
			return []ReviewEffect{e}
		}, false},
		{"effect of a later round", func() []ReviewEffect {
			e := eff("a", ReviewEffectPush, ReviewEffectPending)
			e.Round = 2
			return []ReviewEffect{e}
		}, false},
		{"effect of an earlier round", func() []ReviewEffect {
			e := eff("a", ReviewEffectPush, ReviewEffectConfirmed)
			e.Round = 1
			return []ReviewEffect{e, {Key: "b", Kind: ReviewEffectLabel, State: ReviewEffectPending, Round: 0, HeadSHA: testSHA1}}
		}, false},
		{"effect bad head", func() []ReviewEffect {
			e := eff("a", ReviewEffectPush, ReviewEffectPending)
			e.HeadSHA = "nope"
			return []ReviewEffect{e}
		}, false},
		{"effects at bound", func() []ReviewEffect {
			var out []ReviewEffect
			for i := 0; i < MaxReviewEffects; i++ {
				out = append(out, eff(fmt.Sprintf("k%d", i), ReviewEffectPush, ReviewEffectConfirmed))
			}
			return out
		}, true},
		{"effects over bound", func() []ReviewEffect {
			var out []ReviewEffect
			for i := 0; i <= MaxReviewEffects; i++ {
				out = append(out, eff(fmt.Sprintf("k%d", i), ReviewEffectPush, ReviewEffectConfirmed))
			}
			return out
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, recs := openRecords(t, t.TempDir(), "o", "r")
			rec := baseRecord(7)
			rec.Effects = tc.effects()
			_, err := recs.Save(rec)
			if tc.wantOK != (err == nil) {
				t.Fatalf("Save = %v, want ok=%v", err, tc.wantOK)
			}
		})
	}
}

func TestReviewRecordRevisionAndMonotonicity(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	first := mustSave(t, recs, baseRecord(7))

	t.Run("stale revision", func(t *testing.T) {
		stale := first
		stale.Revision = 0
		if _, err := recs.Save(stale); !errors.Is(err, ErrReviewRecordStale) {
			t.Fatalf("Save(stale) = %v, want ErrReviewRecordStale", err)
		}
		ahead := first
		ahead.Revision = 9
		if _, err := recs.Save(ahead); !errors.Is(err, ErrReviewRecordStale) {
			t.Fatalf("Save(ahead) = %v, want ErrReviewRecordStale", err)
		}
	})

	t.Run("immutable identity and budget", func(t *testing.T) {
		for name, mut := range map[string]func(*ReviewRecord){
			"issue":      func(r *ReviewRecord) { r.Issue = 6 },
			"branch":     func(r *ReviewRecord) { r.Branch = "other" },
			"max raised": func(r *ReviewRecord) { r.MaxRounds = 4 },
		} {
			next := first
			mut(&next)
			if _, err := recs.Save(next); !errors.Is(err, ErrReviewRecordInvalid) {
				t.Errorf("%s: Save = %v, want ErrReviewRecordInvalid", name, err)
			}
		}
	})

	t.Run("budget may shrink and rounds advance but never regress", func(t *testing.T) {
		next := first
		next.Round = 2
		next.HeadSHA = testSHA2
		next.MaxRounds = 2
		second := mustSave(t, recs, next)
		back := second
		back.Round = 1
		if _, err := recs.Save(back); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("Save(round back) = %v, want ErrReviewRecordInvalid", err)
		}
	})

	t.Run("pr is part of the record", func(t *testing.T) {
		other := first
		other.PR = 8
		if _, err := recs.Save(other); !errors.Is(err, ErrReviewRecordStale) {
			// Revision 1 for a PR that has no record is a stale write.
			t.Fatalf("Save(other pr) = %v, want ErrReviewRecordStale", err)
		}
	})
}

func TestReviewRecordCorruptionFailsClosed(t *testing.T) {
	good := func() []byte {
		_, recs := openRecords(t, t.TempDir(), "o", "r")
		rec := baseRecord(7)
		mustSave(t, recs, rec)
		data, err := os.ReadFile(recordFile(recs.lock, 7))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}()
	replace := func(old, repl string) []byte {
		if !bytes.Contains(good, []byte(old)) {
			t.Fatalf("fixture lacks %q:\n%s", old, good)
		}
		return bytes.Replace(good, []byte(old), []byte(repl), 1)
	}
	cases := []struct {
		name string
		data []byte
		want error
	}{
		{"empty", nil, ErrReviewRecordCorrupt},
		{"whitespace", []byte("  \n"), ErrReviewRecordCorrupt},
		{"truncated", good[:len(good)/2], ErrReviewRecordCorrupt},
		{"not json", []byte("phase: review\n"), ErrReviewRecordCorrupt},
		{"json null", []byte("null"), ErrReviewRecordCorrupt},
		{"json array", []byte("[]"), ErrReviewRecordCorrupt},
		{"trailing data", append(append([]byte{}, good...), []byte("{}")...), ErrReviewRecordCorrupt},
		{"unknown field", replace(`"phase"`, `"prompt": "do it", "phase"`), ErrReviewRecordCorrupt},
		{"wrong type", replace(`"round": 1`, `"round": "1"`), ErrReviewRecordCorrupt},
		{"missing version", replace(`"schema_version": 1`, `"x": 1`), ErrReviewRecordCorrupt},
		{"invalid phase", replace(`"review"`, `"unknown"`), ErrReviewRecordCorrupt},
		{"invalid sha", replace(testSHA1, "zzzz"), ErrReviewRecordCorrupt},
		{"zero revision", replace(`"revision": 1`, `"revision": 0`), ErrReviewRecordCorrupt},
		{"missing revision", replace("\"revision\": 1,\n  ", ""), ErrReviewRecordCorrupt},
		{"negative revision", replace(`"revision": 1`, `"revision": -1`), ErrReviewRecordCorrupt},
		{"newer version", replace(`"schema_version": 1`, `"schema_version": 2`), ErrReviewRecordVersion},
		{"newer version with new fields", []byte(`{"schema_version": 99, "future": {"a": 1}}`), ErrReviewRecordVersion},
		{"missing repository", replace("\"repository\": \"o/r\",\n  ", ""), ErrReviewRecordCorrupt},
		{"empty repository", replace(`"o/r"`, `""`), ErrReviewRecordCorrupt},
		{"malformed repository", replace(`"o/r"`, `"nonsense"`), ErrReviewRecordCorrupt},
		{"missing pr", replace("\"pr\": 7,\n  ", ""), ErrReviewRecordCorrupt},
		{"zero pr", replace(`"pr": 7`, `"pr": 0`), ErrReviewRecordCorrupt},
		{"negative pr", replace(`"pr": 7`, `"pr": -3`), ErrReviewRecordCorrupt},
		{"pr beyond range", replace(`"pr": 7`, `"pr": 99999999999`), ErrReviewRecordCorrupt},
		{"other repository", replace(`"o/r"`, `"o/other"`), ErrReviewRecordIdentity},
		{"other pr", replace(`"pr": 7`, `"pr": 8`), ErrReviewRecordIdentity},
		{"oversized", bytes.Repeat([]byte(" "), MaxReviewRecordBytes+1), ErrReviewRecordTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, recs := openRecords(t, t.TempDir(), "o", "r")
			if err := os.WriteFile(recordFile(l, 7), tc.data, FilePerm); err != nil {
				t.Fatal(err)
			}
			_, err := recs.Load(7)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Load = %v, want %v", err, tc.want)
			}
			if errors.Is(err, ErrReviewRecordMissing) {
				t.Fatalf("damaged record reported as missing")
			}

			// A save never replaces what it cannot read, whatever revision it
			// carries, and never rewrites the file.
			rec := baseRecord(7)
			if _, serr := recs.Save(rec); serr == nil {
				t.Fatal("Save replaced an unreadable record")
			}
			rec.Revision = 1
			if _, serr := recs.Save(rec); serr == nil {
				t.Fatal("Save replaced an unreadable record with a revision")
			}
			after, rerr := os.ReadFile(recordFile(l, 7))
			if rerr != nil || !bytes.Equal(after, tc.data) {
				t.Errorf("damaged record changed: %v", rerr)
			}
			ids, lerr := recs.List()
			if lerr != nil || !reflect.DeepEqual(ids, []int{7}) {
				t.Errorf("List = %v, %v; want [7] so a damaged record stays visible", ids, lerr)
			}
		})
	}
}

func TestReviewRecordRejectsUnsafeFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	t.Run("symlink to a valid record", func(t *testing.T) {
		l, recs := openRecords(t, t.TempDir(), "o", "r")
		mustSave(t, recs, baseRecord(8))
		if err := os.Symlink(recordFile(l, 8), recordFile(l, 7)); err != nil {
			t.Fatal(err)
		}
		if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordUnsafe) {
			t.Fatalf("Load = %v, want ErrReviewRecordUnsafe", err)
		}
		if _, err := recs.Save(baseRecord(7)); !errors.Is(err, ErrReviewRecordUnsafe) {
			t.Fatalf("Save = %v, want ErrReviewRecordUnsafe", err)
		}
		if err := recs.Retire(7, ReviewOutcomeMerged); !errors.Is(err, ErrReviewRecordUnsafe) {
			t.Fatalf("Retire = %v, want ErrReviewRecordUnsafe", err)
		}
		if _, err := os.Lstat(recordFile(l, 7)); err != nil {
			t.Errorf("link was removed: %v", err)
		}
		if _, err := recs.Load(8); err != nil {
			t.Errorf("target damaged: %v", err)
		}
	})
	t.Run("dangling symlink", func(t *testing.T) {
		l, recs := openRecords(t, t.TempDir(), "o", "r")
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.Symlink(outside, recordFile(l, 7)); err != nil {
			t.Fatal(err)
		}
		if _, err := recs.Save(baseRecord(7)); !errors.Is(err, ErrReviewRecordUnsafe) {
			t.Fatalf("Save = %v, want ErrReviewRecordUnsafe", err)
		}
		if _, err := os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("Save wrote through the link: %v", err)
		}
	})
	t.Run("directory in place of a record", func(t *testing.T) {
		l, recs := openRecords(t, t.TempDir(), "o", "r")
		if err := os.Mkdir(recordFile(l, 7), DirPerm); err != nil {
			t.Fatal(err)
		}
		if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordUnsafe) {
			t.Fatalf("Load = %v, want ErrReviewRecordUnsafe", err)
		}
		if _, err := recs.Save(baseRecord(7)); !errors.Is(err, ErrReviewRecordUnsafe) {
			t.Fatalf("Save = %v, want ErrReviewRecordUnsafe", err)
		}
	})
	t.Run("records directory is a symlink", func(t *testing.T) {
		root := t.TempDir()
		l := mustAcquire(t, root, "o", "r")
		target := t.TempDir()
		if err := os.Symlink(target, filepath.Join(filepath.Dir(l.Path()), ReviewRecordsDirName)); err != nil {
			t.Fatal(err)
		}
		if _, err := l.ReviewRecords(); !errors.Is(err, ErrReviewRecordUnsafe) {
			t.Fatalf("ReviewRecords = %v, want ErrReviewRecordUnsafe", err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Errorf("symlink target was modified: %v", entries)
		}
	})
	t.Run("records directory is a file", func(t *testing.T) {
		l := mustAcquire(t, t.TempDir(), "o", "r")
		if err := os.WriteFile(filepath.Join(filepath.Dir(l.Path()), ReviewRecordsDirName), nil, FilePerm); err != nil {
			t.Fatal(err)
		}
		if _, err := l.ReviewRecords(); !errors.Is(err, ErrReviewRecordUnsafe) {
			t.Fatalf("ReviewRecords = %v, want ErrReviewRecordUnsafe", err)
		}
	})
}

func TestReviewRecordInterruptedWrites(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "o", "r")
	first := mustSave(t, recs, baseRecord(7))

	// A writer that dies after leaving a partial temporary file.
	recs.write = func(path string, data []byte) error {
		tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp-crash")
		if err := os.WriteFile(tmp, data[:len(data)/2], FilePerm); err != nil {
			return err
		}
		return errors.New("simulated crash before rename")
	}
	next := first
	next.Phase = ReviewPhaseVerdict
	next.Verdict = approval()
	if _, err := recs.Save(next); err == nil {
		t.Fatal("Save succeeded despite the interrupted write")
	}

	got, err := recs.Load(7)
	if err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("previous record damaged: %+v, %v", got, err)
	}
	ids, err := recs.List()
	if err != nil || !reflect.DeepEqual(ids, []int{7}) {
		t.Fatalf("List = %v, %v; want only the record, never the temporary file", ids, err)
	}

	// The next owner sweeps what the dead one left behind.
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	l2, recs2 := openRecords(t, root, "o", "r")
	entries, err := os.ReadDir(filepath.Dir(recordFile(l2, 7)))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "pr-7.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("directory after restart = %v, want only pr-7.json", names)
	}
	if got, err := recs2.Load(7); err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("record after restart = %+v, %v", got, err)
	}
	// A save after the interruption starts from the stored revision.
	mustSave(t, recs2, first)
}

func TestReviewRecordTornFirstWriteIsAbsent(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "o", "r")
	recs.write = func(path string, data []byte) error {
		tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp-crash")
		_ = os.WriteFile(tmp, data[:3], FilePerm)
		return errors.New("simulated crash")
	}
	if _, err := recs.Save(baseRecord(7)); err == nil {
		t.Fatal("Save succeeded")
	}
	if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordMissing) {
		t.Fatalf("Load = %v, want missing: a rename never happened", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	_, recs2 := openRecords(t, root, "o", "r")
	if _, err := recs2.Load(7); !errors.Is(err, ErrReviewRecordMissing) {
		t.Fatalf("Load after restart = %v, want missing", err)
	}
}

func TestReviewRecordRetire(t *testing.T) {
	t.Run("terminal outcomes remove the record", func(t *testing.T) {
		for _, outcome := range []ReviewOutcome{ReviewOutcomeReady, ReviewOutcomeMerged, ReviewOutcomeClosed} {
			l, recs := openRecords(t, t.TempDir(), "o", "r")
			mustSave(t, recs, baseRecord(7))
			mustSave(t, recs, baseRecord(8))
			if err := recs.Retire(7, outcome); err != nil {
				t.Fatalf("Retire(%s): %v", outcome, err)
			}
			if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordMissing) {
				t.Errorf("Load after retire(%s) = %v", outcome, err)
			}
			if _, err := recs.Load(8); err != nil {
				t.Errorf("retire(%s) touched another PR: %v", outcome, err)
			}
			if _, err := os.Stat(recordFile(l, 7)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("record file remains: %v", err)
			}
			// A repeated retirement after a crash is not an error.
			if err := recs.Retire(7, outcome); err != nil {
				t.Errorf("second Retire: %v", err)
			}
		}
	})
	t.Run("anything else is refused", func(t *testing.T) {
		l, recs := openRecords(t, t.TempDir(), "o", "r")
		mustSave(t, recs, baseRecord(7))
		for _, outcome := range []ReviewOutcome{"", "approved", "paused", "failed", "escalated", "READY"} {
			if err := recs.Retire(7, outcome); !errors.Is(err, ErrReviewRecordInvalid) {
				t.Errorf("Retire(%q) = %v, want ErrReviewRecordInvalid", outcome, err)
			}
		}
		if err := recs.Retire(0, ReviewOutcomeReady); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Errorf("Retire(pr 0) = %v, want ErrReviewRecordInvalid", err)
		}
		if _, err := os.Stat(recordFile(l, 7)); err != nil {
			t.Errorf("record removed by a refused retirement: %v", err)
		}
	})
	t.Run("records of every phase survive restarts until retired", func(t *testing.T) {
		root := t.TempDir()
		l, recs := openRecords(t, root, "o", "r")
		phases := map[int]ReviewPhase{1: ReviewPhaseReview, 2: ReviewPhaseVerdict, 3: ReviewPhaseFix, 4: ReviewPhasePush, 5: ReviewPhaseApproved}
		for pr, phase := range phases {
			rec := baseRecord(pr)
			rec.Phase = phase
			switch phase {
			case ReviewPhaseVerdict, ReviewPhaseFix:
				rec.Verdict = requestChanges()
			case ReviewPhasePush:
				rec.Verdict = requestChanges()
				rec.FixSHA = testSHA2
			case ReviewPhaseApproved:
				rec.Verdict = approval()
			}
			mustSave(t, recs, rec)
		}
		for i := 0; i < 3; i++ {
			if err := l.Release(); err != nil {
				t.Fatal(err)
			}
			l, recs = openRecords(t, root, "o", "r")
			ids, err := recs.List()
			if err != nil || !reflect.DeepEqual(ids, []int{1, 2, 3, 4, 5}) {
				t.Fatalf("restart %d: List = %v, %v", i, ids, err)
			}
		}
		if err := recs.Retire(5, ReviewOutcomeReady); err != nil {
			t.Fatal(err)
		}
		ids, _ := recs.List()
		if !reflect.DeepEqual(ids, []int{1, 2, 3, 4}) {
			t.Errorf("List after retire = %v", ids)
		}
	})
	t.Run("a damaged record is retired by a confirmed outcome", func(t *testing.T) {
		l, recs := openRecords(t, t.TempDir(), "o", "r")
		if err := os.WriteFile(recordFile(l, 7), []byte("{"), FilePerm); err != nil {
			t.Fatal(err)
		}
		if err := recs.Retire(7, ReviewOutcomeMerged); err != nil {
			t.Fatalf("Retire: %v", err)
		}
		if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordMissing) {
			t.Errorf("Load = %v", err)
		}
	})
	t.Run("a record of another repository is not retired", func(t *testing.T) {
		l, recs := openRecords(t, t.TempDir(), "o", "r")
		foreign := baseRecord(7)
		foreign.Repository = "o/other"
		foreign.SchemaVersion = ReviewRecordSchemaVersion
		foreign.Revision = 1
		foreign.UpdatedAt = time.Now().UTC()
		data, err := json.Marshal(foreign)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordFile(l, 7), data, FilePerm); err != nil {
			t.Fatal(err)
		}
		if err := recs.Retire(7, ReviewOutcomeMerged); !errors.Is(err, ErrReviewRecordIdentity) {
			t.Fatalf("Retire = %v, want ErrReviewRecordIdentity", err)
		}
		if _, err := os.Stat(recordFile(l, 7)); err != nil {
			t.Errorf("foreign record removed: %v", err)
		}
	})
}

func TestReviewRecordIsolation(t *testing.T) {
	root := t.TempDir()
	la, a := openRecords(t, root, "a-b", "c")
	lb, b := openRecords(t, root, "a", "b-c")
	if la.Path() == lb.Path() {
		t.Fatal("distinct repositories share a lock")
	}
	ra := baseRecord(7)
	ra.Repository = "a-b/c"
	rb := baseRecord(7)
	rb.Repository = "a/b-c"
	rb.Issue = 9
	rb.Branch = "issue-9"
	mustSave(t, a, ra)
	mustSave(t, b, rb)
	if got, err := a.Load(7); err != nil || got.Issue != 5 {
		t.Fatalf("a: %+v, %v", got, err)
	}
	if got, err := b.Load(7); err != nil || got.Issue != 9 {
		t.Fatalf("b: %+v, %v", got, err)
	}
	// A record never validates under another repository's handle.
	if _, err := a.Save(rb); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Errorf("Save(foreign repository) = %v, want ErrReviewRecordInvalid", err)
	}
	// Copying a file between repositories is caught on load.
	data, err := os.ReadFile(recordFile(lb, 7))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordFile(la, 8), data, FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Load(8); !errors.Is(err, ErrReviewRecordIdentity) {
		t.Errorf("Load(copied) = %v, want ErrReviewRecordIdentity", err)
	}
	if err := a.Retire(7, ReviewOutcomeClosed); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Load(7); err != nil {
		t.Errorf("retiring in one repository removed the other's record: %v", err)
	}
}

func TestReviewRecordIdentityIsCaseInsensitive(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "Owner", "Repo")
	rec := baseRecord(7)
	rec.Repository = "owner/repo"
	mustSave(t, recs, rec)
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	_, again := openRecords(t, root, "OWNER", "REPO")
	if _, err := again.Load(7); err != nil {
		t.Fatalf("same repository under different case: %v", err)
	}
}

func TestReviewRecordPRNumbers(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	invalid := []int{0, -1}
	if over := int64(MaxReviewPR) + 1; over <= int64(^uint(0)>>1) {
		invalid = append(invalid, int(over))
	}
	for _, pr := range invalid {
		if _, err := recs.Load(pr); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Errorf("Load(%d) = %v, want ErrReviewRecordInvalid", pr, err)
		}
		rec := baseRecord(pr)
		if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Errorf("Save(%d) = %v, want ErrReviewRecordInvalid", pr, err)
		}
	}
	mustSave(t, recs, baseRecord(MaxReviewPR))
}

func TestReviewRecordListIgnoresForeignNames(t *testing.T) {
	l, recs := openRecords(t, t.TempDir(), "o", "r")
	mustSave(t, recs, baseRecord(12))
	mustSave(t, recs, baseRecord(3))
	dir := filepath.Dir(recordFile(l, 1))
	for _, name := range []string{"notes.txt", "pr-.json", "pr-0.json", "pr-007.json", "pr--4.json", "pr-4.json.bak", "PR-5.json", ".pr-9.json.tmp-1"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), FilePerm); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := recs.List()
	if err != nil || !reflect.DeepEqual(ids, []int{3, 12}) {
		t.Fatalf("List = %v, %v; want [3 12]", ids, err)
	}
}

func TestReviewRecordCountIsBounded(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	for pr := 1; pr <= MaxReviewRecords; pr++ {
		mustSave(t, recs, baseRecord(pr))
	}
	if _, err := recs.Save(baseRecord(MaxReviewRecords + 1)); !errors.Is(err, ErrReviewRecordLimit) {
		t.Fatalf("Save beyond the bound = %v, want ErrReviewRecordLimit", err)
	}
	// Existing records stay writable and retiring one frees a place.
	got, err := recs.Load(1)
	if err != nil {
		t.Fatal(err)
	}
	mustSave(t, recs, got)
	if err := recs.Retire(2, ReviewOutcomeClosed); err != nil {
		t.Fatal(err)
	}
	mustSave(t, recs, baseRecord(MaxReviewRecords+1))
}

func TestReviewRecordsHandleIsSharedPerLock(t *testing.T) {
	l, recs := openRecords(t, t.TempDir(), "o", "r")
	again, err := l.ReviewRecords()
	if err != nil || again != recs {
		t.Fatalf("ReviewRecords returned %p, %v; want the same handle %p", again, err, recs)
	}
}

func TestReviewRecordsRequireOwnership(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "o", "r")
	saved := mustSave(t, recs, baseRecord(7))
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}

	assertAll := func(when string) {
		t.Helper()
		if _, err := recs.Load(7); !errors.Is(err, ErrRepoNotOwned) {
			t.Errorf("%s: Load = %v, want ErrRepoNotOwned", when, err)
		}
		if _, err := recs.Save(saved); !errors.Is(err, ErrRepoNotOwned) {
			t.Errorf("%s: Save = %v, want ErrRepoNotOwned", when, err)
		}
		if err := recs.Retire(7, ReviewOutcomeMerged); !errors.Is(err, ErrRepoNotOwned) {
			t.Errorf("%s: Retire = %v, want ErrRepoNotOwned", when, err)
		}
		if _, err := recs.List(); !errors.Is(err, ErrRepoNotOwned) {
			t.Errorf("%s: List = %v, want ErrRepoNotOwned", when, err)
		}
		if _, err := l.ReviewRecords(); !errors.Is(err, ErrRepoNotOwned) {
			t.Errorf("%s: ReviewRecords = %v, want ErrRepoNotOwned", when, err)
		}
	}
	assertAll("after release")

	// A new owner takes over: the old handle stays dead and cannot touch the
	// new owner's records, even though the files are right there.
	_, recs2 := openRecords(t, root, "o", "r")
	assertAll("while another owner holds the lock")
	got, err := recs2.Load(7)
	if err != nil || !reflect.DeepEqual(got, saved) {
		t.Fatalf("new owner sees %+v, %v", got, err)
	}
	if err := recs.Retire(7, ReviewOutcomeMerged); err == nil {
		t.Fatal("old handle retired a record of the new owner")
	}
	if _, err := recs2.Load(7); err != nil {
		t.Fatalf("record lost: %v", err)
	}
}

func TestReviewRecordsContendedLockGivesNoHandle(t *testing.T) {
	root := t.TempDir()
	mustAcquire(t, root, "o", "r")
	wantLocked(t, root, "O", "R")
}

// TestReleaseWaitsForInFlightWrite checks that ownership cannot end while a
// write is on its way to disk, so no write lands after Release returned.
func TestReleaseWaitsForInFlightWrite(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "o", "r")
	entered := make(chan struct{})
	proceed := make(chan struct{})
	recs.write = func(path string, data []byte) error {
		close(entered)
		<-proceed
		return WriteFileAtomic(path, data)
	}

	saveErr := make(chan error, 1)
	go func() {
		_, err := recs.Save(baseRecord(7))
		saveErr <- err
	}()
	<-entered

	released := make(chan error, 1)
	go func() { released <- l.Release() }()
	select {
	case err := <-released:
		t.Fatalf("Release returned while a write was in flight: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(proceed)
	if err := <-saveErr; err != nil {
		t.Fatalf("in-flight Save: %v", err)
	}
	if err := <-released; err != nil {
		t.Fatalf("Release: %v", err)
	}

	// Ownership is really gone and the completed write is intact.
	l2 := mustAcquire(t, root, "o", "r")
	recs2, err := l2.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := recs2.Load(7); err != nil {
		t.Fatalf("completed write lost: %v", err)
	}
}

// TestRecordsOfDifferentPRsDoNotBlockEachOther checks that a slow write for
// one PR stalls neither reads nor writes of another.
func TestRecordsOfDifferentPRsDoNotBlockEachOther(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	mustSave(t, recs, baseRecord(2))
	entered := make(chan struct{})
	proceed := make(chan struct{})
	recs.write = func(path string, data []byte) error {
		if strings.HasSuffix(path, "pr-1.json") {
			close(entered)
			<-proceed
		}
		return WriteFileAtomic(path, data)
	}
	slow := make(chan error, 1)
	go func() {
		_, err := recs.Save(baseRecord(1))
		slow <- err
	}()
	<-entered

	done := make(chan error, 1)
	go func() {
		rec, err := recs.Load(2)
		if err == nil {
			_, err = recs.Save(rec)
		}
		if err == nil {
			_, err = recs.Load(3)
			if errors.Is(err, ErrReviewRecordMissing) {
				err = nil
			}
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("operations on other PRs: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("operations on other PRs stalled behind a slow write")
	}
	close(proceed)
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
}

func TestReviewRecordConcurrentSlots(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	const (
		slots  = 8
		rounds = 3
	)
	var wg sync.WaitGroup
	errs := make(chan error, slots*2)
	for slot := 1; slot <= slots; slot++ {
		wg.Add(1)
		go func(pr int) {
			defer wg.Done()
			rec := baseRecord(pr)
			rec.Issue = 100 + pr
			rec.Branch = fmt.Sprintf("issue-%d", 100+pr)
			cur, err := recs.Save(rec)
			for round := 2; err == nil && round <= rounds; round++ {
				cur.Round = round
				cur.Effects = nil
				cur, err = recs.Save(cur)
				if err == nil {
					var back ReviewRecord
					if back, err = recs.Load(pr); err == nil && (back.PR != pr || back.Round != round || back.Issue != 100+pr) {
						err = fmt.Errorf("pr %d read %+v", pr, back)
					}
				}
			}
			errs <- err
		}(slot)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	ids, err := recs.List()
	if err != nil || len(ids) != slots {
		t.Fatalf("List = %v, %v; want %d records", ids, err, slots)
	}
}

func TestReviewRecordRacingWritersOnePR(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	base := mustSave(t, recs, baseRecord(7))
	const writers = 16
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		wins  int
		stale int
		other []error
	)
	start := make(chan struct{})
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := base
			rec.Phase = ReviewPhaseVerdict
			rec.Verdict = &ReviewVerdict{Verdict: ReviewVerdictApprove, Summary: fmt.Sprintf("writer %d", i)}
			<-start
			_, err := recs.Save(rec)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.Is(err, ErrReviewRecordStale):
				stale++
			default:
				other = append(other, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if wins != 1 || stale != writers-1 || len(other) != 0 {
		t.Fatalf("wins=%d stale=%d other=%v; want exactly one winner", wins, stale, other)
	}
	got, err := recs.Load(7)
	if err != nil || got.Revision != 2 {
		t.Fatalf("Load = %+v, %v", got, err)
	}
}

// TestReviewRecordsAreNotTelemetry checks that telemetry recovery neither
// reads nor disturbs the records, and the records do not live in a run
// directory.
func TestReviewRecordsAreNotTelemetry(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "o", "r")
	mustSave(t, recs, baseRecord(7))
	s, err := Open(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.Recover(time.Now())
	if err != nil || len(rec.Runs) != 0 || len(rec.Warnings) != 0 {
		t.Fatalf("telemetry recovery saw the records: %+v, %v", rec, err)
	}
	ids, err := s.RunIDs()
	if err != nil || len(ids) != 0 {
		t.Fatalf("RunIDs = %v, %v", ids, err)
	}
	if strings.HasPrefix(recordFile(l, 7), s.runsDir) {
		t.Error("records live inside the runs directory")
	}
}

// TestReviewRecordEffectsNeverRegressInARound protects the dedupe evidence:
// forgetting a confirmed comment or reverting it to pending would let a
// retry publish it twice.
func TestReviewRecordEffectsNeverRegressInARound(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	rec := baseRecord(7)
	rec.Phase = ReviewPhaseVerdict
	rec.Verdict = requestChanges()
	rec.Effects = []ReviewEffect{{
		Key: "c", Kind: ReviewEffectComment, State: ReviewEffectConfirmed,
		Round: 1, HeadSHA: testSHA1, CommentID: "IC_1",
	}, {
		Key: "p", Kind: ReviewEffectPush, State: ReviewEffectPending,
		Round: 1, HeadSHA: testSHA1, Target: testSHA2,
	}}
	saved := mustSave(t, recs, rec)

	cases := map[string]func(*ReviewRecord){
		"dropped":              func(r *ReviewRecord) { r.Effects = r.Effects[1:] },
		"dropped pending":      func(r *ReviewRecord) { r.Effects = r.Effects[:1] },
		"all dropped":          func(r *ReviewRecord) { r.Effects = nil },
		"confirmed to pending": func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectPending; r.Effects[0].CommentID = "" },
		"comment id changed":   func(r *ReviewRecord) { r.Effects[0].CommentID = "IC_2" },
		"kind changed":         func(r *ReviewRecord) { r.Effects[1].Kind = ReviewEffectLabel },
		"target changed":       func(r *ReviewRecord) { r.Effects[1].Target = testSHA1 },
		"head changed":         func(r *ReviewRecord) { r.Effects[1].HeadSHA = testSHA2 },
	}
	for name, mut := range cases {
		next := cloneReviewRecord(saved)
		mut(&next)
		if _, err := recs.Save(next); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Errorf("%s: Save = %v, want ErrReviewRecordInvalid", name, err)
		}
	}

	// Confirming the pending effect and adding a new one is fine.
	next := cloneReviewRecord(saved)
	next.Effects[1].State = ReviewEffectConfirmed
	next.Effects = append(next.Effects, ReviewEffect{Key: "l", Kind: ReviewEffectLabel, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1, Target: "automation-stopped"})
	second := mustSave(t, recs, next)

	// A new round starts a new effect list.
	second.Round = 2
	second.Effects = nil
	mustSave(t, recs, second)
}

func TestReviewRecordRetireRemovesUnsupportedVersion(t *testing.T) {
	l, recs := openRecords(t, t.TempDir(), "o", "r")
	if err := os.WriteFile(recordFile(l, 7), []byte(`{"schema_version": 2}`), FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordVersion) {
		t.Fatalf("Load = %v", err)
	}
	if err := recs.Retire(7, ReviewOutcomeClosed); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordMissing) {
		t.Errorf("Load = %v", err)
	}
}

func TestRepoLockRepositoryName(t *testing.T) {
	l := mustAcquire(t, t.TempDir(), "Owner", " Repo ")
	if got := l.Repository(); got != "owner/repo" {
		t.Errorf("Repository = %q", got)
	}
	var nilLock *RepoLock
	if nilLock.Repository() != "" {
		t.Error("nil lock has a repository")
	}
	if _, err := nilLock.ReviewRecords(); !errors.Is(err, ErrRepoNotOwned) {
		t.Errorf("nil ReviewRecords = %v", err)
	}
}

func TestReviewRecordEffectRoundMustMatchRecord(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	rec := baseRecord(7)
	rec.Round = 2
	rec.Effects = []ReviewEffect{{Key: "a", Kind: ReviewEffectPush, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1}}
	if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("Save(effect of round 1 in round 2) = %v, want ErrReviewRecordInvalid", err)
	}
	rec.Effects[0].Round = 2
	mustSave(t, recs, rec)

	// A stored record that names another round is damaged, not trusted.
	data, err := os.ReadFile(recordFile(recs.lock, 7))
	if err != nil {
		t.Fatal(err)
	}
	bad := bytes.Replace(data, []byte(`"round": 2,
      "head_sha"`), []byte(`"round": 1,
      "head_sha"`), 1)
	if bytes.Equal(bad, data) {
		t.Fatalf("fixture not found in:\n%s", data)
	}
	if err := os.WriteFile(recordFile(recs.lock, 7), bad, FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordCorrupt) {
		t.Fatalf("Load = %v, want ErrReviewRecordCorrupt", err)
	}
}

func TestReviewRecordVerdictKeepsReviewerIdentity(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "o", "r")
	rec := baseRecord(7)
	rec.Phase = ReviewPhaseVerdict
	rec.Verdict = requestChanges()
	rec.Verdict.Provider = "agy"
	rec.Verdict.Model = "gemini-pro"
	saved := mustSave(t, recs, rec)
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	_, again := openRecords(t, root, "o", "r")
	got, err := again.Load(7)
	if err != nil || !reflect.DeepEqual(got, saved) || got.Verdict.Provider != "agy" || got.Verdict.Model != "gemini-pro" {
		t.Fatalf("after restart = %+v, %v", got, err)
	}
	for name, mut := range map[string]func(*ReviewVerdict){
		"provider too long": func(v *ReviewVerdict) { v.Provider = strings.Repeat("p", 129) },
		"model too long":    func(v *ReviewVerdict) { v.Model = strings.Repeat("m", 129) },
		"provider control":  func(v *ReviewVerdict) { v.Provider = "a\nb" },
		"model invalid":     func(v *ReviewVerdict) { v.Model = "\xff" },
	} {
		bad := got
		bad.Verdict = &ReviewVerdict{Verdict: ReviewVerdictApprove}
		mut(bad.Verdict)
		if _, err := again.Save(bad); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Errorf("%s: Save = %v, want ErrReviewRecordInvalid", name, err)
		}
	}
	// The reviewer is optional: the comment falls back to "unknown".
	plain := got
	plain.Verdict = approval()
	plain.Phase = ReviewPhaseApproved
	mustSave(t, again, plain)
}

// TestReviewRecordsDirectoryReplacedAfterInit swaps the records directory
// under a cached handle. A removed or replaced directory must never read as
// "no record", and nothing may be written into or through the replacement.
func TestReviewRecordsDirectoryReplacedAfterInit(t *testing.T) {
	swaps := map[string]func(t *testing.T, dir string){
		"removed": func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		},
		"replaced by another directory": func(t *testing.T, dir string) {
			if err := os.Rename(dir, dir+".moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, DirPerm); err != nil {
				t.Fatal(err)
			}
		},
		"replaced by a link to the original": func(t *testing.T, dir string) {
			if runtime.GOOS == "windows" {
				t.Skip("symlink creation needs privileges on Windows")
			}
			if err := os.Rename(dir, dir+".moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dir+".moved", dir); err != nil {
				t.Fatal(err)
			}
		},
		"replaced by a file": func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, nil, FilePerm); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, swap := range swaps {
		t.Run(name, func(t *testing.T) {
			l, recs := openRecords(t, t.TempDir(), "o", "r")
			saved := mustSave(t, recs, baseRecord(7))
			dir := filepath.Dir(recordFile(l, 7))
			swap(t, dir)

			wantUnsafe := func(op string, err error) {
				t.Helper()
				if !errors.Is(err, ErrReviewRecordUnsafe) {
					t.Errorf("%s = %v, want ErrReviewRecordUnsafe", op, err)
				}
				if errors.Is(err, ErrReviewRecordMissing) {
					t.Errorf("%s reported the swapped directory as a missing record", op)
				}
			}
			_, err := recs.Load(7)
			wantUnsafe("Load", err)
			_, err = recs.Load(99)
			wantUnsafe("Load of an unknown PR", err)
			_, err = recs.Save(saved)
			wantUnsafe("Save", err)
			_, err = recs.Save(baseRecord(8))
			wantUnsafe("Save of a new record", err)
			wantUnsafe("Retire", recs.Retire(7, ReviewOutcomeMerged))
			_, err = recs.List()
			wantUnsafe("List", err)

			if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
				if entries, _ := os.ReadDir(dir); len(entries) != 0 {
					t.Errorf("files were written into the replacement: %v", entries)
				}
			}
			if _, err := os.Stat(dir + ".moved"); err == nil {
				if _, err := os.Stat(filepath.Join(dir+".moved", "pr-7.json")); err != nil {
					t.Errorf("original record disturbed: %v", err)
				}
				if _, err := os.Stat(filepath.Join(dir+".moved", "pr-8.json")); err == nil {
					t.Error("a new record was written into the original through the swap")
				}
			}
		})
	}
}

// TestReviewRecordRevisionCounterDoesNotWrap stores the largest revision: the
// record stays readable, but a save would wrap the counter to zero, so it is
// refused and the file is untouched.
func TestReviewRecordRevisionCounterDoesNotWrap(t *testing.T) {
	l, recs := openRecords(t, t.TempDir(), "o", "r")
	mustSave(t, recs, baseRecord(7))
	path := recordFile(l, 7)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	maxed := bytes.Replace(data, []byte(`"revision": 1`), []byte(`"revision": 18446744073709551615`), 1)
	if bytes.Equal(maxed, data) {
		t.Fatalf("fixture not found in:\n%s", data)
	}
	if err := os.WriteFile(path, maxed, FilePerm); err != nil {
		t.Fatal(err)
	}
	got, err := recs.Load(7)
	if err != nil || got.Revision != math.MaxUint64 {
		t.Fatalf("Load = %+v, %v", got, err)
	}
	if _, err := recs.Save(got); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("Save at the last revision = %v, want ErrReviewRecordInvalid", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, maxed) {
		t.Errorf("record changed by a refused save: %v", err)
	}
}

// TestReviewRecordLimitCountsAPRWrittenButStillReserved checks that a PR whose
// file is already on disk but whose reservation is not yet released is
// counted once, so it cannot make the last free place look taken.
func TestReviewRecordLimitCountsAPRWrittenButStillReserved(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	for pr := 1; pr <= MaxReviewRecords-2; pr++ {
		mustSave(t, recs, baseRecord(pr))
	}
	const slow = 1000
	written := make(chan struct{})
	proceed := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(proceed) }) }
	// Runs before the lock's own cleanup, so a failing test cannot hang in Release.
	t.Cleanup(unblock)
	recs.write = func(path string, data []byte) error {
		err := WriteFileAtomic(path, data)
		if strings.HasSuffix(path, fmt.Sprintf("pr-%d.json", slow)) {
			close(written)
			<-proceed
		}
		return err
	}
	slowDone := make(chan error, 1)
	go func() {
		_, err := recs.Save(baseRecord(slow))
		slowDone <- err
	}()
	<-written

	// MaxReviewRecords-1 records exist, one of them still reserved: one place
	// is free.
	if _, err := recs.Save(baseRecord(slow + 1)); err != nil {
		t.Fatalf("Save into the last free place: %v", err)
	}
	if _, err := recs.Save(baseRecord(slow + 2)); !errors.Is(err, ErrReviewRecordLimit) {
		t.Fatalf("Save beyond the limit = %v, want ErrReviewRecordLimit", err)
	}
	unblock()
	if err := <-slowDone; err != nil {
		t.Fatal(err)
	}
	ids, err := recs.List()
	if err != nil || len(ids) != MaxReviewRecords {
		t.Fatalf("List = %d records, %v; want %d", len(ids), err, MaxReviewRecords)
	}
}

// TestReviewRecordAbsentEffectAllowsRetry follows a rejected push: the intent
// is proven not applied, the round retries the same key and confirms it.
func TestReviewRecordAbsentEffectAllowsRetry(t *testing.T) {
	root := t.TempDir()
	l, recs := openRecords(t, root, "o", "r")
	rec := baseRecord(7)
	rec.Phase = ReviewPhasePush
	rec.Verdict = requestChanges()
	rec.FixSHA = testSHA2
	push := ReviewEffect{Key: "push", Kind: ReviewEffectPush, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1, Target: testSHA2}
	rec.Effects = []ReviewEffect{push}
	cur := mustSave(t, recs, rec)

	// Definitive evidence: the push was rejected.
	cur.Effects[0].State = ReviewEffectAbsent
	cur = mustSave(t, recs, cur)

	// It stays absent across a restart and keeps its identity.
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	_, recs = openRecords(t, root, "o", "r")
	cur, err := recs.Load(7)
	if err != nil {
		t.Fatal(err)
	}
	if e := cur.Effects[0]; e.State != ReviewEffectAbsent || e.Key != "push" || e.Target != testSHA2 || e.CommentID != "" {
		t.Fatalf("effect after restart = %+v", e)
	}

	// An absent effect is not pending, so another intent may start beside it.
	other := cloneReviewRecord(cur)
	other.Effects = append(other.Effects, ReviewEffect{Key: "label", Kind: ReviewEffectLabel, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1, Target: "automation-stopped"})
	other = mustSave(t, recs, other)
	// Still one pending at most.
	two := cloneReviewRecord(other)
	two.Effects[0].State = ReviewEffectPending
	if _, err := recs.Save(two); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("second pending effect = %v, want ErrReviewRecordInvalid", err)
	}
	other.Effects[1].State = ReviewEffectConfirmed
	cur = mustSave(t, recs, other)

	// The same key may retry as pending, and then confirm.
	retry := cloneReviewRecord(cur)
	retry.Effects[0].State = ReviewEffectPending
	retry = mustSave(t, recs, retry)
	retry.Effects[0].State = ReviewEffectConfirmed
	mustSave(t, recs, retry)
}

func TestReviewRecordAbsentEffectRules(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	rec := baseRecord(7)
	rec.Verdict = nil
	rec.Effects = []ReviewEffect{
		{Key: "c", Kind: ReviewEffectComment, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1, CommentID: "IC_1"},
		{Key: "p", Kind: ReviewEffectPush, State: ReviewEffectAbsent, Round: 1, HeadSHA: testSHA1, Target: testSHA2},
	}
	saved := mustSave(t, recs, rec)

	for name, mut := range map[string]func(*ReviewRecord){
		"absent confirmed directly": func(r *ReviewRecord) { r.Effects[1].State = ReviewEffectConfirmed },
		"absent dropped":            func(r *ReviewRecord) { r.Effects = r.Effects[:1] },
		"absent changes target":     func(r *ReviewRecord) { r.Effects[1].Target = testSHA1 },
		"absent changes kind":       func(r *ReviewRecord) { r.Effects[1].Kind = ReviewEffectLabel },
		"confirmed becomes absent":  func(r *ReviewRecord) { r.Effects[0].State = ReviewEffectAbsent; r.Effects[0].CommentID = "" },
		"absent with comment id":    func(r *ReviewRecord) { r.Effects[1].CommentID = "IC_2" },
	} {
		next := cloneReviewRecord(saved)
		mut(&next)
		if _, err := recs.Save(next); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Errorf("%s: Save = %v, want ErrReviewRecordInvalid", name, err)
		}
	}

	// Absent comments are valid without a comment ID; a pending effect may
	// be proven absent; absent never counts toward the pending limit.
	next := cloneReviewRecord(saved)
	next.Effects = append(next.Effects,
		ReviewEffect{Key: "a", Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: 1, HeadSHA: testSHA1},
		ReviewEffect{Key: "b", Kind: ReviewEffectReady, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1})
	next = mustSave(t, recs, next)
	next.Effects[3].State = ReviewEffectAbsent
	mustSave(t, recs, next)
}

// TestReviewRecordIdentityDamageIsNotForeign checks that a record lacking
// identity is damage, which a confirmed outcome may retire, while any
// positive sign of another repository or PR keeps it foreign and untouched.
func TestReviewRecordIdentityDamageIsNotForeign(t *testing.T) {
	fixture := func() []byte {
		_, recs := openRecords(t, t.TempDir(), "o", "r")
		mustSave(t, recs, baseRecord(7))
		data, err := os.ReadFile(recordFile(recs.lock, 7))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}()
	edit := func(pairs ...string) []byte {
		data := fixture
		for i := 0; i < len(pairs); i += 2 {
			if !bytes.Contains(data, []byte(pairs[i])) {
				t.Fatalf("fixture lacks %q", pairs[i])
			}
			data = bytes.Replace(data, []byte(pairs[i]), []byte(pairs[i+1]), 1)
		}
		return data
	}
	noRepo, noPR := "\"repository\": \"o/r\",\n  ", "\"pr\": 7,\n  "
	cases := []struct {
		name    string
		data    []byte
		foreign bool
	}{
		{"missing repository", edit(noRepo, ""), false},
		{"missing pr", edit(noPR, ""), false},
		{"missing both", edit(noRepo, "", noPR, ""), false},
		{"malformed repository and zero pr", edit(`"o/r"`, `"x"`, `"pr": 7`, `"pr": 0`), false},
		{"matching repository and invalid pr", edit(`"pr": 7`, `"pr": -1`), false},
		{"other repository", edit(`"o/r"`, `"o/other"`), true},
		{"other repository without pr", edit(`"o/r"`, `"o/other"`, noPR, ""), true},
		{"other repository with invalid pr", edit(`"o/r"`, `"o/other"`, `"pr": 7`, `"pr": 0`), true},
		{"other pr", edit(`"pr": 7`, `"pr": 8`), true},
		{"other pr without repository", edit(`"pr": 7`, `"pr": 8`, noRepo, ""), true},
		{"other pr with malformed repository", edit(`"pr": 7`, `"pr": 8`, `"o/r"`, `"x"`), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := ErrReviewRecordCorrupt
			if tc.foreign {
				want = ErrReviewRecordIdentity
			}
			other := ErrReviewRecordIdentity
			if tc.foreign {
				other = ErrReviewRecordCorrupt
			}

			l, recs := openRecords(t, t.TempDir(), "o", "r")
			path := recordFile(l, 7)
			if err := os.WriteFile(path, tc.data, FilePerm); err != nil {
				t.Fatal(err)
			}
			_, err := recs.Load(7)
			if !errors.Is(err, want) || errors.Is(err, other) {
				t.Fatalf("Load = %v, want only %v", err, want)
			}
			if _, err := recs.Save(baseRecord(7)); err == nil {
				t.Fatal("Save replaced an unusable record")
			}
			if after, _ := os.ReadFile(path); !bytes.Equal(after, tc.data) {
				t.Fatal("a refused Save changed the file")
			}

			err = recs.Retire(7, ReviewOutcomeMerged)
			_, statErr := os.Stat(path)
			if tc.foreign {
				if !errors.Is(err, ErrReviewRecordIdentity) || statErr != nil {
					t.Fatalf("Retire of a foreign record = %v (stat %v), want refusal and the file kept", err, statErr)
				}
				return
			}
			if err != nil || !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("Retire of a damaged record = %v (stat %v), want it removed", err, statErr)
			}
		})
	}
}

func TestReviewRecordInterimRecordsAreNeverComplete(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	if got := recs.Repository(); got != "o/r" {
		t.Errorf("Repository = %q, want o/r", got)
	}
	rec := baseRecord(7)
	if rec.ReconciliationCandidate() {
		t.Error("a record that names no coverage is a candidate")
	}
	rec.Interim = true
	saved := mustSave(t, recs, rec)
	if saved.ReconciliationCandidate() {
		t.Error("interim record without coverage reports itself a candidate")
	}
	loaded, err := recs.Load(7)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !loaded.Interim || loaded.ReconciliationCandidate() {
		t.Errorf("loaded record lost its interim mark: %+v", loaded)
	}
	data, err := os.ReadFile(recordFile(recs.lock, 7))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"interim": true`)) {
		t.Errorf("stored record does not name the mark:\n%s", data)
	}
}

func TestReviewRecordInterimRules(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")

	// An interim record may name its label and Ready effects, but a Ready
	// effect only belongs to the approved phase and a label effect names its
	// label. They never make the record a candidate: that needs coverage.
	rec := baseRecord(7)
	rec.Interim = true
	rec.Effects = []ReviewEffect{{Key: "k", Kind: ReviewEffectReady, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1}}
	if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Errorf("interim Ready effect outside the approved phase = %v, want ErrReviewRecordInvalid", err)
	}
	rec.Effects = []ReviewEffect{{Key: "k", Kind: ReviewEffectLabel, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1}}
	if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Errorf("interim label effect without a label = %v, want ErrReviewRecordInvalid", err)
	}
	rec.Effects = []ReviewEffect{{Key: "k", Kind: ReviewEffectLabel, State: ReviewEffectConfirmed, Round: 1, HeadSHA: testSHA1, Target: "automation-stopped"}}
	saved := mustSave(t, recs, rec)
	if saved.ReconciliationCandidate() || len(saved.Effects) != 1 || saved.Effects[0].State != ReviewEffectConfirmed {
		t.Errorf("interim record with a confirmed label effect = %+v, want one effect and no candidate", saved)
	}
	if err := recs.Retire(7, ReviewOutcomeClosed); err != nil {
		t.Fatal(err)
	}
	rec = baseRecord(7)
	rec.Interim = true
	rec.Effects = []ReviewEffect{{Key: "k", Kind: ReviewEffectComment, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1}}
	saved = mustSave(t, recs, rec)
	if saved.ReconciliationCandidate() || len(saved.Effects) != 1 {
		t.Errorf("interim record with a comment effect = %+v, want one effect and no candidate", saved)
	}
	if err := recs.Retire(7, ReviewOutcomeClosed); err != nil {
		t.Fatal(err)
	}

	// The approved phase and a pending Ready effect are valid interim records,
	// and the approval still needs an approve verdict.
	rec = baseRecord(7)
	rec.Interim = true
	rec.Phase = ReviewPhaseApproved
	rec.Verdict = requestChanges()
	if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Errorf("interim approved phase without an approval = %v, want ErrReviewRecordInvalid", err)
	}
	rec.Verdict = approval()
	rec = mustSave(t, recs, rec)
	rec.Effects = []ReviewEffect{{Key: "ready:a", Kind: ReviewEffectReady, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1}}
	rec = mustSave(t, recs, rec)
	rec.Effects[0].State = ReviewEffectConfirmed
	rec = mustSave(t, recs, rec)
	if rec.ReconciliationCandidate() || rec.Phase != ReviewPhaseApproved || len(rec.Effects) != 1 || rec.Effects[0].State != ReviewEffectConfirmed {
		t.Errorf("interim approved record = %+v, want a confirmed Ready effect and no candidate", rec)
	}
	if err := recs.Retire(7, ReviewOutcomeReady); err != nil {
		t.Fatal(err)
	}

	// A fix start and a pending push of the fix commit are valid interim
	// records, and still never a candidate.
	rec = baseRecord(7)
	rec.Interim = true
	rec.Phase = ReviewPhaseFix
	rec.Verdict = requestChanges()
	rec = mustSave(t, recs, rec)
	rec.Phase = ReviewPhasePush
	rec.FixSHA = testSHA2
	rec.Effects = []ReviewEffect{{Key: "push:a:b", Kind: ReviewEffectPush, State: ReviewEffectPending, Round: 1, HeadSHA: testSHA1, Target: testSHA2}}
	rec = mustSave(t, recs, rec)
	if rec.ReconciliationCandidate() || rec.Phase != ReviewPhasePush || len(rec.Effects) != 1 {
		t.Errorf("interim push record = %+v, want one effect and no candidate", rec)
	}
	if err := recs.Retire(7, ReviewOutcomeClosed); err != nil {
		t.Fatal(err)
	}

	// A review that started with the verdict phase is a valid interim record.
	rec = baseRecord(7)
	rec.Interim = true
	rec = mustSave(t, recs, rec)
	rec.Phase = ReviewPhaseVerdict
	rec.Verdict = requestChanges()
	mustSave(t, recs, rec)

	// A stored interim record that names a label effect without a label is damaged.
	data, err := os.ReadFile(recordFile(recs.lock, 7))
	if err != nil {
		t.Fatal(err)
	}
	bad := bytes.Replace(data, []byte(`"interim": true,`), []byte(`"interim": true,
  "effects": [{"key":"k","kind":"label","state":"pending","round":1,"head_sha":"`+testSHA1+`"}],`), 1)
	if bytes.Equal(bad, data) {
		t.Fatalf("test edit did not apply:\n%s", data)
	}
	if err := os.WriteFile(recordFile(recs.lock, 7), bad, FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, err := recs.Load(7); !errors.Is(err, ErrReviewRecordCorrupt) {
		t.Errorf("Load of interim record with a label effect = %v, want ErrReviewRecordCorrupt", err)
	}
}

func TestReviewRecordCompleteNeverBecomesInterim(t *testing.T) {
	_, recs := openRecords(t, t.TempDir(), "o", "r")
	rec := mustSave(t, recs, baseRecord(7))
	rec.Interim = true
	if _, err := recs.Save(rec); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("Save(complete -> interim) = %v, want ErrReviewRecordInvalid", err)
	}
	stored, err := recs.Load(7)
	if err != nil || stored.Interim || stored.Revision != 1 {
		t.Fatalf("stored record changed: %+v, %v", stored, err)
	}
}
