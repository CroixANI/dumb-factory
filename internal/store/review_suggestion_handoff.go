package store

import (
	"errors"
	"reflect"
)

type ReviewSuggestionHandoff struct {
	Comment      ReviewEffectState `json:"comment"`
	CommentID    string            `json:"comment_id,omitempty"`
	Label        ReviewEffectState `json:"label,omitempty"`
	LabelEventID string            `json:"label_event_id,omitempty"`
}

func validateSuggestionHandoff(rec ReviewRecord) error {
	h := rec.SuggestionHandoff
	if h == nil {
		return nil
	}
	switch {
	case rec.Verdict == nil || rec.Verdict.Verdict != ReviewVerdictRequestChanges || len(rec.Verdict.Findings) == 0:
		return errors.New("a suggestion handoff needs a request for changes with findings")
	case rec.Phase != ReviewPhaseVerdict && rec.Phase != ReviewPhaseFix && rec.Phase != ReviewPhasePush:
		return errors.New("a suggestion handoff needs a stored verdict")
	case rec.LegacyPromotion != nil || rec.ResumedApproval || rec.UnheldReadyAt != nil:
		return errors.New("a suggestion handoff cannot carry a promotion")
	case !validHandoffEffect(h.Comment, h.CommentID):
		return errors.New("invalid suggestion handoff comment effect")
	case h.Label != "" && !validHandoffEffect(h.Label, h.LabelEventID) || h.Label == "" && h.LabelEventID != "":
		return errors.New("invalid suggestion handoff label effect")
	case (h.Label == ReviewEffectPending || h.Label == ReviewEffectConfirmed) && h.Comment != ReviewEffectConfirmed:
		return errors.New("the suggestion handoff comment must be confirmed before attaching the label")
	}
	return nil
}

func validHandoffEffect(state ReviewEffectState, id string) bool {
	switch state {
	case ReviewEffectAbsent, ReviewEffectPending:
		return id == ""
	case ReviewEffectConfirmed:
		return id != "" && len(id) <= maxReviewTokenBytes && validReviewToken(id)
	}
	return false
}

func checkSuggestionHandoffTransition(prev, next ReviewRecord) error {
	before, after := prev.SuggestionHandoff, next.SuggestionHandoff
	if after == nil {
		return errors.New("a suggestion handoff cannot be removed")
	}
	if before == nil {
		if after.Comment != ReviewEffectAbsent || after.Label != "" && after.Label != ReviewEffectAbsent {
			return errors.New("a suggestion handoff must start with undispatched effects")
		}
		if prev.Escalation == nil {
			next.Escalation = nil
		}
	} else if !handoffEffectTransition(before.Comment, before.CommentID, after.Comment, after.CommentID) ||
		!handoffEffectTransition(before.Label, before.LabelEventID, after.Label, after.LabelEventID) {
		return errors.New("a suggestion handoff effect cannot be repeated or replaced")
	}
	prev.SuggestionHandoff, next.SuggestionHandoff = nil, nil
	next.UpdatedAt = prev.UpdatedAt
	if !reflect.DeepEqual(prev, next) {
		return errors.New("a suggestion handoff must keep the original review and its effects")
	}
	return nil
}

func handoffEffectTransition(from ReviewEffectState, fromID string, to ReviewEffectState, toID string) bool {
	return from == to && fromID == toID ||
		from == ReviewEffectAbsent && to == ReviewEffectPending ||
		from == ReviewEffectPending && to == ReviewEffectConfirmed
}
