package dashboard

import (
	"strconv"
	"strings"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const (
	factoryStopping = "stopping"
	factoryStopped  = "stopped"
)

type factoryStateView struct {
	State   string
	Word    string
	Glyph   string
	Since   panel.Time
	Working int
	Slots   string
}

func newFactoryState(snap *store.Snapshot, cards []slotView) *factoryStateView {
	switch snap.Status {
	case store.ProcessDraining:
		v := &factoryStateView{State: factoryStopping, Word: "Stopping", Glyph: "◐", Since: newTimePtr(snap.DrainingSince)}
		var working []int
		var outside []panel.OutsideWork
		for _, c := range cards {
			switch {
			case c.Outside != nil:
				outside = append(outside, *c.Outside)
			case c.State != slotFree:
				working = append(working, c.Slot)
			}
		}
		v.Working, v.Slots = len(working)+len(outside), workList(working, outside)
		return v
	case store.ProcessStopped:
		return &factoryStateView{State: factoryStopped, Word: "Stopped", Glyph: "○", Since: panel.NewTime(snap.GeneratedAt)}
	}
	return nil
}

func workList(slots []int, outside []panel.OutsideWork) string {
	list := slotList(slots)
	for _, work := range outside {
		if list == "" {
			list = work.Label
			continue
		}
		list += " and " + work.Noun
	}
	return list
}

func slotList(slots []int) string {
	labels := make([]string, 0, len(slots))
	for _, slot := range slots {
		labels = append(labels, strconv.Itoa(slot))
	}
	switch len(labels) {
	case 0:
		return ""
	case 1:
		return "Slot " + labels[0]
	default:
		return "Slots " + strings.Join(labels, ", ")
	}
}
