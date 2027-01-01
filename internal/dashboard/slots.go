package dashboard

import (
	"strconv"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const slotFree = "free"

type railStageView struct {
	Key     string
	Label   string
	State   string
	Glyph   string
	Count   string
	Current bool
}

type railView struct {
	Key    string
	Focus  string
	Stages []railStageView
	CI     string
}

type slotView struct {
	Slot       int
	State      string
	Glyph      string
	StateLabel string
	PausedBy   string
	RunID      string
	CycleID    string
	TaskLink   string
	Target     string
	Title      string
	Outside    *panel.OutsideWork
	PRURL      string
	PRLabel    string
	AwaitsPR   bool
	Publishing bool
	Turn       int
	Started    panel.Time
	Elapsed    string
	Repair     string
	Rail       *railView
	Wait       *slotWaitView
	Hold       *ownerPRView
}

type elapsedView struct {
	Since   string
	Elapsed string
}

func (v slotView) Clock() elapsedView {
	return elapsedView{Since: v.Started.ISO, Elapsed: v.Elapsed}
}

func (v waitingView) Clock() elapsedView {
	return elapsedView{Since: v.Since.ISO, Elapsed: v.Elapsed}
}

type waitingView struct {
	RunID    string
	Named    bool
	CycleID  string
	TaskLink string
	Target   string
	Title    string
	PRURL    string
	PRLabel  string
	Since    panel.Time
	Elapsed  string
	Rail     railView
}

var railLabels = map[store.RailStageKey]string{
	store.RailPrepare: "Prepare",
	store.RailCode:    "Code",
	store.RailArchive: "Archive",
	store.RailPR:      "PR",
	store.RailReview:  "Review",
	store.RailReady:   "Ready",
	store.RailMerge:   "Merge",
}

var railGlyphs = map[store.RailState]string{
	store.RailPending: "○",
	store.RailActive:  "●",
	store.RailWaiting: "‖",
	store.RailDone:    "✓",
	store.RailFailed:  "✕",
	store.RailStopped: "■",
	store.RailSkipped: "–",
	store.RailUnknown: "?",
}

var repairLabels = map[string]string{
	store.RepairReviewFeedback: "Review fix",
	store.RepairConflict:       "Conflict repair",
}

func newRail(key string, r store.StageRail) railView {
	v := railView{Key: key, Focus: string(r.Active)}
	if v.Focus == "" {
		v.Focus = string(r.LastStage)
	}
	for _, s := range r.Stages {
		state := s.State
		if railGlyphs[state] == "" {
			state = store.RailUnknown
		}
		label := railLabels[s.Key]
		if label == "" {
			label = string(s.Key)
		}
		st := railStageView{
			Key: string(s.Key), Label: label, State: string(state), Glyph: railGlyphs[state],
			Current: r.Active != "" && s.Key == r.Active,
		}
		if s.Count > 1 {
			st.Count = "(" + strconv.Itoa(s.Count) + ")"
			if s.Key == store.RailReview {
				st.Count = "×" + strconv.Itoa(s.Count)
			}
		}
		v.Stages = append(v.Stages, st)
	}
	if r.CI != nil && r.CI.Conclusion != "" {
		v.CI = r.CI.Conclusion
	}
	return v
}

func cardCycle(snap *store.Snapshot, id string, issue int, workflow string) store.CycleOutcome {
	if c, ok := snap.Tasks.Cycle(id); ok {
		return c
	}
	return store.CycleOutcome{CycleID: id, IssueNumber: issue, Kind: workflow}
}

func cardTitle(title, archive string) string {
	if title != "" {
		return title
	}
	return archive
}

func newSlots(snap *store.Snapshot, slots int) []slotView {
	cards := store.ProjectSlots(snap, slots)
	out := make([]slotView, 0, len(cards))
	for _, c := range cards {
		out = append(out, newSlot(snap, c))
	}
	return out
}

func newSlot(snap *store.Snapshot, c store.SlotCard) slotView {
	v := slotView{Slot: c.Slot, State: slotFree, Glyph: "○", StateLabel: slotFree}
	if !c.Busy {
		return v
	}
	v.State, v.Glyph, v.StateLabel = "running", "●", "running"
	if c.PausedBy != "" {
		v.State, v.Glyph, v.StateLabel = "waiting", "‖", "waiting"
	}
	cycle := cardCycle(snap, c.CycleID, c.IssueNumber, c.Workflow)
	v.PausedBy, v.RunID, v.CycleID, v.PRURL = c.PausedBy, c.RunID, c.CycleID, c.PRURL
	v.PRLabel = prLabel(store.CycleOutcome{PRURL: c.PRURL})
	if c.CycleID != "" {
		v.TaskLink = "slot:" + strconv.Itoa(c.Slot) + ":" + c.CycleID
	}
	v.Target, v.Title = cycleTarget(cycle), cardTitle(c.Title, c.ArchiveChange)
	if c.Slot < 1 {
		outside := panel.NewOutsideWork(c.Workflow)
		v.Outside = &outside
	}
	if c.StartedAt != nil {
		v.Started = panel.NewTime(*c.StartedAt)
		v.Elapsed = elapsedText(*c.StartedAt, snap.GeneratedAt)
	}
	if r := activeRun(snap, c.RunID); r != nil {
		v.Turn = r.CurrentTurn
	}
	if c.Rail != nil {
		rail := newRail("slot:"+strconv.Itoa(c.Slot)+":"+c.CycleID, *c.Rail)
		v.Rail = &rail
		v.Repair = repairLabels[c.Rail.Repair]
		v.AwaitsPR = c.PRURL == "" && cycle.PRURL == "" && awaitsPR(*c.Rail)
		v.Publishing = v.AwaitsPR && c.Rail.Active == store.RailPR
	}
	return v
}

func newWaitingPRs(snap *store.Snapshot) []waitingView {
	cards := store.ProjectWaiting(snap)
	out := make([]waitingView, 0, len(cards))
	for _, c := range cards {
		cycle := cardCycle(snap, c.CycleID, c.IssueNumber, c.Workflow)
		v := waitingView{
			RunID: c.RunID, CycleID: c.CycleID, TaskLink: "waiting:" + c.CycleID, PRURL: c.PRURL,
			Title:   cardTitle(c.Title, cycle.ArchiveChange),
			Target:  cycleTarget(cycle),
			Named:   cycle.IssueNumber <= 0,
			Since:   newTimePtr(c.WaitingSince),
			PRLabel: prLabel(cycle),
			Rail:    newRail("waiting:"+c.CycleID, c.Rail),
		}
		if c.WaitingSince != nil {
			v.Elapsed = elapsedText(*c.WaitingSince, snap.GeneratedAt)
		}
		out = append(out, v)
	}
	return out
}

func countBusy(cards []slotView) (int, int) {
	busy, outside := 0, 0
	for _, c := range cards {
		switch {
		case c.Outside != nil:
			outside++
		case c.State != slotFree:
			busy++
		}
	}
	return busy, outside
}

func awaitsPR(r store.StageRail) bool {
	if r.Workflow != store.KindIssue || r.Repair != "" {
		return false
	}
	switch r.Active {
	case store.RailPrepare, store.RailCode, store.RailPR:
		pr, ok := r.Stage(store.RailPR)
		return ok && pr.State != store.RailDone
	}
	return false
}

func activeRun(snap *store.Snapshot, runID string) *store.RunSummary {
	for i := range snap.Active {
		if snap.Active[i].RunID == runID {
			return &snap.Active[i]
		}
	}
	return nil
}

func elapsedText(start, now time.Time) string {
	if now.IsZero() || now.Before(start) {
		return ""
	}
	return spacedDuration(now.Sub(start).Round(time.Second).Milliseconds())
}
