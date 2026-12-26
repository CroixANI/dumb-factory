package dashboard

import (
	"slices"
	"strconv"

	"dumb-factory/internal/store"
)

const (
	historyAll       = "all"
	historySucceeded = "succeeded"
	historyFailed    = "failed"
	historyOther     = "other"
)

const historyPageSize = 10

type historyFilterView struct {
	Key     string
	Label   string
	Pressed bool
}

func historyFilters() []historyFilterView {
	return []historyFilterView{
		{Key: historyAll, Label: "All", Pressed: true},
		{Key: historySucceeded, Label: "Succeeded"},
		{Key: historyFailed, Label: "Failed"},
		{Key: historyOther, Label: "Other"},
	}
}

func historyGroup(status string) string {
	switch store.TaskStatus(status) {
	case store.TaskSucceeded:
		return historySucceeded
	case store.TaskFailed:
		return historyFailed
	default:
		return historyOther
	}
}

func outcomeGlyph(status string) string {
	switch store.TaskStatus(status) {
	case store.TaskSucceeded:
		return "✓"
	case store.TaskFailed:
		return "✕"
	case store.TaskEscalated:
		return "↑"
	case store.TaskInterrupted:
		return "⊘"
	case store.TaskWaiting:
		return "‖"
	case store.TaskRunning:
		return "●"
	default:
		return "?"
	}
}

func historyEntries(history []store.CycleOutcome, limit int) []taskView {
	var out []taskView
	for i, c := range history {
		if i >= limit {
			break
		}
		v := newTask(c)
		v.Order = i + 1
		v.TaskLink = "history:" + c.CycleID
		v.Group = historyGroup(v.Status)
		out = append(out, v)
	}
	ranked := make([]int, 0, len(out))
	for i := range out {
		if out[i].Started.ISO != "" {
			ranked = append(ranked, i)
		}
	}
	slices.SortStableFunc(ranked, func(a, b int) int {
		return history[a].StartedAt.Compare(history[b].StartedAt)
	})
	for rank, i := range ranked {
		out[i].StartRank = rank + 1
	}
	return out
}

func prLabel(c store.CycleOutcome) string {
	if c.PRURL == "" {
		return ""
	}
	for _, p := range c.PRs {
		if p.URL == c.PRURL && p.Number > 0 {
			return "PR #" + strconv.Itoa(p.Number)
		}
	}
	return c.PRURL
}

func taskStage(c store.CycleOutcome) string {
	if key := c.Rail.LastStage; key != "" {
		if label := railLabels[key]; label != "" {
			return label
		}
		return string(key)
	}
	for i := len(c.Attempts) - 1; i >= 0; i-- {
		if stage := attemptStage(c.Attempts[i]); stage != "" {
			return stage
		}
	}
	return ""
}

func attemptStage(a store.RunAttempt) string {
	if a.Active != nil && a.Active.StageID != "" {
		return stepLabel(a.Active.StageID, "")
	}
	for i := len(a.Steps) - 1; i >= 0; i-- {
		if id := a.Steps[i].StageID; id != "" {
			return stepLabel(id, "")
		}
	}
	switch a.Stage {
	case "", store.StageCompleted, store.StageEscalated, store.StageFailed:
		return ""
	}
	return stepLabel("", a.Stage)
}

func taskProviders(c store.CycleOutcome) []string {
	var out []string
	add := func(s store.StepAttempt) {
		if s.WorkerID == store.WorkerHost || s.Provider == "" || s.Provider == store.WorkerHost || slices.Contains(out, s.Provider) {
			return
		}
		out = append(out, s.Provider)
	}
	for _, a := range c.Attempts {
		for _, s := range a.Steps {
			add(s)
		}
		if a.Active != nil {
			add(*a.Active)
		}
	}
	return out
}
