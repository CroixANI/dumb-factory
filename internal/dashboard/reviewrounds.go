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
	records    []recordedRound
	unexecuted bool
}

type recordedRound struct {
	open     bool
	pending  bool
	observed bool
	outcome  string
	worker   string
	reviews  []roundAttempt
	fixes    []roundAttempt
}

type roundAttempt struct {
	store.StepAttempt
	runID  string
	active bool
}

type logicalRound struct {
	number  int
	prURL   string
	record  int
	reviews []roundAttempt
	fixes   []roundAttempt
}

type roundEvent struct {
	at      time.Time
	pass    string
	verdict bool
	round   logicalRound
}

func newRoundHistory(c store.CycleOutcome) roundHistory {
	var h roundHistory
	events := executionEvents(c)
	executed := map[int]bool{noRecord: true}
	for _, e := range events {
		if e.pass == "" {
			executed[e.round.record] = true
		}
	}
	for i, r := range c.ReviewRounds {
		id := recordID(c.ReviewRounds, i)
		if id == i {
			h.details++
		}
		if !executed[id] {
			events = append(events, roundEvent{at: r.StartedAt, verdict: r.Verdict != "",
				round: logicalRound{number: r.Round, prURL: r.PRURL, record: id}})
		}
	}
	slices.SortStableFunc(events, func(a, b roundEvent) int { return a.at.Compare(b.at) })
	rounds := logicalRounds(events)
	openRecords := map[int]bool{}
	for i := range c.ReviewRounds {
		id := recordID(c.ReviewRounds, i)
		var round logicalRound
		if n := slices.IndexFunc(rounds, func(r logicalRound) bool { return r.record == id }); n >= 0 {
			round = rounds[n]
		}
		record := newRecordedRound(c, i, round)
		openRecords[id] = openRecords[id] || record.open
		h.records = append(h.records, record)
	}
	h.total = max(c.Steps.ReviewRounds, len(rounds))
	for _, r := range rounds {
		h.unexecuted = h.unexecuted || len(r.reviews) == 0 && !openRecords[r.record]
	}
	return h
}

func (h roundHistory) open() bool {
	return slices.ContainsFunc(h.records, func(r recordedRound) bool { return r.open })
}

func newRecordedRound(c store.CycleOutcome, i int, round logicalRound) recordedRound {
	r := c.ReviewRounds[i]
	v := recordedRound{
		open: roundOpen(c, i, round.reviews), outcome: r.Outcome, worker: joinWorker(r.Provider, r.Model),
		reviews: round.reviews, fixes: round.fixes,
	}
	if v.open {
		v.outcome, v.pending = store.ReviewRoundPending, !attemptedBy(round.reviews, lastRunID(c))
		return v
	}
	if r.Outcome == store.ReviewRoundPending {
		v.outcome = ""
	}
	if !verdictMissing(r) {
		return v
	}
	for n := len(round.reviews) - 1; n >= 0; n-- {
		a := round.reviews[n]
		verdict := attemptVerdict(a)
		if verdict == "" {
			continue
		}
		v.observed = true
		if v.outcome == "" || a.runID != r.RunID {
			v.outcome = verdict
			if v.worker == "" {
				v.worker = joinWorker(a.Provider, a.Model)
			}
		}
		break
	}
	return v
}

func attemptVerdict(a roundAttempt) string {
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

func attemptedBy(attempts []roundAttempt, runID string) bool {
	return slices.ContainsFunc(attempts, func(a roundAttempt) bool { return a.runID == runID })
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
			phase := labelPhase(label)
			if phase == timeOther {
				return
			}
			e := roundEvent{at: a.StartedAt, round: logicalRound{number: s.Round, prURL: a.PRURL, record: executedRecord(c, a, s)}}
			if s.StartedAt != nil {
				e.at = *s.StartedAt
			}
			attempt := []roundAttempt{{StepAttempt: s, runID: a.RunID, active: active}}
			if phase == timeReview {
				e.round.reviews = attempt
			} else {
				e.pass = codePassKey(a, s, label, repairs)
			}
			if label == stageIDLabels["fix"] {
				e.round.fixes = attempt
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
		i := latestRound(rounds, e.round)
		if e.pass != "" {
			codeSinceReview = codeSinceReview || !passes[e.pass]
			passes[e.pass] = true
			if i >= 0 {
				rounds[i].fixes = append(rounds[i].fixes, e.round.fixes...)
			}
			continue
		}
		if e.verdict && i >= 0 && rounds[i].record == noRecord {
			rounds[i].record = e.round.record
			continue
		}
		if i < 0 || codeSinceReview {
			rounds = append(rounds, e.round)
		} else {
			rounds[i].reviews = append(rounds[i].reviews, e.round.reviews...)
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

func roundOpen(c store.CycleOutcome, i int, reviews []roundAttempt) bool {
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
		if later.StartedAt.After(r.StartedAt) && recordID(c.ReviewRounds, j) != recordID(c.ReviewRounds, i) {
			return false
		}
	}
	for _, t := range c.Transitions {
		if t.Time.After(r.StartedAt) && t.Stage != store.StagePreparingWorktree && runningTransition(t) && labelPhase(stepLabel(t.StageID, t.Stage)) != timeReview {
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
	phase := labelPhase(stepLabel(t.StageID, t.Stage))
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
