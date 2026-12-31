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

const holdCheckRetry = 5 * time.Minute

type holdAnswer struct {
	key       string
	reason    string
	resumable bool
	retryAt   time.Time
}

func previousHoldAnswers(previous *store.OwnerPRs) map[int]holdAnswer {
	answers := map[int]holdAnswer{}
	if previous == nil {
		return answers
	}
	for _, pr := range previous.PRs {
		if pr.Evidence != "" {
			answers[pr.Number] = holdAnswer{key: pr.Evidence, reason: pr.Reason, resumable: pr.Resumable}
		}
	}
	return answers
}

func holdLabels(pr github.OpenPR) []string {
	return slices.DeleteFunc([]string{automationStoppedLabel, needsHumanReviewLabel}, func(label string) bool { return !pr.HasLabel(label) })
}

func holdKey(pr github.OpenPR, rec store.ReviewRecord, recErr error, maxRounds int) string {
	labels := slices.Clone(pr.Labels)
	slices.Sort(labels)
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %q %t %t %d %v %d", pr.UpdatedAt, pr.HeadSHA, pr.BaseSHA, labels,
		pr.Draft, pr.Mergeable == github.MergeableConflicting, rec.Revision, recErr, maxRounds))
	return hex.EncodeToString(sum[:16])
}

func (c *OwnerPRCollector) checkHolds(ctx context.Context) {
	c.mu.Lock()
	listed := slices.Clone(c.listed)
	c.mu.Unlock()
	for _, pr := range listed {
		if ctx.Err() != nil {
			return
		}
		rec, recErr := c.record(pr)
		key, now := holdKey(pr, rec, recErr, c.opts.MaxRounds), c.opts.Now()
		if !c.needsHoldCheck(pr, key, now) {
			continue
		}
		if !c.budget.Take(now) {
			return
		}
		answer, err := c.checkHold(ctx, pr)
		if ctx.Err() != nil {
			return
		}
		answer.key = key
		if err != nil {
			c.opts.Logger.Debug("held PR check failed", "pr", pr.Number, "err", err)
			answer.retryAt = now.Add(holdCheckRetry)
			if errors.Is(err, github.ErrRateLimited) {
				answer.retryAt = c.budget.RateLimited(now)
			}
		}
		c.mu.Lock()
		c.holds[pr.Number] = answer
		c.publish()
		c.mu.Unlock()
	}
}

func (c *OwnerPRCollector) needsHoldCheck(pr github.OpenPR, key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, listed := c.ownerPR(pr); !listed || !entry.Held() {
		return false
	}
	answer := c.holds[pr.Number]
	return answer.key != key || !answer.retryAt.IsZero() && !now.Before(answer.retryAt)
}

func (c *OwnerPRCollector) checkHold(ctx context.Context, pr github.OpenPR) (holdAnswer, error) {
	history, err := c.opts.History(ctx, c.opts.Repo, pr.Number, pr.HeadSHA)
	if err != nil {
		return holdAnswer{}, err
	}
	answer := holdAnswer{reason: holdReason(history, holdLabels(pr)[0])}
	if !pr.Draft || pr.Mergeable == github.MergeableConflicting || c.opts.MaxRounds <= 0 {
		return answer, nil
	}
	err = c.opts.Resume(ctx, ResumeTarget{Repo: c.opts.Repo, PR: pr.Number, Head: pr.HeadSHA})
	answer.resumable = err == nil
	if resumeRefused(err) {
		err = nil
	}
	return answer, err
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

var stopNoteFrames = []stopNoteFrame{newStopNoteFrame("conflict-stopped"), newStopNoteFrame("ci-stopped")}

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
