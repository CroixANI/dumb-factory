package dashboard

import (
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

type slotWaitView struct {
	Provider    string
	ReasonLabel string
	Resumes     panel.Clock
	Deadline    string
}

type aheadView struct {
	Name    string
	Window  string
	Percent string
	LimitAt panel.Clock
}

type attentionView struct {
	Owner *ownerPRsView
	Slots []slotView
	Ahead []aheadView
}

type todayView struct {
	Day          string
	Runs         int
	Outcomes     []outcomeView
	Cost         statView
	Input        statView
	Output       statView
	SameCoverage bool
	AvgStep      statView
}

type nowView struct {
	Attention *attentionView
	Limits    []limitRowView
	Today     todayView
}

func withLivePauses(snap *store.Snapshot, entries []providerEntry) *store.Snapshot {
	var resolved store.Snapshot
	if snap != nil {
		resolved = *snap
	}
	resolved.Availability = nil
	for _, e := range entries {
		resolved.Availability = append(resolved.Availability, store.ProviderAvailability{Provider: e.Provider, Status: e.Status, Slots: e.WaitingSlots})
	}
	return &resolved
}

func newNow(snap *store.Snapshot, cards []slotView, entries []providerEntry, owner *ownerPRsView, live bool) nowView {
	limits := store.CloneProviderLimits(snap.ProviderLimits)
	labels := panel.NewGroupLabels(limits)
	addSlotWaits(cards, entries, labels, snap.GeneratedAt, live)
	now := nowView{
		Limits: newLimitRows(limits, entries, snap.GeneratedAt, live),
		Today:  newToday(snap.Aggregates.ByDay, snap.GeneratedAt),
	}
	now.Attention = newAttention(owner, cards, now.Limits)
	return now
}

func addSlotWaits(cards []slotView, entries []providerEntry, labels panel.GroupLabels, at time.Time, live bool) {
	waits := map[int]*slotWaitView{}
	for _, e := range entries {
		if !e.waiting() {
			continue
		}
		wait := &slotWaitView{Provider: labels.Name(e.Provider, e.Groups), ReasonLabel: newPause(e).ReasonLabel, Resumes: panel.NewClock(e.NextAttempt, at)}
		if live {
			wait.Deadline = wait.Resumes.ISO
		}
		for _, slot := range e.WaitingSlots {
			if waits[slot] == nil {
				waits[slot] = wait
			}
		}
	}
	for i := range cards {
		if cards[i].PausedBy != "" {
			cards[i].Wait = waits[cards[i].Slot]
		}
	}
}

func newAttention(owner *ownerPRsView, cards []slotView, rows []limitRowView) *attentionView {
	v := attentionView{}
	if owner != nil && len(owner.PRs) > 0 {
		v.Owner = owner
	}
	for _, c := range cards {
		if c.Wait != nil {
			v.Slots = append(v.Slots, c)
		}
	}
	for _, r := range rows {
		for _, w := range r.Windows {
			if w.Ahead {
				v.Ahead = append(v.Ahead, aheadView{Name: r.Name, Window: w.Label, Percent: w.Percent, LimitAt: w.LimitAt})
			}
		}
	}
	if v.Owner == nil && len(v.Slots) == 0 && len(v.Ahead) == 0 {
		return nil
	}
	return &v
}

func newToday(days []store.DayUsage, at time.Time) todayView {
	var today store.DayUsage
	if !at.IsZero() {
		today.Day = at.UTC().Format(store.DayLayout)
	}
	for _, d := range days {
		if today.Day != "" && d.Day == today.Day {
			today = d
		}
	}
	cost, input, output := costMetric(today.Usage.CostUSD), countMetric(today.Usage.InputTokens), countMetric(today.Usage.OutputTokens)
	if total := today.Usage.CostUSD.Total; total != nil {
		cost.Text = panel.CompactCost(*total)
	}
	return todayView{
		Day:          today.Day,
		Runs:         today.Runs.Total,
		Outcomes:     todayOutcomes(today.Runs),
		Cost:         metricStat("Cost (USD)", cost),
		Input:        metricStat("Tokens in", input),
		Output:       metricStat("Tokens out", output),
		SameCoverage: input.Measured == output.Measured && input.Eligible == output.Eligible,
		AvgStep:      durationStat("Average step", newUsage("today", today.Usage)),
	}
}

func todayOutcomes(c store.RunCounts) []outcomeView {
	var out []outcomeView
	add := func(status store.TaskStatus, count int) {
		out = append(out, outcomeView{Outcome: string(status), Glyph: outcomeGlyph(string(status)), Count: count})
	}
	add(store.TaskSucceeded, c.Succeeded)
	add(store.TaskFailed, c.Failed)
	add(store.TaskEscalated, c.Escalated)
	add(store.TaskInterrupted, c.Interrupted)
	if c.Running > 0 {
		add(store.TaskRunning, c.Running)
	}
	if c.Other > 0 {
		add(store.TaskUnknown, c.Other)
	}
	return out
}

func addTaskSlots(pages []taskPageView, cards []slotView) {
	for i := range pages {
		for j := range cards {
			if cards[j].CycleID != "" && cards[j].CycleID == pages[i].CycleID {
				pages[i].Slot, pages[i].Card = cards[j].Slot, frozenCard(cards[j])
				if cards[j].PausedBy != "" {
					pages[i].Time.markPaused()
				}
			}
		}
	}
}

func addTaskWaits(pages []taskPageView, cards []waitingView) {
	since := map[string]panel.Time{}
	for _, c := range cards {
		since[c.CycleID] = c.Since
	}
	for i := range pages {
		pages[i].WaitingSince = since[pages[i].CycleID]
	}
}

func frozenCard(card slotView) *slotView {
	if card.Wait != nil {
		wait := *card.Wait
		wait.Deadline = ""
		card.Wait = &wait
	}
	return &card
}
