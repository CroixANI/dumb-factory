package dashboard

import (
	"slices"

	"dumb-factory/internal/store"
)

type roundHistory struct {
	total      int
	details    int
	records    []recordedRound
	unexecuted bool
}

type recordedRound struct {
	open     bool
	pending  bool
	observed bool
	outcome  string
	worker   string
	reviews  []store.ReviewAttempt
	fixes    []store.ReviewAttempt
}

func newRoundHistory(c store.CycleOutcome) roundHistory {
	groups := store.GroupReviewRounds(c)
	h := roundHistory{total: groups.Total}
	openRecords := map[int]bool{}
	for i, group := range groups.Records {
		if group.Record == i {
			h.details++
		}
		record := newRecordedRound(c, i, groups)
		openRecords[group.Record] = openRecords[group.Record] || record.open
		h.records = append(h.records, record)
	}
	for _, group := range groups.Rounds {
		h.unexecuted = h.unexecuted || len(group.Reviews) == 0 && !openRecords[group.Record]
	}
	return h
}

func (h roundHistory) open() bool {
	return slices.ContainsFunc(h.records, func(r recordedRound) bool { return r.open })
}

func newRecordedRound(c store.CycleOutcome, i int, groups store.ReviewGroups) recordedRound {
	round := groups.Records[i]
	r := c.ReviewRounds[i]
	v := recordedRound{
		open: roundOpen(c, i, groups), outcome: r.Outcome, worker: joinWorker(r.Provider, r.Model),
		reviews: round.Reviews, fixes: round.Fixes,
	}
	if v.open {
		v.outcome, v.pending = store.ReviewRoundPending, !attemptedBy(round.Reviews, lastRunID(c))
		return v
	}
	if r.Outcome == store.ReviewRoundPending {
		v.outcome = ""
	}
	if !verdictMissing(r) {
		return v
	}
	for n := len(round.Reviews) - 1; n >= 0; n-- {
		a := round.Reviews[n]
		verdict := attemptVerdict(a)
		if verdict == "" {
			continue
		}
		v.observed = true
		if v.outcome == "" || a.RunID != r.RunID {
			v.outcome = verdict
			if v.worker == "" {
				v.worker = joinWorker(a.Provider, a.Model)
			}
		}
		break
	}
	return v
}

func attemptVerdict(a store.ReviewAttempt) string {
	switch a.Status {
	case store.ReviewVerdictApprove, store.ReviewRoundApproved:
		return store.ReviewRoundApproved
	case store.StepStatusChangesRequested:
		return store.ReviewRoundChangesRequested
	default:
		return ""
	}
}

func verdictMissing(r store.CycleReviewRound) bool {
	switch r.Outcome {
	case store.ReviewRoundPending, store.ReviewRoundFailed, store.ReviewRoundStopped:
		return r.Verdict == ""
	default:
		return false
	}
}

func attemptedBy(attempts []store.ReviewAttempt, runID string) bool {
	return slices.ContainsFunc(attempts, func(a store.ReviewAttempt) bool { return a.RunID == runID })
}

func roundOpen(c store.CycleOutcome, i int, groups store.ReviewGroups) bool {
	reviews := groups.Records[i].Reviews
	r, last, entered := c.ReviewRounds[i], lastRunID(c), enteredPhase(c) == timeReview
	if c.Status != store.TaskRunning || !verdictMissing(r) {
		return false
	}
	current := r.Outcome == store.ReviewRoundPending
	if r.RunID != last {
		current = entered || attemptedBy(reviews, last)
	}
	if !current {
		return false
	}
	if n := len(reviews); n > 0 && attemptVerdict(reviews[n-1]) != "" && !entered {
		return false
	}
	for j, later := range c.ReviewRounds {
		if later.StartedAt.After(r.StartedAt) && groups.Records[j].Record != groups.Records[i].Record {
			return false
		}
	}
	for _, t := range c.Transitions {
		if t.Time.After(r.StartedAt) && t.Stage != store.StagePreparingWorktree && runningTransition(t) && store.StepPhase(t.StageID, t.Stage) != timeReview {
			return false
		}
	}
	for _, a := range c.Attempts {
		for _, s := range a.Steps {
			if s.StartedAt != nil && s.StartedAt.After(r.StartedAt) && stepPhase(s) != timeReview {
				return false
			}
		}
		if a.Active != nil && stepPhase(*a.Active) != timeReview {
			return false
		}
	}
	return true
}

func runningTransition(t store.CycleTransition) bool {
	return t.Outcome == "" || t.Outcome == store.StatusRunning
}

func lastRunID(c store.CycleOutcome) string {
	if len(c.Attempts) == 0 {
		return ""
	}
	return c.Attempts[len(c.Attempts)-1].RunID
}

func enteredPhase(c store.CycleOutcome) string {
	if c.Status != store.TaskRunning || len(c.Transitions) == 0 {
		return ""
	}
	t := c.Transitions[len(c.Transitions)-1]
	phase := store.StepPhase(t.StageID, t.Stage)
	if t.RunID != lastRunID(c) || !runningTransition(t) || phase == timeOther {
		return ""
	}
	for _, a := range c.Attempts {
		if a.Active != nil {
			return ""
		}
		for _, s := range a.Steps {
			if stepPhase(s) == phase && (s.StartedAt == nil || !s.StartedAt.Before(t.Time) || s.FinishedAt != nil && s.FinishedAt.After(t.Time)) {
				return ""
			}
		}
	}
	return phase
}
