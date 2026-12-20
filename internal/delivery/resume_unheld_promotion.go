package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

type unheldPromotionStore interface {
	ResumeRecordReader
	DispatchUnheldReady(context.Context, store.ReviewRecord, func() error, func()) (store.ReviewRecord, error)
	RetireUnheldReady(context.Context, store.ReviewRecord, func() error) error
}

// PromoteUnheld completes one explicit promotion with a durably confirmed
// resume-owned approval. With an existing Ready intent, it only reads and can
// retire the record. The caller must exclusively admit this PR for resume.
func (a *ResumeEvidenceAuthorizer) PromoteUnheld(ctx context.Context) error {
	records, ok := a.records.(unheldPromotionStore)
	if !ok {
		return unsupported("the record store cannot guard unheld promotion")
	}
	gh, ok := a.gh.(promotionGitHub)
	if !ok {
		return unsupported("the GitHub client cannot complete promotion")
	}
	read := func(load func(int) (store.ReviewRecord, error)) (resumeSnapshot, error) {
		return a.readUnheldPromotion(ctx, load, gh.FetchPRPromotionClosingEvidence)
	}
	snap, err := read(records.Load)
	if err != nil {
		return err
	}
	rec := snap.record
	var current resumeSnapshot
	var writeErr error
	revalidate := func() error {
		// During either guard the store already holds and has compared rec.
		fresh, readErr := read(func(int) (store.ReviewRecord, error) { return rec, nil })
		current = fresh
		return readErr
	}
	if rec.UnheldReadyAt == nil {
		rec, err = records.DispatchUnheldReady(ctx, rec, revalidate, func() {
			writeCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
			defer cancel()
			writeErr = gh.ReadyPR(writeCtx, a.target.Repo, current.ev.URL)
		})
		if err != nil {
			return err
		}
	}
	if err := records.RetireUnheldReady(ctx, rec, revalidate); err != nil {
		return errors.Join(err, writeErr)
	}
	return nil
}

func (a *ResumeEvidenceAuthorizer) readUnheldPromotion(ctx context.Context, load func(int) (store.ReviewRecord, error), closeRead resumeClosingRead) (resumeSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return resumeSnapshot{}, err
	}
	if !reviewEnabled(a.cfg) {
		return resumeSnapshot{}, resumeRefuse(ResumeRefusedReviewer, "no reviewer is configured")
	}
	readCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
	defer cancel()
	snap, err := a.snapshot(readCtx, load, closeRead)
	if err != nil {
		return resumeSnapshot{}, err
	}
	if err := a.checkBinding(snap); err != nil {
		return resumeSnapshot{}, err
	}
	if err := proveUnheldPromotion(snap.input(a.target, a.cfg.Reviewer.EffectiveMaxRounds()), snap.promotionEvents); err != nil {
		return resumeSnapshot{}, err
	}
	if err := readCtx.Err(); err != nil {
		return resumeSnapshot{}, err
	}
	return snap, a.bind(snap)
}

func proveUnheldPromotion(in ResumeInput, events []github.PRPromotionEvent) error {
	rec := in.Record
	if in.RecordErr != nil {
		return fmt.Errorf("load the unheld promotion record: %w", in.RecordErr)
	}
	if rec.Revision == 0 || !rec.HasConfirmedUnheldApproval() {
		return unsupported("unheld promotion requires an exact durably confirmed approval with resume provenance")
	}
	if rec.HeadSHA != in.Candidate.Head {
		return resumeRefuse(ResumeRefusedHeadChanged, "the current head is not the recorded approval head")
	}
	if rec.Round > min(rec.MaxRounds, in.ConfiguredMaxRounds) {
		return resumeRefuse(ResumeRefusedRounds, "the approved round exceeds the current round budget")
	}
	if !promotionLabelsMatch(in.History.LabelEvents, events) {
		return resumeRefuse(ResumeRefusedEvidence, "promotion timeline and label history disagree")
	}
	approvalID := rec.Effects[len(rec.Effects)-1].CommentID
	allowed := map[string]bool{approvalID: true}
	for _, f := range rec.ResumeFixes {
		allowed[f.Review.CommentID] = true
	}
	for _, e := range rec.Effects[:len(rec.Effects)-1] {
		if e.Kind == store.ReviewEffectComment {
			allowed[e.CommentID] = true
		}
	}
	floor, approvalAt, err := unheldApprovalTimes(in, allowed, approvalID)
	if err != nil {
		return err
	}
	requested, err := unheldPromotionEvents(in, events, floor, approvalAt)
	if err != nil {
		return err
	}
	if rec.UnheldReadyAt != nil {
		if err := checkPromotedEligibility(in.Candidate, requested); err != nil {
			return err
		}
		// For read-only completion, re-run the original approval proof on
		// a copy after separately proving the real Ready state and timeline.
		in.Candidate.Evidence.Draft = true
		in.Candidate.Evidence.ReviewRequests = nil
		in.Record.UnheldReadyAt = nil
	}
	if err := resumeGates(in.Candidate, ""); err != nil {
		return err
	}
	d, err := DecideResume(in)
	if err != nil {
		return err
	}
	if d.Action != ResumeActionPromote || d.Legacy || d.Handoff != nil || d.reviewCommentID != approvalID {
		return resumeRefuse(ResumeRefusedUnsettled, "the current unheld approval could not be re-proven")
	}
	return nil
}

// Use server times for the horizon of the approval and its proven predecessors.
// The decision still checks their exact identities, bodies and repair or fix chain.
func unheldApprovalTimes(in ResumeInput, allowed map[string]bool, approvalID string) (time.Time, time.Time, error) {
	var floor, at time.Time
	for _, c := range in.History.Comments {
		if !allowed[c.ID] {
			continue
		}
		if floor.IsZero() || c.CreatedAt.Before(floor) {
			floor = c.CreatedAt
		}
		if c.ID == approvalID {
			at = c.CreatedAt
		}
	}
	if at.IsZero() {
		return floor, at, resumeRefuse(ResumeRefusedUnsettled, "the confirmed approval comment is missing")
	}
	for _, c := range in.History.Comments {
		if !allowed[c.ID] && (!c.CreatedAt.Before(floor) || c.Edited && !c.LastEditedAt.Before(floor)) {
			return floor, at, resumeRefuse(ResumeRefusedUnsettled, "a comment or edit intervened in the approval history")
		}
	}
	return floor, at, checkUnaccountedReviewComments(in.History, in.Candidate.Evidence.Viewer, allowed)
}

func unheldPromotionEvents(in ResumeInput, events []github.PRPromotionEvent, floor, approvalAt time.Time) (bool, error) {
	rec, ev := in.Record, in.Candidate.Evidence
	var ready, requested bool
	intervened := func() error {
		return resumeRefuse(ResumeRefusedUnsettled, "the timeline shows an intervening label, review or state change")
	}
	for _, e := range events {
		switch e.Type {
		case "ReadyForReviewEvent":
			if rec.UnheldReadyAt == nil || ready || e.Actor != ev.Viewer || e.At.Before(approvalAt) ||
				!promotionWriteWindow(e.At, *rec.UnheldReadyAt) {
				return false, intervened()
			}
			ready = true
			continue
		case "ConvertToDraftEvent", "HeadRefForcePushedEvent", "HeadRefDeletedEvent", "HeadRefRestoredEvent",
			"BaseRefChangedEvent", "ClosedEvent", "ReopenedEvent":
			// A change predating the published comment may still have
			// intervened after the verdict was saved.
			return false, intervened()
		case "LabeledEvent", "UnlabeledEvent":
			if strings.EqualFold(e.Label, needsHumanReviewLabel) || strings.EqualFold(e.Label, automationStoppedLabel) {
				return false, intervened()
			}
		}
		if e.At.Before(floor) && (e.LastEditedAt.IsZero() || e.LastEditedAt.Before(floor)) {
			continue
		}
		if ready && e.Type == "ReviewRequestedEvent" {
			// GitHub can issue CODEOWNERS requests in the same second as
			// Ready. The shared timeline establishes their order.
			requested = true
			continue
		}
		return false, intervened()
	}
	if rec.UnheldReadyAt != nil && (!ready || ev.Draft) {
		return false, resumeRefuse(ResumeRefusedUnsettled, "the unheld Ready attempt lacks positive readback")
	}
	return requested, nil
}
