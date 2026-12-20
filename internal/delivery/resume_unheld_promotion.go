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
	firstCommentAt, approvalAt, err := unheldApprovalComments(in.History, allowed, approvalID)
	if err != nil {
		return err
	}
	requested, err := unheldPromotionEvents(in, events, firstCommentAt, approvalAt)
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

// The verdict may have been stored before any recorded comment was posted.
// Only known comments can be explained, regardless of their creation times.
// DecideResume still checks the exact authors, bodies and repair or fix chain.
func unheldApprovalComments(history github.PRHistory, allowed map[string]bool, approvalID string) (time.Time, time.Time, error) {
	var first, approval time.Time
	for _, c := range history.Comments {
		if !allowed[c.ID] || c.Edited {
			return first, approval, resumeRefuse(ResumeRefusedUnsettled, "the promotion history contains an unaccounted or edited comment")
		}
		if first.IsZero() || c.CreatedAt.Before(first) {
			first = c.CreatedAt
		}
		if c.ID == approvalID {
			approval = c.CreatedAt
		}
	}
	if approval.IsZero() {
		return first, approval, resumeRefuse(ResumeRefusedUnsettled, "the confirmed approval comment is missing")
	}
	return first, approval, nil
}

func unheldPromotionEvents(in ResumeInput, events []github.PRPromotionEvent, firstCommentAt, approvalAt time.Time) (bool, error) {
	rec, ev := in.Record, in.Candidate.Evidence
	var ready, requested bool
	attribution := make(map[string]bool)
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
		case "LabeledEvent":
			// The publisher may attach metadata when it creates the Draft.
			// Only allow one surviving addition per known kind by the factory.
			// A timestamp before a comment alone would not explain a label.
			key := promotionAttributionKey(e.Label)
			if ready || key == "" || attribution[key] || e.Actor != ev.Viewer ||
				!ev.HasLabel(e.Label) || e.At.After(firstCommentAt) {
				return false, intervened()
			}
			attribution[key] = true
		case "ReviewRequestedEvent":
			// GitHub can issue CODEOWNERS requests in the same second as
			// Ready. The shared timeline establishes their order.
			if !ready {
				return false, intervened()
			}
			requested = true
		default:
			return false, intervened()
		}
	}
	if rec.UnheldReadyAt != nil && (!ready || ev.Draft) {
		return false, resumeRefuse(ResumeRefusedUnsettled, "the unheld Ready attempt lacks positive readback")
	}
	return requested, nil
}

// Use the label formats the publisher can attach when it creates a Draft.
func promotionAttributionKey(label string) string {
	key, value, ok := strings.Cut(strings.ToLower(label), ":")
	if !ok || len(label) > 50 {
		return ""
	}
	switch key {
	case "agent":
		if agentProviderRe.MatchString(value) {
			return key
		}
	case "model", "effort":
		if coderSettingRe.MatchString(value) {
			return key
		}
	}
	return ""
}
