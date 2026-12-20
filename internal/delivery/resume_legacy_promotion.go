package delivery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

type heldPromotionStore interface {
	ResumeRecordStore
	DispatchHeldPromotion(context.Context, store.ReviewRecord, func() error, func()) (store.ReviewRecord, error)
	RetireHeldPromotion(context.Context, store.ReviewRecord, func() error) error
}

type promotionEvidenceReader interface {
	FetchPRPromotionClosingEvidence(context.Context, string, int, []string) (github.PRClosingEvidence, error)
}

type promotionGitHub interface {
	promotionEvidenceReader
	ReadyPR(context.Context, string, string) error
}

type heldPromotionGitHub interface {
	promotionGitHub
	RemovePRLabelOnce(context.Context, string, int, string) error
}

// PromoteLegacy completes the approved legacy-fix handoff under the caller's
// explicit PR admission. It can also be the first call after a restart. It
// requires durable approval confirmation by PublishReview and only retries
// reads and local confirmation of an uncertain external write.
func (a *ResumeEvidenceAuthorizer) PromoteLegacy(ctx context.Context) error {
	return a.promoteHeld(ctx, true)
}

// PromoteRecordedHandoff completes the technical stop after PublishReview
// durably confirms the fresh approval of the exact preserved fix.
func (a *ResumeEvidenceAuthorizer) PromoteRecordedHandoff(ctx context.Context) error {
	return a.promoteHeld(ctx, false)
}

func (a *ResumeEvidenceAuthorizer) promoteHeld(ctx context.Context, legacy bool) error {
	records, ok := a.records.(heldPromotionStore)
	if !ok {
		return unsupported("the record store cannot guard held promotion")
	}
	gh, ok := a.gh.(heldPromotionGitHub)
	if !ok {
		return unsupported("the GitHub client cannot complete held promotion")
	}

	read := func(load func(int) (store.ReviewRecord, error)) (heldPromotionProof, error) {
		return a.readHeldPromotion(ctx, load, gh.FetchPRPromotionClosingEvidence, legacy)
	}
	proof, err := read(records.Load)
	if err != nil {
		return err
	}
	for {
		rec := proof.record
		revalidate := func() (heldPromotionProof, error) {
			// The store holds ownership and this PR's revision during dispatch
			// or retirement. The remote proof must not open the store.
			return read(func(int) (store.ReviewRecord, error) { return rec, nil })
		}
		if p := rec.LegacyPromotion; p != nil && p.ReadyAt != nil {
			return records.RetireHeldPromotion(ctx, rec, func() error {
				_, err := revalidate()
				return err
			})
		} else if p != nil && p.RemovalEventID == "" {
			if err := ctx.Err(); err != nil {
				return err
			}
			confirmed := *p
			confirmed.RemovalEventID = proof.removalID
			rec.LegacyPromotion = &confirmed
			rec, err = records.Save(rec)
			if err != nil {
				return fmt.Errorf("confirm held label removal: %w", err)
			}
		}
		var current heldPromotionProof
		var writeErr error
		want, err := records.DispatchHeldPromotion(ctx, rec, func() error {
			fresh, err := revalidate()
			current = fresh
			return err
		}, func() {
			writeCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
			defer cancel()
			if rec.LegacyPromotion == nil {
				writeErr = gh.RemovePRLabelOnce(writeCtx, a.target.Repo, rec.PR, current.label)
			} else {
				writeErr = gh.ReadyPR(writeCtx, a.target.Repo, current.url)
			}
		})
		if err != nil {
			return err
		}
		proof, err = read(records.Load)
		if err != nil {
			return errors.Join(err, writeErr)
		}
		if !reflect.DeepEqual(proof.record, want) {
			return ErrResumeRecordChanged
		}
	}
}

type heldPromotionProof struct {
	record    store.ReviewRecord
	url       string
	label     string
	removalID string
}

func (a *ResumeEvidenceAuthorizer) readHeldPromotion(ctx context.Context, load func(int) (store.ReviewRecord, error), closeRead resumeClosingRead, legacy bool) (heldPromotionProof, error) {
	if err := ctx.Err(); err != nil {
		return heldPromotionProof{}, err
	}
	if !reviewEnabled(a.cfg) {
		return heldPromotionProof{}, resumeRefuse(ResumeRefusedReviewer, "no reviewer is configured")
	}
	readCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
	defer cancel()
	snap, err := a.snapshot(readCtx, load, closeRead)
	if err != nil {
		return heldPromotionProof{}, err
	}
	if err := a.checkBinding(snap); err != nil {
		return heldPromotionProof{}, err
	}
	in := snap.input(a.target, a.cfg.Reviewer.EffectiveMaxRounds())
	removalID, err := proveHeldPromotion(in, snap.promotionEvents, legacy)
	if err != nil {
		return heldPromotionProof{}, err
	}
	if err := readCtx.Err(); err != nil {
		return heldPromotionProof{}, err
	}
	if err := a.bind(snap); err != nil {
		return heldPromotionProof{}, err
	}
	proof := heldPromotionProof{record: snap.record, url: snap.ev.URL, removalID: removalID}
	if snap.record.LegacyPromotion == nil {
		for _, label := range snap.ev.Labels {
			if strings.EqualFold(label, handoffPromotionLabel(snap.record)) {
				proof.label = label
				break
			}
		}
	}
	return proof, nil
}

// Only an exact, durably journaled removal can explain a missing technical
// label here. Reprove the original held decision on a copy reconstructed
// from that evidence. DecideResume and the ordinary missing-hold gate keep
// requiring the active label everywhere else.
func proveHeldPromotion(in ResumeInput, events []github.PRPromotionEvent, legacy bool) (string, error) {
	rec, ev := in.Record, in.Candidate.Evidence
	if errors.Is(in.RecordErr, store.ErrReviewRecordMissing) {
		return "", errors.Join(unsupported("held promotion requires a review record"), in.RecordErr)
	}
	if in.RecordErr != nil {
		return "", fmt.Errorf("load the held promotion record: %w", in.RecordErr)
	}
	approved := rec.HasConfirmedLegacyApproval()
	if !legacy {
		approved = rec.HasRecordedHandoffApprovalIntent() && rec.Effects[0].State == store.ReviewEffectConfirmed
	}
	if rec.Revision == 0 || !approved {
		return "", unsupported("held promotion requires its durably confirmed approval comment")
	}
	if !promotionLabelsMatch(in.History.LabelEvents, events) {
		return "", resumeRefuse(ResumeRefusedEvidence, "promotion timeline and label history disagree")
	}
	timeline, err := heldPromotionEvents(in, events, rec.Effects[0].CommentID)
	if err != nil {
		return "", err
	}
	if timeline.removalID != "" {
		if timeline.ready {
			// Only read-only completion can accept a Ready PR and review
			// requests GitHub issued after the proven transition.
			if err := checkPromotedEligibility(in.Candidate, timeline.reviewRequestedAfterReady); err != nil {
				return "", err
			}
			in.Candidate.Evidence.ReviewRequests = nil
		} else if err := resumeGates(in.Candidate, ""); err != nil {
			return "", err
		}
		// Reprove the original approval using a local copy. The real journal
		// and current PR state are used to choose and guard the next effect.
		in.Record.LegacyPromotion = nil
		in.Candidate.Evidence.Draft = true
		in.Candidate.Evidence.Labels = append(slices.Clone(ev.Labels), handoffPromotionLabel(rec))
		in.History.LabelEvents = slices.DeleteFunc(slices.Clone(in.History.LabelEvents),
			func(e github.PRLabelEvent) bool { return e.ID == timeline.removalID })
	}
	d, err := DecideResume(in)
	if err != nil {
		return "", err
	}
	b := rec.ResumeHandoff
	original := matchesBoundHandoff(b, d.Handoff, rec.Round-1, b.LandedFix.ReviewedSHA)
	if legacy {
		original = matchesLegacyHandoff(b, d.Handoff, rec.Round-1, b.LandedFix.ReviewedSHA, rec.MaxRounds)
	}
	if d.Action != ResumeActionPromote || d.reviewCommentID != rec.Effects[0].CommentID || !original {
		return "", resumeRefuse(ResumeRefusedHandoff, "the current approval and original handoff could not be re-proven")
	}
	return timeline.removalID, nil
}

// The timeline proof has already required the current Ready state. Every
// other gate still applies, except requests explained by the later timeline.
func checkPromotedEligibility(c ResumeCandidate, requestedAfterReady bool) error {
	for _, refusal := range CheckResumeEligibility(c).Refusals {
		if refusal.Code != ResumeRefusedNotDraft && (refusal.Code != ResumeRefusedReviewRequested || !requestedAfterReady) {
			return &refusal
		}
	}
	return nil
}

func promotionLabelsMatch(labels []github.PRLabelEvent, events []github.PRPromotionEvent) bool {
	if events == nil {
		return false
	}
	for _, e := range events {
		if e.Type != "LabeledEvent" && e.Type != "UnlabeledEvent" {
			continue
		}
		if len(labels) == 0 {
			return false
		}
		l := labels[0]
		if l.ID != e.ID || l.Actor != e.Actor || l.Label != e.Label ||
			l.Removed != (e.Type == "UnlabeledEvent") || !l.CreatedAt.Equal(e.At) {
			return false
		}
		labels = labels[1:]
	}
	return len(labels) == 0
}

type heldPromotionTimeline struct {
	removalID                 string
	ready                     bool
	reviewRequestedAfterReady bool
}

func handoffPromotionLabel(rec store.ReviewRecord) string {
	if b := rec.ResumeHandoff; b.LegacyFix != nil {
		return b.LegacyFix.Label
	}
	return automationStoppedLabel
}

func heldPromotionEvents(in ResumeInput, events []github.PRPromotionEvent, approvalID string) (heldPromotionTimeline, error) {
	rec, ev := in.Record, in.Candidate.Evidence
	b, p := rec.ResumeHandoff, rec.LegacyPromotion
	var escalationAt, approvalAt time.Time
	for _, c := range in.History.Comments {
		switch c.ID {
		case b.EscalationCommentID:
			escalationAt = c.CreatedAt
		case approvalID:
			approvalAt = c.CreatedAt
		}
	}
	if escalationAt.IsZero() || approvalID != "" && approvalAt.IsZero() {
		return heldPromotionTimeline{}, resumeRefuse(ResumeRefusedUnsettled, "the confirmed approval or original escalation comment is missing")
	}

	var timeline heldPromotionTimeline
	var added bool
	for _, e := range events {
		if e.At.Before(escalationAt) {
			if b.LegacyFix == nil && e.Type != "LabeledEvent" && e.Type != "UnlabeledEvent" {
				return heldPromotionTimeline{}, resumeRefuse(ResumeRefusedHandoff, "the pull request timeline shows an earlier review or state change")
			}
			if e.Type == "PullRequestReview" && !e.LastEditedAt.IsZero() && !e.LastEditedAt.Before(escalationAt) {
				return heldPromotionTimeline{}, resumeRefuse(ResumeRefusedHandoff, "an earlier review was edited at or after the escalation")
			}
			continue
		}
		switch {
		case e.Type == "LabeledEvent" && e.ID == b.LabelEventID:
			added = true // The original proof checks the ID, label, actor and timing.
		case e.Type == "UnlabeledEvent" && p != nil && added && timeline.removalID == "" &&
			strings.EqualFold(e.Label, handoffPromotionLabel(rec)) && e.Actor == ev.Viewer &&
			!e.At.Before(approvalAt) && promotionWriteWindow(e.At, p.RemoveAt):
			timeline.removalID = e.ID
		case e.Type == "ReadyForReviewEvent" && p != nil && p.ReadyAt != nil &&
			timeline.removalID != "" && !timeline.ready && e.Actor == ev.Viewer && promotionWriteWindow(e.At, *p.ReadyAt):
			timeline.ready = true
		case timeline.ready && e.Type == "ReviewRequestedEvent":
			// CODEOWNERS requests can follow Ready in the same second.
			timeline.reviewRequestedAfterReady = true
		default:
			return heldPromotionTimeline{}, resumeRefuse(ResumeRefusedHandoff, "the pull request timeline shows an intervening label, review or state change")
		}
	}
	switch {
	case p != nil && (timeline.removalID == "" || ev.HasLabel(handoffPromotionLabel(rec))):
		return heldPromotionTimeline{}, resumeRefuse(ResumeRefusedUnsettled, "the held label removal lacks positive readback")
	case p != nil && p.RemovalEventID != "" && p.RemovalEventID != timeline.removalID:
		return heldPromotionTimeline{}, resumeRefuse(ResumeRefusedUnsettled, "the confirmed held removal event changed")
	case p != nil && p.ReadyAt != nil && (!timeline.ready || ev.Draft):
		return heldPromotionTimeline{}, resumeRefuse(ResumeRefusedUnsettled, "the held Ready attempt lacks positive readback")
	case (p == nil || p.ReadyAt == nil) && !ev.Draft:
		return heldPromotionTimeline{}, resumeRefuse(ResumeRefusedNotDraft, "the pull request became Ready before the authorized promotion")
	}
	return timeline, nil
}

// Allow the same clock skew as comment reconciliation at both endpoints.
// GitHub reports whole seconds, so include the second containing the lower
// bound. The approval floor and server timeline order are checked separately.
func promotionWriteWindow(at, started time.Time) bool {
	from := started.Add(-github.PRWriteTimeTolerance).Truncate(time.Second)
	to := started.Add(hostcmd.DefaultTimeout + github.PRWriteTimeTolerance)
	return !at.Before(from) && !at.After(to)
}
