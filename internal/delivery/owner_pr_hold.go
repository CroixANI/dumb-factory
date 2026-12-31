package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const ownerPRCheckRetry = 5 * time.Minute

type ownerPRAnswer struct {
	key       string
	reason    string
	resumable bool
	checkedAt time.Time
	retryAt   time.Time
}

func previousOwnerPRAnswers(previous *store.OwnerPRs) map[int]ownerPRAnswer {
	answers := map[int]ownerPRAnswer{}
	if previous == nil {
		return answers
	}
	for _, pr := range previous.PRs {
		if pr.Evidence == "" {
			continue
		}
		answer := ownerPRAnswer{key: pr.Evidence, reason: pr.Reason}
		if pr.CheckedAt != nil {
			answer.resumable, answer.checkedAt = pr.Resumable, *pr.CheckedAt
		}
		answers[pr.Number] = answer
	}
	return answers
}

func holdLabels(pr github.OpenPR) []string {
	return slices.DeleteFunc([]string{automationStoppedLabel, needsHumanReviewLabel}, func(label string) bool { return !pr.HasLabel(label) })
}

func (c *OwnerPRCollector) answerKey(pr github.OpenPR, rec store.ReviewRecord, recErr error) string {
	labels := slices.Clone(pr.Labels)
	slices.Sort(labels)
	var rivals []int
	for _, claim := range c.listed.Claims {
		if claim.Number != pr.Number && slices.ContainsFunc(claim.Issues, func(issue int) bool { return slices.Contains(pr.Issues, issue) }) {
			rivals = append(rivals, claim.Number)
		}
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %q %t %q %d %v %d %v %v", pr.UpdatedAt, pr.HeadSHA, pr.BaseSHA, labels,
		pr.Draft, pr.Mergeable, rec.Revision, recErr, c.opts.MaxRounds, pr.Issues, rivals))
	return hex.EncodeToString(sum[:16])
}

func (c *OwnerPRCollector) resumeExcluded(pr github.OpenPR) bool {
	return !pr.Draft || pr.Mergeable == github.MergeableConflicting || c.opts.MaxRounds <= 0
}

func (c *OwnerPRCollector) checkPRs(ctx context.Context, working func(prURL string) bool) {
	c.mu.Lock()
	listed := slices.Clone(c.listed.PRs)
	c.mu.Unlock()
	for _, pr := range listed {
		if ctx.Err() != nil {
			return
		}
		now := c.opts.Now().Round(0)
		withResume := !c.resumeExcluded(pr) && (working == nil || !working(pr.URL))
		key, due := c.checkDue(pr, withResume, now)
		if !due {
			continue
		}
		if !c.budget.Take(now) {
			return
		}
		answer, err := c.checkPR(ctx, pr, withResume, now)
		if ctx.Err() != nil {
			return
		}
		answer.key = key
		if err != nil {
			c.opts.Logger.Debug("check of a PR that needs the owner failed", "pr", pr.Number, "err", err)
			answer.retryAt = now.Add(ownerPRCheckRetry)
			if errors.Is(err, github.ErrRateLimited) {
				answer.retryAt = c.budget.RateLimited(now)
			}
		}
		c.mu.Lock()
		c.answers[pr.Number] = answer
		c.publish()
		c.mu.Unlock()
	}
}

func (c *OwnerPRCollector) checkDue(pr github.OpenPR, withResume bool, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, recErr := c.record(pr)
	entry, listed := c.ownerPR(pr, rec, recErr)
	if !listed || !entry.Held() && (!withResume || recErr != nil) {
		return "", false
	}
	key, answer := c.answerKey(pr, rec, recErr), c.answers[pr.Number]
	switch {
	case answer.key != key:
		return key, true
	case !answer.retryAt.IsZero():
		return key, !now.Before(answer.retryAt)
	}
	return key, withResume && !now.Before(answer.checkedAt.Add(store.ResumeProofMaxAge-ownerPRsMaxAge))
}

func (c *OwnerPRCollector) checkPR(ctx context.Context, pr github.OpenPR, withResume bool, now time.Time) (ownerPRAnswer, error) {
	var answer ownerPRAnswer
	if labels := holdLabels(pr); len(labels) > 0 {
		history, err := c.opts.History(ctx, c.opts.Repo, pr.Number, pr.HeadSHA)
		if err != nil {
			return answer, err
		}
		answer.reason = holdReason(history, labels[0])
	}
	if !withResume {
		return answer, nil
	}
	err := c.opts.Resume(ctx, ResumeTarget{Repo: c.opts.Repo, PR: pr.Number, Head: pr.HeadSHA})
	if err != nil && !resumeRefused(err) {
		return answer, err
	}
	answer.resumable, answer.checkedAt = err == nil, now
	return answer, nil
}

func resumeRefused(err error) bool {
	var refusal *ResumeRefusal
	if errors.As(err, &refusal) {
		return refusal.Code != ResumeRefusedMergeabilityUnknown && refusal.Code != ResumeRefusedHeadChanged
	}
	var handoff *HandoffRefusal
	return errors.As(err, &handoff) || errors.Is(err, ErrResumeRecordUnsupported)
}

func holdReason(h github.PRHistory, label string) string {
	var last, previous github.PRLabelEvent
	for _, e := range h.LabelEvents {
		if strings.EqualFold(e.Label, label) {
			previous, last = last, e
		}
	}
	if last.ID == "" || last.Removed {
		return ""
	}
	reason := ""
	for _, comment := range h.Comments {
		stop, ok := parseStopComment(comment.Body)
		if !ok || stop.label != label || !strings.EqualFold(comment.Author.Login, h.Viewer) || !comment.CreatedAt.After(previous.CreatedAt) {
			continue
		}
		lead := last.CreatedAt.Sub(comment.CreatedAt)
		if lead > handoffLabelWindow || lead >= 0 && !strings.EqualFold(last.Actor.Login, h.Viewer) {
			continue
		}
		reason = ""
		if !comment.Edited {
			reason = stopReason(escalationReason(stop.reason), stop.round, stop.max)
		}
	}
	return reason
}

type stopNoteFrame struct{ lead, tail string }

var stopNoteFrames = []stopNoteFrame{newStopNoteFrame("conflict-stopped"), newStopNoteFrame("ci-stopped"), newStopNoteFrame("repair-stopped")}

func newStopNoteFrame(name string) stopNoteFrame {
	const slot = "\x00"
	lead, tail, _ := strings.Cut(renderComment(name, stopCommentData{Reason: slot, Label: automationStoppedLabel}), slot)
	return stopNoteFrame{lead: lead, tail: strings.TrimRight(tail, "\n")}
}

func parseStopComment(body string) (legacyParsedEscalation, bool) {
	body, _, _ = strings.Cut(body, "\n\n<!-- "+reviewMarkerNamespace)
	if stop, ok := parseLegacyEscalation(body); ok {
		return stop, true
	}
	for _, frame := range stopNoteFrames {
		reason, lead := strings.CutPrefix(strings.TrimRight(body, "\n"), frame.lead)
		reason, tail := strings.CutSuffix(reason, frame.tail)
		if lead && tail && reason != "" && !strings.Contains(reason, "\n") {
			return legacyParsedEscalation{reason: reason, label: automationStoppedLabel}, true
		}
	}
	return legacyParsedEscalation{}, false
}
