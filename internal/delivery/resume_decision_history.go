package delivery

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func competingEscalation(h github.PRHistory, trusted github.PRActor, round int, allowed string) bool {
	for _, t := range legacyEscalations {
		prefix := fmt.Sprintf("%s%d/", t.title, round)
		for _, c := range h.Comments {
			if c.Author == trusted && c.ID != allowed && strings.HasPrefix(c.Body, prefix) {
				return true
			}
		}
	}
	return false
}

func escalationMarkerShown(h github.PRHistory, repo string, pr int, head string, round int) bool {
	m := ReviewMarker{Repo: repo, PR: pr, HeadSHA: head, Round: round, Kind: ReviewMarkerEscalation}
	key, err := m.Key()
	return err == nil && slices.ContainsFunc(h.Comments, func(c github.PRComment) bool {
		return strings.Contains(strings.ToLower(c.Body), key)
	})
}

func reviewResult(v *store.ReviewVerdict) *runner.ReviewResult {
	if v == nil {
		return nil
	}
	r := &runner.ReviewResult{Verdict: v.Verdict, Summary: v.Summary}
	for _, f := range v.Findings {
		r.Comments = append(r.Comments, runner.ReviewComment{File: f.File, Line: f.Line, Severity: f.Severity, Comment: f.Comment})
	}
	return r
}

func reviewShown(h github.PRHistory, repo string, pr int, head, except string) bool {
	head = strings.ToLower(head)
	var keys []string
	for round := 1; round <= store.MaxReviewRounds; round++ {
		if k, err := (ReviewMarker{Repo: repo, PR: pr, HeadSHA: head, Round: round, Kind: ReviewMarkerReview}).Key(); err == nil {
			keys = append(keys, k)
		}
	}
	title := strings.ToLower(legacyAutomatedPrefix)
	for _, c := range h.Comments {
		if c.ID == except && except != "" {
			continue
		}
		lower := strings.ToLower(c.Body)
		if strings.Contains(lower, title) && strings.Contains(lower, head) {
			return true
		}
		for _, k := range keys {
			if strings.Contains(lower, k) {
				return true
			}
		}
	}
	return false
}

func supersededReview(h github.PRHistory, trusted github.PRActor, id string) bool {
	var at time.Time
	for _, c := range h.Comments {
		if c.ID == id {
			at = c.CreatedAt
		}
	}
	for _, c := range h.Comments {
		if c.ID != id && c.Author == trusted && strings.HasPrefix(c.Body, legacyReviewTitle) && !c.CreatedAt.Before(at) {
			return true
		}
	}
	return false
}

func reviewPublished(in ResumeInput, rec store.ReviewRecord, key string, strict bool) (string, error) {
	var eff *store.ReviewEffect
	for i := range rec.Effects {
		if rec.Effects[i].Key == key {
			eff = &rec.Effects[i]
		}
	}
	unsettled := func(format string, args ...any) (string, error) {
		return "", resumeRefuse(ResumeRefusedUnsettled, format, args...)
	}
	switch {
	case eff != nil && (eff.Kind != store.ReviewEffectComment || eff.Round != rec.Round || !strings.EqualFold(eff.HeadSHA, rec.HeadSHA)):
		return "", resumeRefuse(ResumeRefusedRecord, "the review comment effect is for another effect, round or head")
	case strict && eff == nil:
		return unsettled("the review comment write is not recorded although the review went on")
	case strict && eff.State != store.ReviewEffectConfirmed:
		return unsettled("the review comment is not confirmed although the review went on")
	}
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	body, err := recordedReviewBody(rec, m)
	if err != nil {
		return "", resumeRefuse(ResumeRefusedRecord, "the stored review cannot be rendered as its marked comment")
	}
	id, err := FindReviewMarker(in.History, in.Candidate.Evidence.Viewer, m, body)
	switch {
	case err == nil && eff != nil && eff.State == store.ReviewEffectConfirmed && eff.CommentID != id:
		return unsettled("the record confirmed another review comment than the marked one found")
	case err == nil && eff != nil && eff.State == store.ReviewEffectAbsent:
		return unsettled("the record proves the review comment absent but it is posted")
	case err == nil && len(rec.ResumeFixes) == 0 && reviewShown(in.History, rec.Repository, rec.PR, rec.HeadSHA, id):
		return unsettled("another comment shows a review of this head, so the found one may be superseded")
	case err == nil && len(rec.ResumeFixes) == 0 && supersededReview(in.History, in.Candidate.Evidence.Viewer, id):
		return unsettled("a review comment of the account follows the found one or shares its second, so the found one may be superseded")
	case err == nil:
		if len(rec.ResumeFixes) != 0 {
			if err := checkResumeReviewHistory(in, rec, id); err != nil {
				return "", err
			}
		}
		return id, nil
	case !errors.Is(err, ErrReviewMarkerAbsent):
		return unsettled("the review comment marker is ambiguous or not usable")
	case eff == nil:
		return unsettled("the review comment write is not recorded and its marker is absent, so no post is excluded")
	case eff.State == store.ReviewEffectConfirmed:
		return unsettled("the confirmed review comment is no longer in the history")
	case eff.State != store.ReviewEffectAbsent:
		return unsettled("the review comment is pending and its marker is absent, so an original post may be in flight")
	case len(rec.ResumeFixes) == 0 && reviewShown(in.History, rec.Repository, rec.PR, rec.HeadSHA, ""):
		return unsettled("the history shows a review of this head without its marker, so a post is not excluded")
	}
	if len(rec.ResumeFixes) != 0 {
		return "", checkResumeReviewHistory(in, rec, "")
	}
	for _, c := range in.History.Comments {
		if c.Edited && c.Author == in.Candidate.Evidence.Viewer {
			return unsettled("a comment of the account was edited, so its marker may have been removed")
		}
	}
	for _, c := range in.History.Comments {
		if c.Author == in.Candidate.Evidence.Viewer && strings.HasPrefix(c.Body, legacyReviewTitle) && !reviewBeforeRepair(rec, c) &&
			!reviewBeforeStop(in.History, rec, c) {
			return unsettled("a review comment of the account for another head is not proven older than the stored round by the record, so it may supersede it")
		}
	}
	return "", nil
}

func recordedReviewBody(rec store.ReviewRecord, m ReviewMarker) (string, error) {
	v, r := rec.Verdict, reviewResult(rec.Verdict)
	return MarkReviewBody(formatReviewComment(rec.Round, rec.MaxRounds, v.Provider, v.Model, rec.HeadSHA, v.Verdict, r.Summary, r.Comments), m)
}

func reviewBeforeRepair(rec store.ReviewRecord, c github.PRComment) bool {
	for i, e := range rec.Effects {
		if e.Kind != store.ReviewEffectComment || e.State != store.ReviewEffectConfirmed || c.ID == "" || e.CommentID != c.ID {
			continue
		}
		key, err := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: e.HeadSHA, Round: e.Round, Kind: ReviewMarkerReview}.Key()
		if err != nil || e.Key != key || e.Round != rec.Round || strings.EqualFold(e.HeadSHA, rec.HeadSHA) || c.Edited || checkMarkedBody(c.Body, key) != nil {
			return false
		}
		head := strings.SplitN(c.Body, "\n", 5)
		if len(head) < 5 || !strings.HasPrefix(head[0], legacyReviewTitle+strconv.Itoa(e.Round)+"/") || head[1] != "" ||
			!strings.HasPrefix(head[2], "**Reviewer:** ") || head[3] != "**Reviewed commit:** `"+e.HeadSHA+"`" {
			return false
		}
		tip := strings.ToLower(e.HeadSHA)
		for _, p := range rec.Effects[i+1:] {
			if p.Kind != store.ReviewEffectPush {
				continue
			}
			if p.State != store.ReviewEffectConfirmed || p.Key != repairKey(p.HeadSHA, p.Target) || !strings.EqualFold(p.HeadSHA, tip) {
				return false
			}
			tip = strings.ToLower(p.Target)
		}
		return tip == strings.ToLower(rec.HeadSHA)
	}
	return false
}
