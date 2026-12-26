package dashboard

import (
	"dumb-factory/internal/store"
)

const (
	taskPlaceActive   = "In progress"
	taskPlaceWaiting  = "Waiting for merge"
	taskPlaceFinished = "Finished"
)

type taskPageView struct {
	CycleID     string
	Place       string
	Target      string
	TargetURL   string
	Title       string
	Status      string
	Glyph       string
	Reason      string
	Workflow    string
	PRURL       string
	PRLabel     string
	Branch      string
	Started     timeView
	Elapsed     string
	ElapsedOpen bool
}

func newTaskPage(c store.CycleOutcome, place string) taskPageView {
	v := taskPageView{
		CycleID:     c.CycleID,
		Place:       place,
		Target:      cycleTarget(c),
		TargetURL:   c.IssueURL,
		Title:       cardTitle(c.Title, c.ArchiveChange),
		Status:      string(c.Status),
		Reason:      string(c.Reason),
		Workflow:    c.Kind,
		PRURL:       c.PRURL,
		PRLabel:     prLabel(c),
		Branch:      c.Branch,
		Started:     newTime(c.StartedAt),
		Elapsed:     formatDuration(c.Timing.ElapsedMS),
		ElapsedOpen: c.Timing.ElapsedOpen,
	}
	if v.Status == "" {
		v.Status = string(store.TaskUnknown)
	}
	v.Glyph = outcomeGlyph(v.Status)
	if v.Branch == "" {
		v.Branch = lastBranch(c.Attempts)
	}
	return v
}

func lastBranch(attempts []store.RunAttempt) string {
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].Branch != "" {
			return attempts[i].Branch
		}
	}
	return ""
}

func newTaskPages(t store.TaskSummary, limit int) []taskPageView {
	history := t.History
	if len(history) > limit {
		history = history[:limit]
	}
	seen := map[string]bool{}
	var out []taskPageView
	add := func(cycles []store.CycleOutcome, place string) {
		for _, c := range cycles {
			if c.CycleID == "" || seen[c.CycleID] {
				continue
			}
			seen[c.CycleID] = true
			out = append(out, newTaskPage(c, place))
		}
	}
	add(t.Active, taskPlaceActive)
	add(t.Waiting, taskPlaceWaiting)
	add(history, taskPlaceFinished)
	return out
}
