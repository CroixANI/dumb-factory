package store

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"dumb-factory/internal/runner"
)

func (rec ReviewRecord) RecordedPreservedHandoff() bool {
	b := rec.ResumeHandoff
	if b == nil || b.LegacyFix != nil || b.LandedFix == nil || !b.LandedFix.Preserved ||
		rec.PreviousRepairedFix != nil || !rec.ReconciliationCandidate() {
		return false
	}
	l := b.LandedFix
	return l.AuthorLogin != "" && len(l.AuthorLogin) <= maxReviewTokenBytes && validReviewToken(l.AuthorLogin) &&
		l.AuthorType != "" && len(l.AuthorType) <= maxReviewTokenBytes && validReviewToken(l.AuthorType)
}

func (rec ReviewRecord) HasRecordedHandoffApprovalIntent() bool {
	return rec.hasRecordedHandoffReviewIntent() && rec.Verdict.Verdict == ReviewVerdictApprove
}

func (rec ReviewRecord) hasRecordedHandoffReviewIntent() bool {
	if !rec.RecordedPreservedHandoff() || rec.Phase != ReviewPhaseVerdict || rec.Verdict == nil ||
		len(rec.Effects) != 1 {
		return false
	}
	b, e := rec.ResumeHandoff, rec.Effects[0]
	return validResumeReviewComment(e, rec.HeadSHA, rec.Round) &&
		e.CommentID != b.LandedFix.ReviewCommentID && e.CommentID != b.EscalationCommentID && e.CommentID != b.LabelEventID
}

func (rec ReviewRecord) HasLegacyApprovalIntent() bool {
	return rec.hasLegacyReviewIntent() && rec.Verdict.Verdict == ReviewVerdictApprove
}

func (rec ReviewRecord) hasLegacyReviewIntent() bool {
	b := rec.ResumeHandoff
	if b == nil || b.LegacyFix == nil || b.LandedFix == nil || !b.LandedFix.Preserved ||
		rec.Coverage != ReviewCoverageNone || rec.Phase != ReviewPhaseVerdict || rec.Verdict == nil ||
		len(rec.Effects) != 1 {
		return false
	}
	e := rec.Effects[0]
	return validResumeReviewComment(e, rec.HeadSHA, rec.Round) &&
		e.CommentID != b.LegacyFix.ReviewCommentID && e.CommentID != b.EscalationCommentID
}

func (rec ReviewRecord) HasHeldSuggestionIntent() bool {
	if (!rec.hasLegacyReviewIntent() && !rec.hasRecordedHandoffReviewIntent()) ||
		rec.Verdict.Verdict != ReviewVerdictRequestChanges || len(rec.Verdict.Findings) == 0 {
		return false
	}
	for _, finding := range rec.Verdict.Findings {
		if !runner.IsSuggestionSeverity(finding.Severity) {
			return false
		}
	}
	return true
}

func (rec ReviewRecord) hasHeldReviewIntent() bool {
	return rec.HasLegacyApprovalIntent() || rec.HasRecordedHandoffApprovalIntent() || rec.HasHeldSuggestionIntent() ||
		rec.HasStoppedReviewIntent()
}

func validateResumeReview(rec ReviewRecord) error {
	if len(rec.ResumeFixes) == 0 {
		return nil
	}
	if len(rec.ResumeFixes) != rec.Round-1 || rec.PreviousRepairedFix != nil || rec.ResumeHandoff != nil || rec.Escalation != nil {
		return errors.New("invalid resume review provenance")
	}
	first := rec.ResumeFixes[0]
	tip := first.Review.HeadSHA
	heads := map[string]bool{tip: true}
	ids := make(map[string]bool, len(rec.ResumeFixes))
	for i, fix := range rec.ResumeFixes {
		round := i + 1
		r, p := fix.Review, fix.Push
		if !validResumeReviewComment(r, tip, round) || r.State != ReviewEffectConfirmed || ids[r.CommentID] ||
			p != (ReviewEffect{Key: "push:" + tip + ":" + p.Target, Kind: ReviewEffectPush, State: ReviewEffectConfirmed,
				Round: round, HeadSHA: tip, Target: p.Target}) ||
			!validReviewSHA(tip) || !validReviewSHA(p.Target) || heads[p.Target] ||
			len(fix.ReviewBodySHA256) != 64 || !validReviewSHA(fix.ReviewBodySHA256) ||
			fix.AuthorLogin == "" || !validReviewToken(fix.AuthorLogin) || len(fix.AuthorLogin) > maxReviewTokenBytes ||
			fix.AuthorType == "" || !validReviewToken(fix.AuthorType) || len(fix.AuthorType) > maxReviewTokenBytes ||
			fix.AuthorLogin != first.AuthorLogin || fix.AuthorType != first.AuthorType {
			return errors.New("resume review needs a continuous chain of confirmed comments and Developer pushes")
		}
		heads[p.Target], ids[r.CommentID] = true, true
		tip = p.Target
	}
	if tip != rec.HeadSHA || heads[rec.FixSHA] {
		return errors.New("resume review head or fix does not extend its landed chain")
	}
	if rec.Phase == ReviewPhaseReview && len(rec.Effects) == 0 {
		return nil
	}
	if len(rec.Effects) == 0 || !validResumeReviewComment(rec.Effects[0], tip, rec.Round) || ids[rec.Effects[0].CommentID] {
		return errors.New("resume review verdict needs its own comment intent")
	}
	switch rec.Phase {
	case ReviewPhaseVerdict:
		if len(rec.Effects) == 1 {
			return nil
		}
	case ReviewPhaseFix:
		if len(rec.Effects) == 1 && rec.Effects[0].State == ReviewEffectConfirmed {
			return nil
		}
	case ReviewPhasePush:
		if len(rec.Effects) == 2 && rec.Effects[0].State == ReviewEffectConfirmed && rec.PreservedFixRef != "" {
			return nil
		}
	}
	return errors.New("unexpected effects in the resume-owned review phase")
}

func validResumeReviewComment(e ReviewEffect, head string, round int) bool {
	digest, ok := strings.CutPrefix(e.Key, "df:v1:review:")
	return ok && len(digest) == 64 && validReviewSHA(digest) &&
		e.Kind == ReviewEffectComment && e.HeadSHA == head && e.Round == round && e.Target == "" &&
		(e.State != ReviewEffectConfirmed || e.CommentID != "" && len(e.CommentID) <= maxReviewTokenBytes && validReviewToken(e.CommentID))
}

func checkResumeReviewTransition(prev, next ReviewRecord) error {
	if len(prev.ResumeFixes) == 0 && len(next.ResumeFixes) == 0 {
		return nil
	}
	if next.MaxRounds != prev.MaxRounds {
		return errors.New("the recorded resume review budget cannot change")
	}
	if next.Round != prev.Round {
		if next.Round != prev.Round+1 || prev.Phase != ReviewPhasePush || next.Phase != ReviewPhaseReview ||
			prev.PreservedFixRef == "" || prev.PreviousRepairedFix != nil || prev.ResumeHandoff != nil || prev.Escalation != nil ||
			!prev.ReconciliationCandidate() || !next.ReconciliationCandidate() ||
			len(prev.Effects) != 2 || len(next.ResumeFixes) != len(prev.ResumeFixes)+1 ||
			!slices.Equal(prev.ResumeFixes, next.ResumeFixes[:len(prev.ResumeFixes)]) {
			return errors.New("resume review provenance can only extend a confirmed preserved fix")
		}
		last := next.ResumeFixes[len(prev.ResumeFixes)]
		if last.Review != prev.Effects[0] || last.Push != resumeFixEffect(prev, ReviewEffectConfirmed) || last.Push != prev.Effects[1] {
			return errors.New("resume review provenance must carry the exact confirmed comment and push")
		}
		return nil
	}
	if !slices.Equal(prev.ResumeFixes, next.ResumeFixes) {
		return errors.New("resume review provenance cannot change within the round")
	}
	switch prev.Phase {
	case ReviewPhaseReview:
		if next.Phase == ReviewPhaseReview ||
			next.Phase == ReviewPhaseVerdict && next.ReconciliationCandidate() && next.Effects[0].State == ReviewEffectAbsent {
			return nil
		}
	case ReviewPhaseVerdict:
		if sameReviewVerdict(prev.Verdict, next.Verdict) && (next.Phase == ReviewPhaseVerdict || next.Phase == ReviewPhaseFix) &&
			(prev.Effects[0].State != ReviewEffectPending || next.Effects[0].State != ReviewEffectAbsent) {
			return nil
		}
	case ReviewPhaseFix:
		if sameReviewVerdict(prev.Verdict, next.Verdict) && (next.Phase == ReviewPhaseFix || next.Phase == ReviewPhasePush) {
			return nil
		}
	case ReviewPhasePush:
		if next.Phase == ReviewPhasePush && sameReviewVerdict(prev.Verdict, next.Verdict) {
			return nil
		}
	}
	return errors.New("invalid transition of a resume-owned review or its comment")
}

func (r *ReviewRecords) SaveDrainedReview(want ReviewRecord, fixes []ReviewResumeFix) (ReviewRecord, error) {
	end, err := r.begin(want.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	defer end()
	rec, err := r.load(want.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	if !reflect.DeepEqual(rec, want) {
		return ReviewRecord{}, ErrReviewRecordStale
	}
	if !rec.Interim || !rec.ReconciliationCandidate() || rec.Phase != ReviewPhasePush ||
		rec.PreservedFixRef != "" || rec.Escalation != nil || rec.ResumeHandoff != nil ||
		rec.PreviousRepairedFix != nil || len(rec.ResumeFixes) != 0 ||
		len(fixes) != rec.Round || len(rec.Effects) != 2 {
		return ReviewRecord{}, ErrReviewRecordInvalid
	}
	last := fixes[len(fixes)-1]
	if last.Review != rec.Effects[0] || last.Push != rec.Effects[1] || last.Push != resumeFixEffect(rec, ReviewEffectConfirmed) {
		return ReviewRecord{}, ErrReviewRecordInvalid
	}
	rec.Round++
	rec.Phase, rec.HeadSHA, rec.FixSHA = ReviewPhaseReview, rec.FixSHA, ""
	rec.Verdict, rec.Effects, rec.ResumeFixes = nil, nil, slices.Clone(fixes)
	rec.UpdatedAt = r.now().UTC()
	if err := validateReviewRecord(rec, r.lock.repo); err != nil {
		return ReviewRecord{}, fmt.Errorf("%w: %w", ErrReviewRecordInvalid, err)
	}
	return r.persist(rec, r.write)
}
