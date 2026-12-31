package delivery

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

type resumeSuggestionLabelWriter interface {
	AddPRLabelIf(context.Context, string, string, string, func(context.Context) error) error
}

func suggestionHandoffRefusal() error {
	return resumeRefuse(ResumeRefusedHandoff, string(suggestionOnlyVerdict))
}

func suggestionHandoffComment(rec store.ReviewRecord) (ReviewMarker, string, error) {
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: reviewMarkerSuggestion}
	body, err := MarkReviewBody(escalationNote(rec.Round, rec.MaxRounds, suggestionOnlyVerdict), m)
	return m, body, err
}

func suggestionHandoffEvidence(in ResumeInput) (ResumeInput, string, string, error) {
	rec, ev := in.Record, in.Candidate.Evidence
	h := rec.SuggestionHandoff
	if h == nil {
		return in, "", "", nil
	}
	if err := handoffContext(HandoffInput{Candidate: in.Candidate, History: in.History}); err != nil {
		return ResumeInput{}, "", "", err
	}
	m, body, err := suggestionHandoffComment(rec)
	if err != nil {
		return ResumeInput{}, "", "", err
	}
	id, err := FindReviewMarker(in.History, ev.Viewer, m, body)
	switch {
	case h.Comment == store.ReviewEffectAbsent && errors.Is(err, ErrReviewMarkerAbsent):
	case err != nil || h.Comment == store.ReviewEffectAbsent ||
		h.Comment == store.ReviewEffectConfirmed && id != h.CommentID:
		return ResumeInput{}, "", "", resumeRefuse(ResumeRefusedUnsettled, "the suggestion handoff comment is unconfirmed or changed")
	}
	eventID, err := suggestionLabelReadback(&in, h, id)
	if err != nil {
		return ResumeInput{}, "", "", err
	}
	if id != "" {
		in.History.Comments = slices.DeleteFunc(slices.Clone(in.History.Comments), func(c github.PRComment) bool { return c.ID == id })
	}
	in.Record.SuggestionHandoff = nil
	if rec.Escalation != nil && rec.Escalation.Reason == string(suggestionOnlyVerdict) {
		in.Record.Escalation = nil
	}
	return in, id, eventID, nil
}

func suggestionLabelReadback(in *ResumeInput, h *store.ReviewSuggestionHandoff, commentID string) (string, error) {
	ev := &in.Candidate.Evidence
	hasLabel := ev.HasLabel(automationStoppedLabel)
	switch h.Label {
	case "":
		if hasLabel {
			return "", nil
		}
	case store.ReviewEffectAbsent:
		if !hasLabel {
			return "", nil
		}
	case store.ReviewEffectPending, store.ReviewEffectConfirmed:
		events := in.History.LabelEvents
		comment := slices.IndexFunc(in.History.Comments, func(c github.PRComment) bool { return c.ID == commentID })
		if !hasLabel || comment < 0 {
			break
		}
		for i := len(events) - 1; i >= 0; i-- {
			e := events[i]
			if !strings.EqualFold(e.Label, automationStoppedLabel) {
				continue
			}
			if e.Removed || e.Actor != ev.Viewer || e.CreatedAt.Before(in.History.Comments[comment].CreatedAt) ||
				h.LabelEventID != "" && e.ID != h.LabelEventID {
				break
			}
			in.History.LabelEvents = slices.Delete(slices.Clone(events), i, i+1)
			ev.Labels = slices.DeleteFunc(slices.Clone(ev.Labels), func(label string) bool { return strings.EqualFold(label, automationStoppedLabel) })
			return e.ID, nil
		}
	}
	return "", resumeRefuse(ResumeRefusedUnsettled, "the suggestion handoff label is unconfirmed or changed")
}

func (a *ResumeEvidenceAuthorizer) handoffSuggestions(ctx context.Context, az ResumeAuthorization) error {
	if err := a.owns(az); err != nil {
		return err
	}
	records, ok := a.records.(ResumeRecordStore)
	commenter, canComment := a.gh.(resumeReviewCommentWriter)
	labeler, canLabel := a.gh.(resumeSuggestionLabelWriter)
	if !ok || !canComment || !canLabel {
		return unsupported("the host cannot record and deliver the suggestion handoff")
	}
	rec := az.Record
	if rec.SuggestionHandoff == nil {
		var err error
		if rec, err = a.beginSuggestionHandoff(ctx, az, records); err != nil {
			return err
		}
	}
	traceFrom(ctx).recordedRound(rec, az.commentLinks)
	rec, err := a.confirmSuggestionComment(ctx, az.PRURL, rec, records, commenter)
	if err != nil {
		return err
	}
	if rec.SuggestionHandoff.Label != "" {
		if err := a.confirmSuggestionLabel(ctx, az.PRURL, rec, records, labeler); err != nil {
			return err
		}
	}
	return suggestionHandoffRefusal()
}

func (a *ResumeEvidenceAuthorizer) beginSuggestionHandoff(ctx context.Context, az ResumeAuthorization, records ResumeRecordStore) (store.ReviewRecord, error) {
	fresh, err := a.Authorize(ctx)
	if err != nil {
		return store.ReviewRecord{}, err
	}
	rec := az.Record
	if az.Decision.Action != ResumeActionHandoff || !sameResumeStep(az.Decision, fresh.Decision) ||
		!reflect.DeepEqual(rec, fresh.Record) || pendingResumeComment(fresh) {
		return store.ReviewRecord{}, ErrResumeRecordChanged
	}
	if rec.Revision == 0 {
		fresh.Decision.Action = ResumeActionFix
		cp, err := newLegacyFixCheckpoint(records, fresh, a.Revalidate, a.target.PR)
		if err != nil {
			return store.ReviewRecord{}, err
		}
		rec = *cp.create
	}
	rec.SuggestionHandoff = &store.ReviewSuggestionHandoff{Comment: store.ReviewEffectAbsent, Label: store.ReviewEffectAbsent}
	if proof := az.Decision.Handoff; proof != nil && proof.Label == automationStoppedLabel {
		rec.SuggestionHandoff.Label = ""
	}
	if rec.Escalation == nil && rec.ResumeHandoff == nil && rec.PreviousRepairedFix == nil && len(rec.ResumeFixes) == 0 {
		rec.Escalation = &store.ReviewEscalation{Kind: store.ReviewEscalationHandoff, Reason: string(suggestionOnlyVerdict)}
	}
	return records.Save(rec)
}

func (a *ResumeEvidenceAuthorizer) confirmSuggestionComment(ctx context.Context, prURL string, rec store.ReviewRecord,
	records ResumeRecordStore, writer resumeReviewCommentWriter,
) (store.ReviewRecord, error) {
	if rec.SuggestionHandoff.Comment == store.ReviewEffectConfirmed {
		return rec, nil
	}
	fresh, err := a.suggestionHandoffRead(ctx, rec)
	if err != nil {
		return store.ReviewRecord{}, err
	}
	if rec.SuggestionHandoff.Comment == store.ReviewEffectAbsent {
		_, body, err := suggestionHandoffComment(rec)
		if err != nil {
			return store.ReviewRecord{}, err
		}
		rec.SuggestionHandoff.Comment = store.ReviewEffectPending
		rec, err = records.Save(rec)
		if err != nil {
			return store.ReviewRecord{}, err
		}
		if err := ctx.Err(); err != nil {
			return store.ReviewRecord{}, err
		}
		postCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
		postErr := writer.PostPRCommentOnce(postCtx, a.target.Repo, prURL, body)
		cancel()
		fresh, err = a.suggestionHandoffRead(ctx, rec)
		if err != nil {
			return store.ReviewRecord{}, errors.Join(postErr, err)
		}
	}
	rec.SuggestionHandoff.Comment, rec.SuggestionHandoff.CommentID = store.ReviewEffectConfirmed, fresh.suggestionCommentID
	return records.Save(rec)
}

func (a *ResumeEvidenceAuthorizer) confirmSuggestionLabel(ctx context.Context, prURL string, rec store.ReviewRecord,
	records ResumeRecordStore, writer resumeSuggestionLabelWriter,
) error {
	var labelErr error
	if rec.SuggestionHandoff.Label == store.ReviewEffectAbsent {
		labelCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
		var pending store.ReviewRecord
		labelErr = writer.AddPRLabelIf(labelCtx, a.target.Repo, prURL, automationStoppedLabel, func(ctx context.Context) error {
			if _, err := a.suggestionHandoffRead(ctx, rec); err != nil {
				return err
			}
			rec.SuggestionHandoff.Label = store.ReviewEffectPending
			var err error
			pending, err = records.Save(rec)
			return err
		})
		cancel()
		if pending.Revision == 0 {
			return errors.Join(ErrResumeRecordChanged, labelErr)
		}
		rec = pending
	}
	fresh, err := a.suggestionHandoffRead(ctx, rec)
	if err != nil {
		return errors.Join(labelErr, err)
	}
	rec.SuggestionHandoff.Label, rec.SuggestionHandoff.LabelEventID = store.ReviewEffectConfirmed, fresh.suggestionLabelEventID
	_, err = records.Save(rec)
	return err
}

func (a *ResumeEvidenceAuthorizer) suggestionHandoffRead(ctx context.Context, rec store.ReviewRecord) (ResumeDecision, error) {
	fresh, err := a.Authorize(ctx)
	if err != nil {
		return ResumeDecision{}, err
	}
	if fresh.Decision.Action != ResumeActionHandoff || !reflect.DeepEqual(rec, fresh.Record) {
		return ResumeDecision{}, ErrResumeRecordChanged
	}
	return fresh.Decision, nil
}
