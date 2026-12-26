package dashboard

import (
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/store"
)

type clockView struct {
	ISO       string
	Text      string
	Full      string
	Reference string
}

func newClock(t, reference time.Time) clockView {
	if t.IsZero() {
		return clockView{}
	}
	full := newTime(t)
	v := clockView{ISO: full.ISO, Full: full.Text, Text: t.UTC().Format("2006-01-02 15:04 UTC"), Reference: newTime(reference).ISO}
	if !reference.IsZero() && t.UTC().Format(store.DayLayout) == reference.UTC().Format(store.DayLayout) {
		v.Text = t.UTC().Format("15:04 UTC")
	}
	return v
}

type slotWaitView struct {
	Provider    string
	ReasonLabel string
	Resumes     clockView
	Deadline    string
}

type aheadView struct {
	Name    string
	Window  string
	Percent string
	LimitAt clockView
}

type attentionView struct {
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
	FreeSlots string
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

func newNow(snap *store.Snapshot, cards []slotView, entries []providerEntry, live bool) nowView {
	limits := store.CloneProviderLimits(snap.ProviderLimits)
	labels := newGroupLabels(limits)
	addSlotWaits(cards, entries, labels, snap.GeneratedAt, live)
	now := nowView{
		FreeSlots: freeSlots(cards),
		Limits:    newLimitRows(limits, entries, labels, snap.GeneratedAt, live),
		Today:     newToday(snap.Aggregates.ByDay, snap.GeneratedAt),
	}
	now.Attention = newAttention(cards, now.Limits)
	return now
}

func addSlotWaits(cards []slotView, entries []providerEntry, labels groupLabels, at time.Time, live bool) {
	waits := map[int]*slotWaitView{}
	for _, e := range entries {
		if !e.waiting() {
			continue
		}
		wait := &slotWaitView{Provider: labels.paused(e), ReasonLabel: newPause(e).ReasonLabel, Resumes: newClock(e.NextAttempt, at)}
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

func freeSlots(cards []slotView) string {
	var free []string
	for _, c := range cards {
		if c.State == slotFree {
			free = append(free, strconv.Itoa(c.Slot))
		}
	}
	switch len(free) {
	case 0:
		return ""
	case 1:
		return "Slot " + free[0]
	default:
		return "Slots " + strings.Join(free, ", ")
	}
}

func newAttention(cards []slotView, rows []limitRowView) *attentionView {
	var v attentionView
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
	if len(v.Slots) == 0 && len(v.Ahead) == 0 {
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
		cost.Text = compactCost(*total)
	}
	if total := today.Usage.InputTokens.Total; total != nil {
		input.Text = compactCount(*total)
	}
	if total := today.Usage.OutputTokens.Total; total != nil {
		output.Text = compactCount(*total)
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
			}
		}
	}
}

func frozenCard(card slotView) *slotView {
	card.Activity = ""
	if card.Wait != nil {
		wait := *card.Wait
		wait.Deadline = ""
		card.Wait = &wait
	}
	return &card
}
