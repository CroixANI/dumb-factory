package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/store"
)

const noRecord = -1

type roundHistory struct {
	total      int
	details    int
	open       []bool
	unexecuted bool
}

type logicalRound struct {
	number   int
	prURL    string
	record   int
	executed bool
}

type roundEvent struct {
	at      time.Time
	pass    string
	review  bool
	active  bool
	verdict bool
	round   logicalRound
}

func newRoundHistory(c store.CycleOutcome) roundHistory {
	h := roundHistory{open: make([]bool, len(c.ReviewRounds))}
	events := executionEvents(c)
	executed, active := map[int]bool{}, map[int]bool{}
	for _, e := range events {
		if e.review && e.round.record != noRecord {
			executed[e.round.record] = true
			active[e.round.record] = active[e.round.record] || e.active
		}
	}
	openRecords := map[int]bool{}
	for i, r := range c.ReviewRounds {
		id := recordID(c.ReviewRounds, i)
		if id == i {
			h.details++
		}
		if !executed[id] {
			events = append(events, roundEvent{at: r.StartedAt, review: true, verdict: r.Verdict != "",
				round: logicalRound{number: r.Round, prURL: r.PRURL, record: id}})
		}
		h.open[i] = roundOpen(c, i, active[id])
		openRecords[id] = openRecords[id] || h.open[i]
	}
	slices.SortStableFunc(events, func(a, b roundEvent) int { return a.at.Compare(b.at) })
	rounds := logicalRounds(events)
	h.total = max(c.Steps.ReviewRounds, len(rounds))
	for _, r := range rounds {
		h.unexecuted = h.unexecuted || !r.executed && !openRecords[r.record]
	}
	return h
}

func executionEvents(c store.CycleOutcome) []roundEvent {
	var out []roundEvent
	for _, a := range c.Attempts {
		previous, repairs := "", 0
		add := func(s store.StepAttempt, active bool) {
			label := stepLabel(s.StageID, store.Stage(s.Role))
			if label != previous && label == stageIDLabels[store.StageIDConflictRepair] {
				repairs++
			}
			previous = label
			e := roundEvent{at: a.StartedAt, active: active}
			if s.StartedAt != nil {
				e.at = *s.StartedAt
			}
			switch labelPhase(label) {
			case timeReview:
				e.review = true
				e.round = logicalRound{number: s.Round, prURL: a.PRURL, record: executedRecord(c, a, s), executed: true}
			case timeCode:
				e.pass = codePassKey(a, s, label, repairs)
			default:
				return
			}
			out = append(out, e)
		}
		for _, s := range a.Steps {
			add(s, false)
		}
		if a.Active != nil {
			add(*a.Active, true)
		}
	}
	return out
}

func codePassKey(a store.RunAttempt, s store.StepAttempt, label string, repairs int) string {
	switch {
	case s.OccurrenceID != "":
		return s.OccurrenceID
	case label == stageIDLabels[store.StageIDConflictRepair]:
		return label + "/" + a.RunID + "/" + strconv.Itoa(repairs)
	default:
		return label + "/" + strconv.Itoa(s.Round)
	}
}

func executedRecord(c store.CycleOutcome, a store.RunAttempt, s store.StepAttempt) int {
	for i := len(c.ReviewRounds) - 1; i >= 0; i-- {
		r := c.ReviewRounds[i]
		if r.Round == s.Round && prsAgree(r.PRURL, a.PRURL) && (s.StartedAt == nil || !s.StartedAt.Before(r.StartedAt)) {
			return recordID(c.ReviewRounds, i)
		}
	}
	return noRecord
}

func recordID(records []store.CycleReviewRound, i int) int {
	return slices.IndexFunc(records, func(r store.CycleReviewRound) bool {
		return r.Round == records[i].Round && strings.EqualFold(r.HeadSHA, records[i].HeadSHA) && prsAgree(r.PRURL, records[i].PRURL)
	})
}

func prsAgree(a, b string) bool {
	return a == "" || b == "" || store.SamePR(a, b)
}

func logicalRounds(events []roundEvent) []logicalRound {
	var rounds []logicalRound
	passes, codeSinceReview := map[string]bool{}, false
	for _, e := range events {
		if !e.review {
			codeSinceReview = codeSinceReview || !passes[e.pass]
			passes[e.pass] = true
			continue
		}
		i := latestRound(rounds, e.round)
		if e.verdict && i >= 0 && rounds[i].record == noRecord {
			rounds[i].record = e.round.record
			continue
		}
		if i < 0 || codeSinceReview {
			rounds = append(rounds, e.round)
		} else {
			rounds[i].executed = rounds[i].executed || e.round.executed
			if rounds[i].record == noRecord {
				rounds[i].record = e.round.record
			}
		}
		codeSinceReview = false
	}
	return rounds
}

func latestRound(rounds []logicalRound, r logicalRound) int {
	for i := len(rounds) - 1; i >= 0; i-- {
		if rounds[i].number == r.number && prsAgree(rounds[i].prURL, r.prURL) &&
			(rounds[i].record == r.record || rounds[i].record == noRecord || r.record == noRecord) {
			return i
		}
	}
	return -1
}

func roundOpen(c store.CycleOutcome, i int, active bool) bool {
	r := c.ReviewRounds[i]
	if c.Status != store.TaskRunning || r.Outcome != store.ReviewRoundPending || !active && r.RunID != lastRunID(c) {
		return false
	}
	for j, later := range c.ReviewRounds {
		if later.StartedAt.After(r.StartedAt) && recordID(c.ReviewRounds, j) != recordID(c.ReviewRounds, i) {
			return false
		}
	}
	for _, t := range c.Transitions {
		if t.Time.After(r.StartedAt) && labelPhase(stepLabel(t.StageID, t.Stage)) != timeReview {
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
	phase := labelPhase(stepLabel(t.StageID, t.Stage))
	if t.RunID != lastRunID(c) || t.Outcome != "" && t.Outcome != store.StatusRunning || phase == timeOther {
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
