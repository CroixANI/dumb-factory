package delivery

import (
	"strings"

	"dumb-factory/internal/store"
)

func (tr *runTrace) reviewRound(o store.ReviewRound) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.PRURL != "" && o.PRURL != "" && !store.SamePR(tr.sum.PRURL, o.PRURL) {
		return
	}
	o.UpdatedAt = tr.t.w.Now()
	got, ok := tr.sum.RecordReviewRound(o)
	if !ok {
		return
	}
	tr.send(&store.Event{Time: got.UpdatedAt, Type: store.EventReviewRound, Stage: tr.sum.Stage, Status: tr.sum.Status,
		BlueprintID: tr.blueprint, ReviewRound: &got})
}

func (tr *runTrace) recordedRound(rec store.ReviewRecord, links map[string]string) {
	if round, ok := store.ProjectReviewRound(rec, links[reviewCommentID(rec)]); ok {
		tr.reviewRound(round)
	}
}

func (c *reviewCheckpoint) observeRounds(observe func(store.ReviewRound)) {
	if c != nil {
		c.observe = observe
	}
}

type reviewedHead struct {
	round int
	head  string
}

func (c *reviewCheckpoint) project(rec store.ReviewRecord) {
	if c.observe == nil || !c.started[reviewedHead{rec.Round, strings.ToLower(rec.HeadSHA)}] {
		return
	}
	if round, ok := store.ProjectReviewRound(rec, c.commentLinks[reviewCommentID(rec)]); ok {
		c.observe(round)
	}
}

func (c *reviewCheckpoint) markStarted(round int, head string) {
	if c.started == nil {
		c.started = map[reviewedHead]bool{}
	}
	c.started[reviewedHead{round, strings.ToLower(head)}] = true
}

func reviewCommentID(rec store.ReviewRecord) string {
	if b := rec.ResumeHandoff; b != nil && b.LegacyFix != nil && b.LandedFix == nil {
		return b.LegacyFix.ReviewCommentID
	}
	key, err := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}.Key()
	if err != nil {
		return ""
	}
	for _, e := range rec.Effects {
		if e.Key == key && e.Kind == store.ReviewEffectComment && e.State == store.ReviewEffectConfirmed && e.CommentID != "" {
			return e.CommentID
		}
	}
	return ""
}

func (c *reviewCheckpoint) noteCommentLink(id, link string) {
	if id == "" || link == "" {
		return
	}
	if c.commentLinks == nil {
		c.commentLinks = map[string]string{}
	}
	c.commentLinks[id] = link
}
