package delivery

import (
	"slices"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

// nextResumeReview opts a first preserved fix into publication only when the
// history proves the entire chain from round one. A landed fix can still be
// confirmed and reviewed under the ordinary gates without publication proof.
// Once a review owns a chain, every subsequent round must preserve it.
func nextResumeReview(in ResumeInput, rec store.ReviewRecord, reviewKey, id string) ([]store.ReviewResumeFix, error) {
	if rec.PreservedFixRef == "" || rec.Escalation != nil || rec.ResumeHandoff != nil ||
		rec.PreviousRepairedFix != nil || hasRecordedRepair(rec) ||
		rec.Round > 1 && len(rec.ResumeFixes) == 0 {
		return nil, nil
	}
	if len(rec.Effects) != 2 || rec.Effects[0] != (store.ReviewEffect{
		Key: reviewKey, Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed,
		Round: rec.Round, HeadSHA: rec.HeadSHA, CommentID: id,
	}) {
		return nil, resumeRefuse(ResumeRefusedRecord, "the landed preserved fix needs its exact confirmed request for changes")
	}
	push := rec.Effects[1]
	// recordHops has matched the push to the remote. The checkpoint may
	// consume this proof only after ResumeFixPush durably confirms the push.
	push.State = store.ReviewEffectConfirmed
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	body, err := recordedReviewBody(rec, m)
	if err != nil {
		return nil, resumeRefuse(ResumeRefusedRecord, "the previous review body cannot be reproduced")
	}
	viewer := in.Candidate.Evidence.Viewer
	extendsChain := len(rec.ResumeFixes) != 0
	rec.ResumeFixes = append(slices.Clone(rec.ResumeFixes), store.ReviewResumeFix{
		Review: rec.Effects[0], Push: push, ReviewBodySHA256: reviewBodyDigest(body),
		AuthorLogin: viewer.Login, AuthorType: viewer.Type,
	})
	if err := checkResumeReviewHistory(in, rec, ""); err != nil {
		if extendsChain {
			return nil, err
		}
		// reviewPublished has already checked the actionable comment. Extra
		// history can prevent opening a new chain without invalidating the
		// landed push. The caller still checks that its target is unreviewed.
		return nil, nil
	}
	return rec.ResumeFixes, nil
}

// checkResumeReviewHistory re-proves every predecessor by its exact identity
// and body. The durable chain establishes which reviews preceded this round,
// even if two comments share a creation second. Only the exact current
// review, independently proved by reviewPublished, can join that history.
func checkResumeReviewHistory(in ResumeInput, rec store.ReviewRecord, currentID string) error {
	h, viewer := in.History, in.Candidate.Evidence.Viewer
	allowed := make(map[string]bool, len(rec.ResumeFixes)+1)
	if currentID != "" {
		allowed[currentID] = true
	}
	for _, fix := range rec.ResumeFixes {
		if viewer != (github.PRActor{Login: fix.AuthorLogin, Type: fix.AuthorType}) {
			return resumeRefuse(ResumeRefusedAuthor, "the authenticated account changed since the preceding review")
		}
		e := fix.Review
		i := slices.IndexFunc(h.Comments, func(c github.PRComment) bool { return c.ID == e.CommentID })
		if i < 0 || reviewBodyDigest(h.Comments[i].Body) != fix.ReviewBodySHA256 {
			return resumeRefuse(ResumeRefusedUnsettled, "a preceding request for changes is missing or changed")
		}
		m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: e.HeadSHA, Round: e.Round, Kind: ReviewMarkerReview}
		key, keyErr := m.Key()
		id, err := FindReviewMarker(h, viewer, m, h.Comments[i].Body)
		if keyErr != nil || key != e.Key || err != nil || id != e.CommentID || allowed[id] {
			return resumeRefuse(ResumeRefusedUnsettled, "a preceding review marker, author or comment identity is ambiguous")
		}
		allowed[id] = true
	}
	return checkUnaccountedReviewComments(h, viewer, allowed)
}

func checkUnaccountedReviewComments(h github.PRHistory, viewer github.PRActor, allowed map[string]bool) error {
	title := strings.ToLower(legacyAutomatedPrefix)
	for _, c := range h.Comments {
		if allowed[c.ID] {
			continue
		}
		body := strings.ToLower(c.Body)
		if c.Edited && c.Author == viewer || strings.Contains(body, title) ||
			strings.Contains(body, reviewMarkerNamespace) || strings.Contains(body, reviewKeyPrefix) {
			return resumeRefuse(ResumeRefusedUnsettled, "the history contains an edited comment or unaccounted review or escalation")
		}
	}
	return nil
}
