package store

import (
	"slices"
	"sort"
	"strconv"
	"time"
)

const issuePathMarker = "/issues/"

var stageIDLabels = map[string]string{
	"implementation":      "Code",
	"review":              "Review",
	"fix":                 "Fix",
	"archive":             "Archive",
	StageIDConflictRepair: "Conflict repair",
	StageIDMergeWait:      "Merge",
	StageIDSetup:          "Setup",
	StageIDCheck:          "Check",
	StageIDCheckRepair:    "Check repair",
}

var stageLabels = map[Stage]string{
	StagePreparingWorktree: "Prepare",
	StageCoding:            "Code",
	StagePublishingPR:      "PR",
	StageReviewing:         "Review",
	StageFixing:            "Fix",
	StageWaitingMerge:      "Merge",
	StageArchiving:         "Archive",
	StageCompleted:         "Completed",
	StageEscalated:         "Escalated",
	StageFailed:            "Failed",
}

func StepLabel(stageID string, stage Stage) string {
	if label := stageIDLabels[stageID]; label != "" {
		return label
	}
	if label := stageLabels[stage]; label != "" {
		return label
	}
	switch {
	case stageID != "":
		return stageID
	case stage != "":
		return string(stage)
	default:
		return "unknown"
	}
}

const (
	StepPhaseCode   = "code"
	StepPhaseReview = "review"
	StepPhaseOther  = "other"
)

func StepPhase(stageID string, stage Stage) string {
	return labelPhase(StepLabel(stageID, stage))
}

func labelPhase(label string) string {
	switch label {
	case "Code", "Archive", "Fix", "Conflict repair":
		return StepPhaseCode
	case "Review":
		return StepPhaseReview
	default:
		return StepPhaseOther
	}
}

type StepCounts struct {
	Started        int `json:"started"`
	Finished       int `json:"finished"`
	Active         int `json:"active"`
	CodePasses     int `json:"code_passes"`
	ReviewRounds   int `json:"review_rounds"`
	ChangeRequests int `json:"change_requests"`
}

type CycleTransition struct {
	RunID string `json:"run_id"`
	StageTransition
}

type CycleReviewRound struct {
	RunID string `json:"run_id"`
	ReviewRound
}

func (s TaskSummary) Cycle(id string) (CycleOutcome, bool) {
	if id == "" {
		return CycleOutcome{}, false
	}
	for _, group := range [][]CycleOutcome{s.Active, s.Waiting, s.History} {
		for i := range group {
			if group[i].CycleID == id {
				return cloneCycleOutcome(group[i]), true
			}
		}
	}
	return CycleOutcome{}, false
}

func (c *CycleOutcome) project(runs []*RunSummary) {
	for _, r := range runs {
		if r.IssueTitle != "" {
			c.Title = r.IssueTitle
		}
		if r.Branch != "" {
			c.Branch = r.Branch
		}
		if r.ArchiveChange != "" {
			c.ArchiveChange = r.ArchiveChange
		}
	}
	c.IssueURL = IssueLink(c.Repository, c.IssueNumber)
	c.Transitions = cycleTransitions(runs)
	c.ReviewRounds = cycleReviewRounds(runs)
	rail, counts := buildStageRail(c, runs)
	c.Rail = rail
	for _, a := range c.Attempts {
		counts.Finished += len(a.Steps)
		if a.Active != nil {
			counts.Active++
		}
	}
	counts.Started = counts.Finished + counts.Active
	c.Steps = counts
}

func IssueLink(repo string, number int) string {
	name, ok := parseReviewRepository(repo)
	if !ok || number <= 0 {
		return ""
	}
	return githubLinkPrefix + name + issuePathMarker + strconv.Itoa(number)
}

func cycleTransitions(runs []*RunSummary) []CycleTransition {
	out := []CycleTransition{}
	for _, r := range runs {
		for _, t := range r.StageTransitions {
			t.Time = t.Time.UTC()
			out = append(out, CycleTransition{RunID: r.RunID, StageTransition: t})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	if extra := len(out) - MaxStageTransitions; extra > 0 {
		out = slices.Delete(out, 0, extra)
	}
	return out
}

func cycleReviewRounds(runs []*RunSummary) []CycleReviewRound {
	out := []CycleReviewRound{}
	for _, r := range runs {
		for _, rr := range r.ReviewRounds {
			next := CycleReviewRound{RunID: r.RunID, ReviewRound: cloneReviewRound(rr)}
			i := slices.IndexFunc(out, func(prev CycleReviewRound) bool { return prev.RunID != r.RunID && sameRound(prev, next) })
			if i < 0 {
				out = append(out, next)
				continue
			}
			out[i].ReviewRound = mergeRunRounds(out[i].ReviewRound, next.ReviewRound)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	if extra := len(out) - MaxReviewRoundSummaries; extra > 0 {
		out = slices.Delete(out, 0, extra)
	}
	return out
}

func cloneCycleReviewRounds(in []CycleReviewRound) []CycleReviewRound {
	if in == nil {
		return nil
	}
	out := make([]CycleReviewRound, len(in))
	for i, r := range in {
		out[i] = CycleReviewRound{RunID: r.RunID, ReviewRound: cloneReviewRound(r.ReviewRound)}
	}
	return out
}

type SlotCard struct {
	Slot          int        `json:"slot"`
	Busy          bool       `json:"busy"`
	PausedBy      string     `json:"paused_by,omitempty"`
	RunID         string     `json:"run_id,omitempty"`
	CycleID       string     `json:"cycle_id,omitempty"`
	Workflow      string     `json:"workflow,omitempty"`
	IssueNumber   int        `json:"issue_number,omitempty"`
	ArchiveChange string     `json:"archive_change,omitempty"`
	Title         string     `json:"title,omitempty"`
	PRURL         string     `json:"pr_url,omitempty"`
	Provider      string     `json:"provider,omitempty"`
	Model         string     `json:"model,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	Activity      string     `json:"activity,omitempty"`
	Rail          *StageRail `json:"rail,omitempty"`
}

type WaitingCard struct {
	CycleID      string     `json:"cycle_id"`
	RunID        string     `json:"run_id,omitempty"`
	Workflow     string     `json:"workflow"`
	IssueNumber  int        `json:"issue_number,omitempty"`
	Title        string     `json:"title,omitempty"`
	PRURL        string     `json:"pr_url,omitempty"`
	WaitingSince *time.Time `json:"waiting_since,omitempty"`
	Rail         StageRail  `json:"rail"`
}

func ProjectSlots(snap *Snapshot, slots int) []SlotCard {
	if snap == nil {
		snap = &Snapshot{}
	}
	pausedBy := pausedSlots(snap.Availability)
	bySlot := map[int]SlotCard{}
	maxSlot := max(slots, 0)
	for i := range snap.Active {
		r := &snap.Active[i]
		slot := max(r.CurrentSlot(), 0)
		if _, taken := bySlot[slot]; taken {
			continue
		}
		bySlot[slot] = slotCard(snap, r, slot, pausedBy[slot])
		maxSlot = max(maxSlot, slot)
	}
	out := make([]SlotCard, 0, maxSlot+1)
	if c, ok := bySlot[0]; ok {
		out = append(out, c)
	}
	for i := 1; i <= maxSlot; i++ {
		c, ok := bySlot[i]
		if !ok {
			c = SlotCard{Slot: i}
		}
		out = append(out, c)
	}
	return out
}

func slotCard(snap *Snapshot, r *RunSummary, slot int, pausedBy string) SlotCard {
	card := SlotCard{
		Slot: slot, Busy: true, PausedBy: pausedBy, RunID: r.RunID, CycleID: r.CycleID,
		IssueNumber: r.IssueNumber, ArchiveChange: r.ArchiveChange, Title: r.IssueTitle,
		PRURL: r.PRURL, Activity: r.ProgressNote,
	}
	if !r.StartedAt.IsZero() {
		card.StartedAt = utcPtr(&r.StartedAt)
	}
	card.Provider, card.Model = effectiveWorker(r)
	cycle, ok := snap.Tasks.Cycle(r.CycleID)
	if !ok {
		cycles := ReduceCycles([]RunSummary{cloneSummary(*r)}, nil, snap.GeneratedAt)
		cycle = cycles[0]
	}
	card.CycleID = cycle.CycleID
	card.Workflow = cycle.Rail.Workflow
	if card.Title == "" {
		card.Title = cycle.Title
	}
	rail := cycle.Rail
	if pausedBy != "" {
		rail = rail.paused()
	}
	card.Rail = &rail
	return card
}

func effectiveWorker(r *RunSummary) (string, string) {
	if a := r.ActiveStep; a != nil && a.Provider != "" {
		return a.Provider, a.Model
	}
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if s := r.Steps[i]; s.Provider != "" && s.WorkerID != WorkerHost {
			return s.Provider, s.Model
		}
	}
	return "", ""
}

func pausedSlots(availability []ProviderAvailability) map[int]string {
	pausedBy := map[int]string{}
	for _, a := range availability {
		if a.Status != ProviderPaused && a.Status != ProviderProbing {
			continue
		}
		for _, slot := range a.Slots {
			if _, seen := pausedBy[slot]; !seen {
				pausedBy[slot] = a.Provider
			}
		}
	}
	return pausedBy
}

func ProjectWaiting(snap *Snapshot) []WaitingCard {
	out := []WaitingCard{}
	if snap == nil {
		return out
	}
	runs := map[string]*RunSummary{}
	for i := range snap.Waiting {
		r := &snap.Waiting[i]
		if r.CycleID != "" {
			runs[r.CycleID] = r
		}
	}
	for _, c := range snap.Tasks.Waiting {
		if snap.OwnerPRs.Includes(c.PRURL) {
			continue
		}
		card := WaitingCard{
			CycleID: c.CycleID, Workflow: c.Rail.Workflow, IssueNumber: c.IssueNumber,
			Title: c.Title, PRURL: c.PRURL, Rail: cloneStageRail(c.Rail),
		}
		if r := runs[c.CycleID]; r != nil {
			card.RunID = r.RunID
			if since := r.WaitingSince(); !since.IsZero() {
				card.WaitingSince = utcPtr(&since)
			}
		}
		out = append(out, card)
	}
	return out
}
