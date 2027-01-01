package store

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func savedResumeReviewPush(t *testing.T, records *ReviewRecords, rec ReviewRecord, fixSHA string) ReviewRecord {
	t.Helper()
	rec.Coverage, rec.Verdict = ReviewCoverageIntentsV1, requestChanges()
	comment := ReviewEffect{Key: fmt.Sprintf("df:v1:review:%064x", rec.Round), Kind: ReviewEffectComment,
		Round: rec.Round, HeadSHA: rec.HeadSHA}
	if rec.Revision != 0 {
		rec.Phase = ReviewPhaseVerdict
		comment.State = ReviewEffectAbsent
		rec.Effects = []ReviewEffect{comment}
		rec = mustSave(t, records, rec)
		rec.Effects[0].State = ReviewEffectPending
		rec = mustSave(t, records, rec)
	}
	comment.State, comment.CommentID = ReviewEffectConfirmed, fmt.Sprintf("IC_%d", rec.Round)
	if rec.Phase == ReviewPhaseVerdict {
		rec.Effects[0] = comment
		rec = mustSave(t, records, rec)
	}
	rec.Phase, rec.Effects = ReviewPhaseFix, []ReviewEffect{comment}
	rec = mustSave(t, records, rec)
	rec.Phase, rec.FixSHA = ReviewPhasePush, fixSHA
	rec.PreservedFixRef = "refs/dumb-factory/preserved/resume-fix-" + fixSHA
	rec.Effects = append(rec.Effects, resumeFixEffect(rec, ReviewEffectAbsent))
	rec = mustSave(t, records, rec)
	rec.Effects[1].State = ReviewEffectPending
	return mustSave(t, records, rec)
}

func reviewAfterPreservedPush(push ReviewRecord) ReviewRecord {
	review := cloneReviewRecord(push)
	review.Round++
	review.HeadSHA, review.Phase = push.FixSHA, ReviewPhaseReview
	review.Verdict, review.Effects, review.FixSHA, review.PreservedFixRef = nil, nil, "", ""
	review.ResumeFixes = append(review.ResumeFixes, ReviewResumeFix{
		Review: push.Effects[0], Push: resumeFixEffect(push, ReviewEffectConfirmed), ReviewBodySHA256: strings.Repeat("d", 64),
		AuthorLogin: "factory-bot", AuthorType: "User",
	})
	return review
}

func TestReviewResumeFixTransitions(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	push := savedResumeReviewPush(t, records, baseRecord(116), testSHA2)
	refuse := func(t *testing.T, stored, attempt ReviewRecord) {
		t.Helper()
		if _, err := records.Save(attempt); !errors.Is(err, ErrReviewRecordInvalid) {
			t.Fatalf("Save = %v, want invalid record", err)
		}
		if got, err := records.Load(stored.PR); err != nil || !reflect.DeepEqual(got, stored) {
			t.Fatalf("refused save left %+v, %v, want %+v", got, err, stored)
		}
	}
	review := reviewAfterPreservedPush(push)
	forged := cloneReviewRecord(review)
	forged.Revision, forged.PR = 0, 117
	if _, err := records.Save(forged); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("create with provenance = %v, want invalid record", err)
	}
	if _, err := records.Load(forged.PR); !errors.Is(err, ErrReviewRecordMissing) {
		t.Fatalf("refused creation left a record: %v", err)
	}
	refuse(t, push, review)

	ordinary := cloneReviewRecord(push)
	ordinary.PR, ordinary.Revision, ordinary.PreservedFixRef = 118, 0, ""
	ordinary.Effects[1].State = ReviewEffectConfirmed
	ordinary = mustSave(t, records, ordinary)
	refuse(t, ordinary, reviewAfterPreservedPush(ordinary))

	push.Effects[1].State = ReviewEffectConfirmed
	push = mustSave(t, records, push)
	review = reviewAfterPreservedPush(push)
	changed := cloneReviewRecord(review)
	changed.MaxRounds--
	refuse(t, push, changed)
	changed = cloneReviewRecord(review)
	changed.ResumeFixes[0].Review.CommentID = "IC_other"
	refuse(t, push, changed)
	saved := mustSave(t, records, review)
	changed = cloneReviewRecord(saved)
	changed.ResumeFixes[0].AuthorLogin = "different-bot"
	refuse(t, saved, changed)
	changed = cloneReviewRecord(saved)
	changed.ResumeFixes = nil
	refuse(t, saved, changed)

	push = savedResumeReviewPush(t, records, saved, strings.Repeat("c", 40))
	push.Effects[1].State = ReviewEffectConfirmed
	push = mustSave(t, records, push)
	review = reviewAfterPreservedPush(push)
	changed = cloneReviewRecord(review)
	changed.ResumeFixes[0].ReviewBodySHA256 = strings.Repeat("e", 64)
	refuse(t, push, changed)
	changed = cloneReviewRecord(review)
	changed.ResumeFixes = nil
	refuse(t, push, changed)
	saved = mustSave(t, records, review)
	if got, err := records.Load(saved.PR); err != nil || !reflect.DeepEqual(got, saved) || len(got.ResumeFixes) != 2 {
		t.Fatalf("confirmed extension did not survive load: %+v, %v", got, err)
	}
}

func TestReviewResumeFixValidatesChain(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	push := savedResumeReviewPush(t, records, baseRecord(116), testSHA2)
	push.Effects[1].State = ReviewEffectConfirmed
	push = mustSave(t, records, push)
	review := mustSave(t, records, reviewAfterPreservedPush(push))
	push = savedResumeReviewPush(t, records, review, strings.Repeat("c", 40))
	review = reviewAfterPreservedPush(push)
	if err := validateReviewRecord(review, records.Repository()); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ReviewRecord){
		"missing first round": func(r *ReviewRecord) { r.ResumeFixes = r.ResumeFixes[1:] },
		"wrong head":          func(r *ReviewRecord) { r.HeadSHA = testSHA2 },
		"wrong round":         func(r *ReviewRecord) { r.ResumeFixes[1].Review.Round = 1 },
		"wrong budget":        func(r *ReviewRecord) { r.MaxRounds = 2 },
		"pending push":        func(r *ReviewRecord) { r.ResumeFixes[1].Push.State = ReviewEffectPending },
		"changed author":      func(r *ReviewRecord) { r.ResumeFixes[1].AuthorType = "Bot" },
		"missing author":      func(r *ReviewRecord) { r.ResumeFixes[0].AuthorLogin = "" },
		"repeated comment":    func(r *ReviewRecord) { r.ResumeFixes[1].Review.CommentID = "IC_1" },
		"cycle": func(r *ReviewRecord) {
			r.HeadSHA = testSHA1
			r.ResumeFixes[1].Push.Target = testSHA1
			r.ResumeFixes[1].Push.Key = "push:" + testSHA2 + ":" + testSHA1
		},
		"disconnected push": func(r *ReviewRecord) {
			r.ResumeFixes[1].Push.HeadSHA = strings.Repeat("f", 40)
			r.ResumeFixes[1].Push.Key = "push:" + r.ResumeFixes[1].Push.HeadSHA + ":" + r.HeadSHA
		},
		"current comment reuses prior ID": func(r *ReviewRecord) {
			r.Phase, r.Verdict = ReviewPhaseVerdict, approval()
			r.Effects = []ReviewEffect{{Key: fmt.Sprintf("df:v1:review:%064x", r.Round), Kind: ReviewEffectComment,
				State: ReviewEffectConfirmed, Round: r.Round, HeadSHA: r.HeadSHA, CommentID: "IC_1"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := cloneReviewRecord(review)
			change(&candidate)
			if err := validateReviewRecord(candidate, records.Repository()); err == nil {
				t.Fatal("invalid resume review provenance passed validation")
			}
		})
	}
}

func TestSaveDrainedReviewRequiresExactConfirmedFix(t *testing.T) {
	_, records := openRecords(t, t.TempDir(), "o", "r")
	push := baseRecord(116)
	push.Coverage, push.Interim = ReviewCoverageIntentsV1, true
	push.Phase, push.Verdict, push.FixSHA = ReviewPhasePush, requestChanges(), testSHA2
	push.Effects = []ReviewEffect{
		{Key: "df:v1:review:" + strings.Repeat("a", 64), Kind: ReviewEffectComment, State: ReviewEffectConfirmed,
			Round: 1, HeadSHA: push.HeadSHA, CommentID: "IC_1"},
		resumeFixEffect(push, ReviewEffectPending),
	}
	pending := mustSave(t, records, push)
	fixes := reviewAfterPreservedPush(pending).ResumeFixes
	if _, err := records.SaveDrainedReview(pending, fixes); !errors.Is(err, ErrReviewRecordInvalid) {
		t.Fatalf("pending push: %v", err)
	}
	push = cloneReviewRecord(pending)
	push.Effects[1].State = ReviewEffectConfirmed
	push = mustSave(t, records, push)
	if _, err := records.SaveDrainedReview(pending, fixes); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("stale push: %v", err)
	}
	for name, change := range map[string]func(*ReviewResumeFix){
		"changed comment": func(f *ReviewResumeFix) { f.Review.CommentID = "IC_other" },
		"changed push":    func(f *ReviewResumeFix) { f.Push.Target = testSHA1 },
		"missing viewer":  func(f *ReviewResumeFix) { f.AuthorLogin = "" },
	} {
		t.Run(name, func(t *testing.T) {
			fix := fixes[0]
			change(&fix)
			if _, err := records.SaveDrainedReview(push, []ReviewResumeFix{fix}); !errors.Is(err, ErrReviewRecordInvalid) {
				t.Fatalf("invalid proof: %v", err)
			}
		})
	}
	saved, err := records.SaveDrainedReview(push, fixes)
	if err != nil {
		t.Fatal(err)
	}
	fixes[0].Review.CommentID = "changed"
	if saved.ResumeFixes[0].Review.CommentID != "IC_1" || saved.HeadSHA != testSHA2 || saved.Round != 2 || saved.Revision != push.Revision+1 {
		t.Fatalf("saved review = %+v", saved)
	}
	if _, err := records.SaveDrainedReview(push, fixes); !errors.Is(err, ErrReviewRecordStale) {
		t.Fatalf("replayed transition: %v", err)
	}
}
