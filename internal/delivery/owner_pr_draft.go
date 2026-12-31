package delivery

import (
	"strings"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func recordedResume(repo string, pr github.OpenPR, rec store.ReviewRecord, maxRounds int) bool {
	if len(pr.Issues) != 1 || reviewedBaseMoved(rec, pr.HeadSHA, pr.BaseSHA) {
		return false
	}
	account := github.PRActor{Login: "viewer", Type: "User"}
	evidence := github.PREligibilityEvidence{
		Repo: repo, URL: pr.URL, Number: pr.Number, Viewer: account, Author: account, State: "OPEN", Draft: pr.Draft,
		BaseRef: pr.BaseRef, BaseSHA: pr.BaseSHA, HeadRef: pr.HeadRef, HeadSHA: pr.HeadSHA, HeadRepo: repo, CrossRepository: pr.CrossRepository,
		Mergeable: github.MergeableClean, Labels: pr.Labels, ReviewRequests: make([]github.PRReviewer, pr.ReviewRequests),
	}
	if pr.Mergeable == github.MergeableConflicting {
		evidence.Mergeable = pr.Mergeable
	}
	for _, state := range pr.ReviewStates {
		evidence.Reviews = append(evidence.Reviews, github.PRReview{State: state})
	}
	history := github.PRHistory{Repo: repo, URL: pr.URL, Number: pr.Number, HeadSHA: pr.HeadSHA, Viewer: account.Login}
	for _, e := range rec.Effects {
		if e.Kind != store.ReviewEffectComment || e.State != store.ReviewEffectConfirmed {
			continue
		}
		body, err := recordedComment(rec, e)
		if err != nil {
			return false
		}
		history.Comments = append(history.Comments, github.PRComment{
			ID: e.CommentID, Author: account, Body: body, CreatedAt: time.Unix(int64(len(history.Comments)+1), 0),
		})
	}
	promotable := rec.HasConfirmedUnheldApproval()
	rec.ResumeFixes, rec.PreviousRepairedFix = nil, nil
	decision, err := DecideResume(ResumeInput{
		Candidate: ResumeCandidate{Repo: repo, Number: pr.Number, Head: pr.HeadSHA, Evidence: evidence, Claim: github.PRIssueClaim{
			Repo: repo, PRNumber: pr.Number, PRURL: pr.URL, HeadRef: pr.HeadRef, HeadSHA: pr.HeadSHA, IssueNumber: pr.Issues[0],
		}},
		History: history, Record: rec, ConfiguredMaxRounds: maxRounds,
	})
	return err == nil && checkResumeBudget(decision) == nil && (decision.Action != ResumeActionPromote || promotable)
}

func recordedComment(rec store.ReviewRecord, e store.ReviewEffect) (string, error) {
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: e.HeadSHA, Round: e.Round, Kind: ReviewMarkerReview}
	if rec.Verdict != nil && e.Round == rec.Round && strings.EqualFold(e.HeadSHA, rec.HeadSHA) {
		return recordedReviewBody(rec, m)
	}
	return MarkReviewBody(formatReviewComment(e.Round, rec.MaxRounds, "", "", e.HeadSHA, store.ReviewVerdictApprove, "", nil), m)
}
