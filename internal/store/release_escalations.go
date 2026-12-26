package store

import (
	"slices"
	"sort"
	"strconv"
	"time"
)

const (
	MaxReleaseEscalations    = 1000
	StalledMilestoneFailures = 5
)

const (
	EscalationArchiveHeld      = "archive_held"
	EscalationMilestoneStalled = "milestone_stalled"
)

type ReleaseEscalation struct {
	MilestoneNumber int       `json:"milestone_number"`
	MilestoneTitle  string    `json:"milestone_title"`
	Reason          string    `json:"reason"`
	At              time.Time `json:"at"`
}

type stallUpdate struct {
	milestone int
	stall     *ReleaseEscalation
}

func (e ReleaseEscalation) description() string {
	switch e.Reason {
	case EscalationArchiveHeld:
		return "automation stopped on the archive pull request"
	case EscalationMilestoneStalled:
		return "milestone not completed after " + strconv.Itoa(StalledMilestoneFailures) + " attempts in a row"
	}
	return ""
}

func (e ReleaseEscalation) endedBy(latest *PublicationAttempt) bool {
	return latest != nil && attemptStart(*latest).After(e.At)
}

func (o ReleaseObservation) escalationsByTag() map[string][]ReleaseEscalation {
	titles := make(map[int]string, len(o.Milestones))
	for _, m := range o.Milestones {
		titles[m.Number] = m.Title
	}
	byTag := map[string][]ReleaseEscalation{}
	for _, e := range o.Escalations {
		title, known := titles[e.MilestoneNumber]
		if !known {
			title = e.MilestoneTitle
		}
		if tag, ok := leadingReleaseTag(title); ok {
			byTag[tag] = append(byTag[tag], e)
		}
	}
	return byTag
}

func (o ReleaseObservation) milestoneCoverage() SourceCoverage {
	c := o.Coverage.Milestones
	if c.State != CoverageComplete {
		return c
	}
	for _, e := range o.Escalations {
		if !slices.ContainsFunc(o.Milestones, func(m MilestoneRecord) bool { return m.Number == e.MilestoneNumber }) {
			c.State, c.Reason = CoveragePartial, CoverageReasonIncomplete
			break
		}
	}
	return c
}

func mergeEscalations(prev *ReleaseObservation, next ReleaseObservation, out *ReleaseObservation) {
	read := next.Coverage.Escalations
	holds, _ := escalationsWithReason(prev.Escalations, EscalationArchiveHeld)
	if read.State == CoverageComplete {
		known := holds
		var limited bool
		holds, limited = escalationsWithReason(next.Escalations, EscalationArchiveHeld)
		keepFirstSeen(holds, known)
		read = limitedCoverage(read, limited)
	}
	stalls, _ := escalationsWithReason(prev.Escalations, EscalationMilestoneStalled)
	out.Escalations = slices.DeleteFunc(append(holds, stalls...), endedByListing(next, *out))
	out.Coverage.Escalations = mergeCoverage(prev.Coverage.Escalations, read)
}

func keepFirstSeen(holds, known []ReleaseEscalation) {
	firstSeen := make(map[int]time.Time, len(known))
	for _, e := range known {
		firstSeen[e.MilestoneNumber] = e.At
	}
	for i, e := range holds {
		if at, ok := firstSeen[e.MilestoneNumber]; ok && at.Before(e.At) {
			holds[i].At = at
		}
	}
}

func endedByListing(next, merged ReleaseObservation) func(ReleaseEscalation) bool {
	checkedAt := next.Coverage.Milestones.CheckedAt
	closed := make(map[int]bool, len(next.Milestones))
	for _, m := range next.Milestones {
		if m.valid() {
			closed[m.Number] = m.State == milestoneClosed
		}
	}
	listed := make(map[int]bool, len(merged.Milestones))
	for _, m := range merged.Milestones {
		listed[m.Number] = true
	}
	conclusive := merged.Coverage.Milestones.State == CoverageComplete
	return func(e ReleaseEscalation) bool {
		if checkedAt == nil || checkedAt.Before(e.At) {
			return false
		}
		return closed[e.MilestoneNumber] || (conclusive && !listed[e.MilestoneNumber])
	}
}

func applyStallUpdate(prev *ReleaseObservation, u stallUpdate) (ReleaseObservation, bool) {
	if prev == nil {
		empty := mergeReleaseObservation(nil, ReleaseObservation{})
		prev = &empty
	}
	out := cloneReleaseObservation(*prev)
	holds, _ := escalationsWithReason(out.Escalations, EscalationArchiveHeld)
	stalls, _ := escalationsWithReason(out.Escalations, EscalationMilestoneStalled)
	if u.stall == nil {
		known := len(stalls)
		stalls = slices.DeleteFunc(stalls, func(e ReleaseEscalation) bool { return e.MilestoneNumber == u.milestone })
		if len(stalls) == known {
			return out, false
		}
	} else {
		added, _ := escalationsWithReason([]ReleaseEscalation{*u.stall}, EscalationMilestoneStalled)
		if len(added) == 0 {
			return out, false
		}
		stalls, _ = escalationsWithReason(append(stalls, added...), EscalationMilestoneStalled)
	}
	out.Escalations = append(holds, stalls...)
	out.Coverage.Milestones = out.milestoneCoverage()
	out.Coverage.PullRequests = out.pullRequestCoverage(out.Coverage.PullRequests, false)
	return out, true
}

func normalizeEscalations(in []ReleaseEscalation) ([]ReleaseEscalation, bool) {
	holds, limited := escalationsWithReason(in, EscalationArchiveHeld)
	stalls, _ := escalationsWithReason(in, EscalationMilestoneStalled)
	return append(holds, stalls...), limited
}

func escalationsWithReason(in []ReleaseEscalation, reason string) ([]ReleaseEscalation, bool) {
	byMilestone := make(map[int]ReleaseEscalation, len(in))
	for _, e := range in {
		e = cloneReleaseEscalation(e)
		_, tagged := leadingReleaseTag(e.MilestoneTitle)
		if e.Reason != reason || !tagged || e.MilestoneNumber <= 0 || e.At.IsZero() {
			continue
		}
		byMilestone[e.MilestoneNumber] = e
	}
	out := make([]ReleaseEscalation, 0, len(byMilestone))
	for _, e := range byMilestone {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MilestoneNumber < out[j].MilestoneNumber })
	if n := len(out) - MaxReleaseEscalations; n > 0 {
		return out[n:], true
	}
	return out, false
}

func limitedCoverage(c SourceCoverage, limited bool) SourceCoverage {
	if limited && c.State == CoverageComplete {
		c.State, c.Reason = CoveragePartial, CoverageReasonLimit
	}
	return c
}

func cloneReleaseEscalation(e ReleaseEscalation) ReleaseEscalation {
	e.MilestoneTitle = truncateUTF8(e.MilestoneTitle, MaxMilestoneTitleBytes)
	e.At = e.At.UTC()
	return e
}
