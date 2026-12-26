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
