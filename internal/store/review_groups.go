package store

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

const noRecord = -1

type ReviewGroups struct {
	Total        int
	FirstVerdict string
	Records      []LogicalRound
	Rounds       []LogicalRound
}

type ReviewAttempt struct {
	StepAttempt
	RunID  string
	Active bool
}

type LogicalRound struct {
	number  int
	prURL   string
	Record  int
	Reviews []ReviewAttempt
	Fixes   []ReviewAttempt
}

type roundEvent struct {
	at      time.Time
	pass    string
	verdict bool
	round   LogicalRound
}

func GroupReviewRounds(c CycleOutcome) ReviewGroups {
	var groups ReviewGroups
	events := executionEvents(c)
	executed := map[int]bool{noRecord: true}
	for _, e := range events {
		if e.pass == "" {
			executed[e.round.Record] = true
		}
	}
	for i, r := range c.ReviewRounds {
		id := recordID(c.ReviewRounds, i)
		if !executed[id] {
			events = append(events, roundEvent{at: r.StartedAt, verdict: r.Verdict != "",
				round: LogicalRound{number: r.Round, prURL: r.PRURL, Record: id}})
		}
	}
	slices.SortStableFunc(events, func(a, b roundEvent) int { return a.at.Compare(b.at) })
	rounds := logicalRounds(events)

	groups.Rounds = rounds
	groups.Total = max(c.Steps.ReviewRounds, len(rounds))
	for i, record := range c.ReviewRounds {
		id := recordID(c.ReviewRounds, i)
		group := LogicalRound{Record: id}
		if n := slices.IndexFunc(rounds, func(r LogicalRound) bool { return r.Record == id }); n >= 0 {
			group = rounds[n]
		}
		groups.Records = append(groups.Records, group)
		if len(rounds) > 0 && rounds[0].Record == id && record.Round == 1 && knownReviewVerdict(record.Verdict) {
			groups.FirstVerdict = record.Verdict
		}
	}
	return groups
}

func executionEvents(c CycleOutcome) []roundEvent {
	out := make([]roundEvent, 0, c.Steps.Started)
	for _, a := range c.Attempts {
		previous, repairs := "", 0
		add := func(s StepAttempt, active bool) {
			label := StepLabel(s.StageID, Stage(s.Role))
			if label != previous && label == stageIDLabels[StageIDConflictRepair] {
				repairs++
			}
			previous = label
			phase := labelPhase(label)
			if phase == StepPhaseOther {
				return
			}
			e := roundEvent{at: a.StartedAt, round: LogicalRound{number: s.Round, prURL: a.PRURL, Record: executedRecord(c, a, s)}}
			if s.StartedAt != nil {
				e.at = *s.StartedAt
			}
			attempt := ReviewAttempt{StepAttempt: s, RunID: a.RunID, Active: active}
			if phase == StepPhaseReview {
				e.round.Reviews = []ReviewAttempt{attempt}
			} else {
				e.pass = codePassKey(a, s, label, repairs)
			}
			if label == stageIDLabels[fixStageID] {
				e.round.Fixes = []ReviewAttempt{attempt}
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

func codePassKey(a RunAttempt, s StepAttempt, label string, repairs int) string {
	switch {
	case s.OccurrenceID != "":
		return s.OccurrenceID
	case label == stageIDLabels[StageIDConflictRepair]:
		return label + "/" + a.RunID + "/" + strconv.Itoa(repairs)
	default:
		return label + "/" + strconv.Itoa(s.Round)
	}
}

func executedRecord(c CycleOutcome, a RunAttempt, s StepAttempt) int {
	for i := len(c.ReviewRounds) - 1; i >= 0; i-- {
		r := c.ReviewRounds[i]
		if r.Round == s.Round && prsAgree(r.PRURL, a.PRURL) && (s.StartedAt == nil || !s.StartedAt.Before(r.StartedAt)) {
			return recordID(c.ReviewRounds, i)
		}
	}
	return noRecord
}

func recordID(records []CycleReviewRound, i int) int {
	return slices.IndexFunc(records, func(r CycleReviewRound) bool { return sameRound(r, records[i]) })
}

func sameRound(a, b CycleReviewRound) bool {
	return a.Round == b.Round && strings.EqualFold(a.HeadSHA, b.HeadSHA) && prsAgree(a.PRURL, b.PRURL)
}

func prsAgree(a, b string) bool {
	return a == "" || b == "" || SamePR(a, b)
}

func logicalRounds(events []roundEvent) []LogicalRound {
	var rounds []LogicalRound
	passes, codeSinceReview := map[string]bool{}, false
	for _, e := range events {
		i := latestRound(rounds, e.round)
		if e.pass != "" {
			codeSinceReview = codeSinceReview || !passes[e.pass]
			passes[e.pass] = true
			if i >= 0 {
				rounds[i].Fixes = append(rounds[i].Fixes, e.round.Fixes...)
			}
			continue
		}
		if e.verdict && i >= 0 && rounds[i].Record == noRecord {
			rounds[i].Record = e.round.Record
			continue
		}
		if i < 0 || codeSinceReview {
			rounds = append(rounds, e.round)
		} else {
			rounds[i].Reviews = append(rounds[i].Reviews, e.round.Reviews...)
			if rounds[i].Record == noRecord {
				rounds[i].Record = e.round.Record
			}
		}
		codeSinceReview = false
	}
	return rounds
}

func latestRound(rounds []LogicalRound, r LogicalRound) int {
	for i := len(rounds) - 1; i >= 0; i-- {
		if rounds[i].number == r.number && prsAgree(rounds[i].prURL, r.prURL) &&
			(rounds[i].Record == r.Record || rounds[i].Record == noRecord || r.Record == noRecord) {
			return i
		}
	}
	return -1
}
