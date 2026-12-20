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

type legacyPromotionStore interface {
	ResumeRecordStore
	DispatchLegacyPromotion(context.Context, store.ReviewRecord, func() error, func()) (store.ReviewRecord, error)
	RetireLegacyPromotion(context.Context, store.ReviewRecord) error
}

type legacyPromotionGitHub interface {
	FetchPRPromotionClosingEvidence(context.Context, string, int, []string) (github.PRClosingEvidence, error)
	RemovePRLabelOnce(context.Context, string, int, string) error
	ReadyPR(context.Context, string, string) error
}

// PromoteLegacy completes the approved legacy-fix handoff under the caller's
// explicit PR admission. It can also be the first call after a restart. It
// requires durable approval confirmation by PublishReview and only retries
// reads and local confirmation of an uncertain external write.
func (a *ResumeEvidenceAuthorizer) PromoteLegacy(ctx context.Context) error {
	records, ok := a.records.(legacyPromotionStore)
	if !ok {
		return unsupported("the record store cannot guard legacy promotion")
	}
	gh, ok := a.gh.(legacyPromotionGitHub)
	if !ok {
		return unsupported("the GitHub client cannot complete legacy promotion")
	}

	proof, err := a.readLegacyPromotion(ctx, records.Load, gh.FetchPRPromotionClosingEvidence)
	if err != nil {
		return err
	}
	for {
		rec := proof.record
		if p := rec.LegacyPromotion; p != nil && p.ReadyAt != nil {
			// The proof requires the exact Ready transition and current Ready
			// state in this case. Retiring this revision is the confirmation.
			return records.RetireLegacyPromotion(ctx, rec)
		} else if p != nil && p.RemovalEventID == "" {
			if err := ctx.Err(); err != nil {
				return err
			}
			confirmed := *p
			confirmed.RemovalEventID = proof.removalID
			rec.LegacyPromotion = &confirmed
			rec, err = records.Save(rec)
			if err != nil {
				return fmt.Errorf("confirm legacy label removal: %w", err)
			}
		}
		var current legacyPromotionProof
		var writeErr error
		want, err := records.DispatchLegacyPromotion(ctx, rec, func() error {
			// The store holds repository ownership and this PR's exact
			// revision. Reread the remote proof without opening the store.
			fresh, err := a.readLegacyPromotion(ctx, func(int) (store.ReviewRecord, error) { return rec, nil }, gh.FetchPRPromotionClosingEvidence)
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
		proof, err = a.readLegacyPromotion(ctx, records.Load, gh.FetchPRPromotionClosingEvidence)
		if err != nil {
			return errors.Join(err, writeErr)
		}
		if !reflect.DeepEqual(proof.record, want) {
			return ErrResumeRecordChanged
		}
	}
}

type legacyPromotionProof struct {
	record    store.ReviewRecord
	url       string
	label     string
	removalID string
}

func (a *ResumeEvidenceAuthorizer) readLegacyPromotion(ctx context.Context, load func(int) (store.ReviewRecord, error), closeRead resumeClosingRead) (legacyPromotionProof, error) {
	if err := ctx.Err(); err != nil {
		return legacyPromotionProof{}, err
	}
	if !reviewEnabled(a.cfg) {
		return legacyPromotionProof{}, resumeRefuse(ResumeRefusedReviewer, "no reviewer is configured")
	}
	readCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
	defer cancel()
	snap, err := a.snapshot(readCtx, load, closeRead)
	if err != nil {
		return legacyPromotionProof{}, err
	}
	if err := a.checkBinding(snap); err != nil {
		return legacyPromotionProof{}, err
	}
	in := ResumeInput{
		Candidate: ResumeCandidate{Repo: a.target.Repo, Number: a.target.PR, Head: a.target.Head, Evidence: snap.ev, Claim: snap.claim},
		History:   snap.history, Record: snap.record, RecordErr: snap.recErr, ConfiguredMaxRounds: a.cfg.Reviewer.EffectiveMaxRounds(),
	}
	removalID, err := proveLegacyPromotion(in, snap.promotionEvents)
	if err != nil {
		return legacyPromotionProof{}, err
	}
	if err := readCtx.Err(); err != nil {
		return legacyPromotionProof{}, err
	}
	if err := a.bind(snap); err != nil {
		return legacyPromotionProof{}, err
	}
	proof := legacyPromotionProof{record: snap.record, url: snap.ev.URL, removalID: removalID}
	if snap.record.LegacyPromotion == nil {
		for _, label := range snap.ev.Labels {
			if strings.EqualFold(label, snap.record.ResumeHandoff.LegacyFix.Label) {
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
func proveLegacyPromotion(in ResumeInput, events []github.PRPromotionEvent) (string, error) {
	rec, ev := in.Record, in.Candidate.Evidence
	if errors.Is(in.RecordErr, store.ErrReviewRecordMissing) {
		return "", errors.Join(unsupported("legacy promotion requires a review record"), in.RecordErr)
	}
	if in.RecordErr != nil {
		return "", fmt.Errorf("load the legacy promotion record: %w", in.RecordErr)
	}
	if rec.Revision == 0 || !rec.HasConfirmedLegacyApproval() {
		return "", unsupported("legacy promotion requires the durably confirmed approval comment")
	}
	if !promotionLabelsMatch(in.History.LabelEvents, events) {
		return "", resumeRefuse(ResumeRefusedEvidence, "promotion timeline and label history disagree")
	}
	timeline, err := legacyPromotionEvents(in, events)
	if err != nil {
		return "", err
	}
	if timeline.removalID != "" {
		if timeline.ready {
			// Only read-only completion can accept a Ready PR and review
			// requests GitHub issued after the proven transition.
			if err := checkLegacyReadyState(in.Candidate, timeline.reviewRequestedAfterReady); err != nil {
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
		in.Candidate.Evidence.Labels = append(slices.Clone(ev.Labels), rec.ResumeHandoff.LegacyFix.Label)
		in.History.LabelEvents = slices.DeleteFunc(slices.Clone(in.History.LabelEvents),
			func(e github.PRLabelEvent) bool { return e.ID == timeline.removalID })
	}
	d, err := DecideResume(in)
	if err != nil {
		return "", err
	}
	if d.Action != ResumeActionPromote || d.reviewCommentID != rec.Effects[0].CommentID ||
		!matchesLegacyHandoff(rec.ResumeHandoff, d.Handoff, rec.Round-1, rec.ResumeHandoff.LandedFix.ReviewedSHA, rec.MaxRounds) {
		return "", resumeRefuse(ResumeRefusedHandoff, "the current legacy approval and original handoff could not be re-proven")
	}
	return timeline.removalID, nil
}

// The timeline proof has already required the current Ready state. Every
// other gate still applies, except requests explained by the later timeline.
func checkLegacyReadyState(c ResumeCandidate, requestedAfterReady bool) error {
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

type legacyPromotionTimeline struct {
	removalID                 string
	ready                     bool
	reviewRequestedAfterReady bool
}

func legacyPromotionEvents(in ResumeInput, events []github.PRPromotionEvent) (legacyPromotionTimeline, error) {
	rec, ev := in.Record, in.Candidate.Evidence
	b, p := rec.ResumeHandoff, rec.LegacyPromotion
	var escalationAt, approvalAt time.Time
	for _, c := range in.History.Comments {
		switch c.ID {
		case b.EscalationCommentID:
			escalationAt = c.CreatedAt
		case rec.Effects[0].CommentID:
			approvalAt = c.CreatedAt
		}
	}
	if escalationAt.IsZero() || approvalAt.IsZero() {
		return legacyPromotionTimeline{}, resumeRefuse(ResumeRefusedUnsettled, "the confirmed approval or original escalation comment is missing")
	}

	var timeline legacyPromotionTimeline
	var added bool
	for _, e := range events {
		if e.At.Before(escalationAt) {
			if e.Type == "PullRequestReview" && !e.LastEditedAt.IsZero() && !e.LastEditedAt.Before(escalationAt) {
				return legacyPromotionTimeline{}, resumeRefuse(ResumeRefusedHandoff, "an earlier review was edited at or after the legacy escalation")
			}
			continue
		}
		switch {
		case e.Type == "LabeledEvent" && e.ID == b.LabelEventID:
			added = true // The original proof checks the ID, label, actor and timing.
		case e.Type == "UnlabeledEvent" && p != nil && added && timeline.removalID == "" &&
			strings.EqualFold(e.Label, b.LegacyFix.Label) && e.Actor == ev.Viewer &&
			!e.At.Before(approvalAt) && legacyWriteWindow(e.At, p.RemoveAt):
			timeline.removalID = e.ID
		case e.Type == "ReadyForReviewEvent" && p != nil && p.ReadyAt != nil &&
			timeline.removalID != "" && !timeline.ready && e.Actor == ev.Viewer && legacyWriteWindow(e.At, *p.ReadyAt):
			timeline.ready = true
		case timeline.ready && e.Type == "ReviewRequestedEvent":
			// CODEOWNERS requests can follow Ready in the same second.
			timeline.reviewRequestedAfterReady = true
		default:
			return legacyPromotionTimeline{}, resumeRefuse(ResumeRefusedHandoff, "the pull request timeline shows an intervening label, review or state change")
		}
	}
	switch {
	case p != nil && (timeline.removalID == "" || ev.HasLabel(b.LegacyFix.Label)):
		return legacyPromotionTimeline{}, resumeRefuse(ResumeRefusedUnsettled, "the legacy label removal lacks positive readback")
	case p != nil && p.RemovalEventID != "" && p.RemovalEventID != timeline.removalID:
		return legacyPromotionTimeline{}, resumeRefuse(ResumeRefusedUnsettled, "the confirmed legacy removal event changed")
	case p != nil && p.ReadyAt != nil && (!timeline.ready || ev.Draft):
		return legacyPromotionTimeline{}, resumeRefuse(ResumeRefusedUnsettled, "the legacy Ready attempt lacks positive readback")
	case (p == nil || p.ReadyAt == nil) && !ev.Draft:
		return legacyPromotionTimeline{}, resumeRefuse(ResumeRefusedNotDraft, "the pull request became Ready before the authorized promotion")
	}
	return timeline, nil
}

// Allow the same clock skew as comment reconciliation at both endpoints.
// GitHub reports whole seconds, so include the second containing the lower
// bound. The approval floor and server timeline order are checked separately.
func legacyWriteWindow(at, started time.Time) bool {
	from := started.Add(-github.PRWriteTimeTolerance).Truncate(time.Second)
	to := started.Add(hostcmd.DefaultTimeout + github.PRWriteTimeTolerance)
	return !at.Before(from) && !at.After(to)
}
