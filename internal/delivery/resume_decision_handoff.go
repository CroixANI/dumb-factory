package delivery

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func resumeHandoffProof(in ResumeInput, label string, rec *store.ReviewRecord) (HandoffProof, error) {
	c, h, proofRecord := in.Candidate, in.History, rec
	if rec != nil {
		b := rec.ResumeHandoff
		if b != nil && b.LandedFix != nil {
			return proveLandedResumeHandoff(in, label, *rec)
		}
		if b != nil && !hasRecordedRepair(*rec) && !stoppedReviewIntent(*rec) && !technicalHandoffFix(*rec, b.EscalationCommentID) {
			return HandoffProof{}, resumeRefuse(ResumeRefusedRecord, "the record does not hold the original technical handoff and its exact resume fix intent")
		}
		switch {
		case !strings.EqualFold(rec.HeadSHA, c.Head):
			var err error
			if c, h, proofRecord, err = escalationHead(in, *rec); err != nil {
				return HandoffProof{}, err
			}
		case b != nil && rec.Phase == store.ReviewPhasePush:
			original := *rec
			original.Effects = rec.Effects[:len(rec.Effects)-1]
			proofRecord = &original
		}
	}
	return proveResumeHandoff(HandoffInput{Candidate: c, History: h, Label: label, ConfiguredMaxRounds: in.ConfiguredMaxRounds, Record: proofRecord})
}

func proveResumeHandoff(in HandoffInput) (HandoffProof, error) {
	p, err := ProveTechnicalHandoff(in)
	if err != nil {
		return HandoffProof{}, &ResumeRefusal{Code: ResumeRefusedHandoff, Detail: "the hold label is not proven to be the automatic technical handoff", Err: err}
	}
	return p, nil
}

func proveLandedResumeHandoff(in ResumeInput, label string, rec store.ReviewRecord) (HandoffProof, error) {
	b := rec.ResumeHandoff
	landed := b.LandedFix
	if rec.HeadSHA != landed.FixSHA || !strings.EqualFold(in.Candidate.Head, landed.FixSHA) {
		return HandoffProof{}, resumeRefuse(ResumeRefusedForeign, "the current head is not the landed resume fix")
	}
	if rec.RecordedPreservedHandoff() &&
		in.Candidate.Evidence.Viewer != (github.PRActor{Login: landed.AuthorLogin, Type: landed.AuthorType}) {
		return HandoffProof{}, resumeRefuse(ResumeRefusedAuthor, "the authenticated account changed since the preserved fix landed")
	}
	original, c, h := rec, in.Candidate, in.History
	original.HeadSHA, original.Round = landed.ReviewedSHA, rec.Round-1
	original.Escalation = &store.ReviewEscalation{Kind: store.ReviewEscalationTechnical, Reason: landed.EscalationReason}
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: original.HeadSHA, Round: original.Round, Kind: ReviewMarkerReview}
	escalationMarker := m
	escalationMarker.Kind = ReviewMarkerEscalation
	key, err := escalationMarker.Key()
	if err != nil {
		return HandoffProof{}, resumeRefuse(ResumeRefusedRecord, "the carried escalation identity is invalid")
	}
	original.Effects = []store.ReviewEffect{
		{Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed, Round: original.Round, HeadSHA: original.HeadSHA, CommentID: b.EscalationCommentID},
		{Key: labelKey(original.HeadSHA, automationStoppedLabel), Kind: store.ReviewEffectLabel, State: store.ReviewEffectConfirmed,
			Round: original.Round, HeadSHA: original.HeadSHA, Target: automationStoppedLabel},
	}
	c.Head, c.Evidence.HeadSHA, c.Claim.HeadSHA, h.HeadSHA = original.HeadSHA, original.HeadSHA, original.HeadSHA, original.HeadSHA
	proofHistory := h
	if landed.EscalationReason == string(reviewerFailed) {
		if proofHistory, err = withoutHeldReview(h, landed.ReviewCommentID, b.LabelEventID); err != nil {
			return HandoffProof{}, err
		}
	}
	p, err := proveResumeHandoff(HandoffInput{Candidate: c, History: proofHistory, Label: label, Record: &original})
	if err != nil {
		return HandoffProof{}, err
	}
	viewer := c.Evidence.Viewer
	for _, comment := range h.Comments {
		if comment.ID != landed.ReviewCommentID {
			continue
		}
		id, err := FindReviewMarker(h, viewer, m, comment.Body)
		if err == nil && id == comment.ID && reviewBodyDigest(comment.Body) == landed.ReviewBodySHA256 &&
			!reviewShown(h, rec.Repository, rec.PR, original.HeadSHA, id) && !supersededReview(h, viewer, id) &&
			!competingEscalation(h, viewer, original.Round, p.EscalationCommentID) {
			return p, nil
		}
		break
	}
	return HandoffProof{}, resumeRefuse(ResumeRefusedUnsettled, "the original request for changes or its escalation is missing, changed or superseded")
}

func reviewBodyDigest(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }

func technicalHandoffFix(rec store.ReviewRecord, escalationID string) bool {
	if rec.Verdict == nil || rec.Verdict.Verdict != store.ReviewVerdictRequestChanges ||
		rec.Escalation == nil || escalationID == "" ||
		rec.ResumeHandoff != nil && rec.Phase == store.ReviewPhaseVerdict && !stoppedReviewIntent(rec) {
		return false
	}
	switch rec.Phase {
	case store.ReviewPhaseVerdict, store.ReviewPhaseFix:
		if len(rec.Effects) != 3 || rec.FixSHA != "" {
			return false
		}
	case store.ReviewPhasePush:
		if len(rec.Effects) != 4 || !git.IsCommitID(rec.FixSHA) || rec.FixSHA == rec.HeadSHA {
			return false
		}
		push := rec.Effects[3]
		if push.State != store.ReviewEffectPending && push.State != store.ReviewEffectConfirmed && !unsentPreservedFix(rec) ||
			push != (store.ReviewEffect{Key: pushKey(rec.HeadSHA, rec.FixSHA), Kind: store.ReviewEffectPush,
				State: push.State, Round: rec.Round, HeadSHA: rec.HeadSHA, Target: rec.FixSHA}) {
			return false
		}
	default:
		return false
	}
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	reviewKey, err := m.Key()
	if err != nil {
		return false
	}
	reviewID := rec.Effects[0].CommentID
	return reviewID != "" && reviewID != escalationID &&
		rec.Effects[0] == (store.ReviewEffect{Key: reviewKey, Kind: store.ReviewEffectComment,
			State: store.ReviewEffectConfirmed, Round: rec.Round, HeadSHA: rec.HeadSHA, CommentID: reviewID}) &&
		technicalStopEffects(rec, escalationID, rec.Effects[1], rec.Effects[2])
}

func technicalStopEffects(rec store.ReviewRecord, id string, escalation, label store.ReviewEffect) bool {
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerEscalation}
	key, err := m.Key()
	return err == nil && escalation == (store.ReviewEffect{Key: key, Kind: store.ReviewEffectComment,
		State: store.ReviewEffectConfirmed, Round: rec.Round, HeadSHA: rec.HeadSHA, CommentID: id}) &&
		label == (store.ReviewEffect{Key: labelKey(rec.HeadSHA, automationStoppedLabel), Kind: store.ReviewEffectLabel,
			State: store.ReviewEffectConfirmed, Round: rec.Round, HeadSHA: rec.HeadSHA, Target: automationStoppedLabel})
}

func escalationHead(in ResumeInput, rec store.ReviewRecord) (ResumeCandidate, github.PRHistory, *store.ReviewRecord, error) {
	moved, _, err := recordHops(rec, strings.ToLower(in.Candidate.Evidence.HeadSHA))
	if err != nil {
		return ResumeCandidate{}, github.PRHistory{}, nil, err
	}
	if len(moved) == 0 {
		return ResumeCandidate{}, github.PRHistory{}, nil, resumeRefuse(ResumeRefusedForeign, "the remote head is not the head of the record and no recorded push leads to it")
	}
	c, h, orig := in.Candidate, in.History, rec.HeadSHA
	c.Head, c.Evidence.HeadSHA, c.Claim.HeadSHA, h.HeadSHA = orig, orig, orig, orig
	rec.Effects = slices.DeleteFunc(slices.Clone(rec.Effects), func(e store.ReviewEffect) bool {
		return slices.ContainsFunc(moved, func(m resumeHop) bool { return m.key == e.Key })
	})
	return c, h, &rec, nil
}
