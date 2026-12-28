package store

import "time"

type DrainReport struct {
	Since     time.Time
	Started   bool
	Finished  []SlotState
	Remaining []SlotState
}

type drainState struct {
	since    time.Time
	reported bool
	busy     []SlotState
}

func (d *drainState) observe(st FactoryState) (DrainReport, bool) {
	remaining := busySlots(st.SlotActivity)
	report := DrainReport{Since: d.since, Started: !d.reported, Remaining: remaining}
	for _, before := range d.busy {
		if !containsSlotRun(remaining, before) {
			report.Finished = append(report.Finished, before)
		}
	}
	d.reported, d.busy = true, remaining
	return report, report.Started || len(report.Finished) > 0
}

func busySlots(slots []SlotState) []SlotState {
	var busy []SlotState
	for _, s := range slots {
		if s.Busy {
			s.StartedAt, s.StageSince = clonePtr(s.StartedAt), clonePtr(s.StageSince)
			busy = append(busy, s)
		}
	}
	return busy
}

func containsSlotRun(slots []SlotState, want SlotState) bool {
	for _, s := range slots {
		if s.Slot == want.Slot && s.RunID == want.RunID {
			return true
		}
	}
	return false
}
