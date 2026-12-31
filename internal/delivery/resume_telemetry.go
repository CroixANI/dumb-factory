package delivery

import (
	"context"
	"errors"

	"dumb-factory/internal/store"
)

func (t *Telemetry) beginResume(req store.ResumeRequest, p *PreparedResume, slot int, replyLost bool) (*runTrace, store.ResumeEvent) {
	reason := "accepted"
	if replyLost {
		reason = "reply-write-failed"
	}
	event := store.ResumeEvent{
		RequestID: req.ID, PR: req.PR, HeadSHA: req.ObservedSHA,
		Step: string(p.Decision.Action), Round: p.Decision.Round, Reason: reason,
	}
	stage := store.StagePublishingPR
	switch p.Decision.Action {
	case ResumeActionFix, ResumeActionPushFix:
		stage = store.StageFixing
	case ResumeActionReview:
		stage = store.StageReviewing
	}
	tr := t.begin(store.BlueprintIssue, store.RunSummary{
		Kind: store.KindResume, Slot: slot, IssueNumber: p.Issue.Number, IssueTitle: p.Issue.Title,
		PRURL: p.PRURL, Branch: p.auth.binding().branch, Stage: stage,
	})
	if tr != nil {
		tr.mu.Lock()
		tr.send(&store.Event{Type: store.EventResumeAccepted, Stage: stage, Status: store.StatusRunning, BlueprintID: tr.blueprint, Resume: &event})
		tr.mu.Unlock()
	}
	return tr, event
}

func ResumeFailureReason(err error) string {
	var refusal *ResumeRefusal
	switch {
	case err == nil:
		return "ready"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.As(err, &refusal):
		return string(refusal.Code)
	default:
		return "operational-failure"
	}
}

func ResumeFailureDetail(err error) string {
	var refusal *ResumeRefusal
	switch {
	case err == nil:
		return ""
	case errors.As(err, &refusal) && refusal.Error() == err.Error():
		return refusal.explanation()
	default:
		return err.Error()
	}
}

func resumeOutcomeReason(ctx context.Context, result ResumeResult, err error) string {
	reason := ResumeFailureReason(err)
	switch {
	case err != nil && ctx.Err() != nil:
		return "canceled"
	case reason == "operational-failure" && result.LastStep.Reason != "":
		return string(result.LastStep.Reason)
	default:
		return reason
	}
}

func (tr *runTrace) resumeIdentity(b *resumeBinding) {
	if tr == nil || b == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.sum.IssueNumber != b.issue || tr.sum.Branch != b.branch || tr.sum.PRURL != b.url {
		tr.sum.IssueNumber, tr.sum.Branch, tr.sum.PRURL = b.issue, b.branch, b.url
		tr.send(nil)
	}
}

func (tr *runTrace) resumeOutcome(event store.ResumeEvent, result ResumeResult, reason string, waitMerge bool) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.resumeReported {
		return
	}
	tr.resumeReported = true
	event.HeadSHA, event.Reason = result.Target.Head, reason
	if result.Action != "" {
		event.Step, event.Round = string(result.Action), result.Round
	}
	ev := store.Event{Type: store.EventResumeOutcome, Resume: &event}
	switch reason {
	case "ready":
		tr.phaseLocked(tr.t.w.Now(), store.ReadyObserved, result.Target.Head)
		if !waitMerge {
			tr.finishLocked(store.StatusSucceeded, store.StageCompleted, store.SummaryReady, ev)
			return
		}
		tr.sum.Stage = store.StageWaitingMerge
		tr.transitionLocked(tr.t.w.Now(), store.StageTransition{Stage: store.StageWaitingMerge, Reason: store.ReasonReady})
		ev.Stage, ev.Status, ev.BlueprintID = tr.sum.Stage, tr.sum.Status, tr.blueprint
		tr.send(&ev)
	case "canceled":
		tr.finishStoppedLocked(reason, ev)
	default:
		tr.finishLocked(store.StatusFailed, store.StageFailed, reason, ev)
	}
}
