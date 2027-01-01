package delivery

import (
	"log/slog"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/store"
)

type reviewHistory struct {
	records *store.ReviewRecords
	key     store.ReviewContextKey
	logger  *slog.Logger
}

func historyFor(records *store.ReviewRecords, logger *slog.Logger, url, branch string, issue *github.Issue) reviewHistory {
	repo, pr, err := github.ParsePRURL(url)
	if err != nil || records == nil || issue == nil || !strings.EqualFold(repo, records.Repository()) {
		return reviewHistory{}
	}
	return reviewHistory{records: records, key: store.ReviewContextKey{
		Repository: records.Repository(), PR: pr, Branch: branch, Issue: issue.Number,
	}, logger: logger}
}

func (h reviewHistory) load(head string) []prompts.ReviewRound {
	if h.records == nil {
		return nil
	}
	h.key.Head = head
	entries, err := h.records.LoadReviewContext(h.key)
	if err != nil {
		h.logger.Warn("prior review context unavailable", "pr", h.key.PR, "err", err)
		return nil
	}
	var rounds []prompts.ReviewRound
	for _, entry := range entries {
		rounds = append(rounds, prompts.ReviewRound(entry))
	}
	return rounds
}

func (h reviewHistory) save(head string, history []prompts.ReviewRound) {
	if h.records == nil {
		return
	}
	h.key.Head = head
	var entries []store.ReviewExcerpt
	for _, round := range history[max(0, len(history)-store.MaxReviewRounds):] {
		entries = append(entries, store.ReviewExcerpt(round.Excerpt()))
	}
	if err := h.records.SaveReviewContext(h.key, entries); err != nil {
		h.logger.Warn("could not save context for a later review", "pr", h.key.PR, "err", err)
	}
}

func (l *reviewLoop) afterCI(logger *slog.Logger, previous, pushed string, failure *github.CIFailure) {
	h := historyFor(l.records, logger, l.prURL, l.branch, l.issue)
	l.history = append(h.load(previous), prompts.ReviewRound{
		CIRun: failure.RunID, Head: previous, Fix: pushed, Findings: failure.FailedSteps,
	})
	h.save(pushed, l.history)
}

func (h reviewHistory) resume(head string, fixes []prompts.ReviewRound) []prompts.ReviewRound {
	if len(fixes) != 0 {
		head = fixes[0].Head
	}
	prior := h.load(head)
	if len(prior) == 0 || prior[len(prior)-1].CIRun == 0 {
		return fixes
	}
	return append(prior, fixes...)
}
