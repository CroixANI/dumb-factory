package store

import (
	"slices"
	"sort"
	"time"
)

type TaskStatus string

const (
	TaskRunning     TaskStatus = "running"
	TaskWaiting     TaskStatus = "waiting"
	TaskSucceeded   TaskStatus = "succeeded"
	TaskFailed      TaskStatus = "failed"
	TaskEscalated   TaskStatus = "escalated"
	TaskInterrupted TaskStatus = "interrupted"
	TaskUnknown     TaskStatus = "unknown"
)

type TaskCounts struct {
	Total       int `json:"total"`
	Running     int `json:"running"`
	Waiting     int `json:"waiting"`
	Succeeded   int `json:"succeeded"`
	Failed      int `json:"failed"`
	Escalated   int `json:"escalated"`
	Interrupted int `json:"interrupted"`
	Unknown     int `json:"unknown"`
}

func (c *TaskCounts) add(s TaskStatus) {
	c.Total++
	switch s {
	case TaskRunning:
		c.Running++
	case TaskWaiting:
		c.Waiting++
	case TaskSucceeded:
		c.Succeeded++
	case TaskFailed:
		c.Failed++
	case TaskEscalated:
		c.Escalated++
	case TaskInterrupted:
		c.Interrupted++
	default:
		c.Unknown++
	}
}

type CycleOutcome struct {
	CycleID         string       `json:"cycle_id"`
	Repository      string       `json:"repository,omitempty"`
	Kind            string       `json:"kind,omitempty"`
	IssueNumber     int          `json:"issue_number,omitempty"`
	MilestoneNumber int          `json:"milestone_number,omitempty"`
	FeatureNumber   int          `json:"feature_number,omitempty"`
	Milestone       string       `json:"milestone,omitempty"`
	PRURL           string       `json:"pr_url,omitempty"`
	Status          TaskStatus   `json:"status"`
	Reason          DeliveryKind `json:"reason,omitempty"`
	Inferred        bool         `json:"inferred,omitempty"`
	StartedAt       time.Time    `json:"started_at"`
	EffectiveAt     time.Time    `json:"effective_at"`
	RunIDs          []string     `json:"run_ids"`
	Runs            RunCounts    `json:"runs"`
	Executions      int          `json:"executions"`
	Occurrences     int          `json:"occurrences"`
	Usage           Usage        `json:"usage"`
	Unattributed    Usage        `json:"unattributed"`
	PRs             []PRUsage    `json:"prs"`
	Timing          TaskTiming   `json:"timing"`
	Attempts        []RunAttempt `json:"attempts"`

	Title         string             `json:"title,omitempty"`
	IssueURL      string             `json:"issue_url,omitempty"`
	Branch        string             `json:"branch,omitempty"`
	ArchiveChange string             `json:"archive_change,omitempty"`
	Rail          StageRail          `json:"rail"`
	Steps         StepCounts         `json:"steps"`
	Transitions   []CycleTransition  `json:"transitions"`
	ReviewRounds  []CycleReviewRound `json:"review_rounds"`

	mergedHead string
	prChecked  bool
	measuredAt time.Time
}

func cloneCycleOutcome(c CycleOutcome) CycleOutcome {
	c.RunIDs = slices.Clone(c.RunIDs)
	c.Usage = cloneUsage(c.Usage)
	c.Unattributed = cloneUsage(c.Unattributed)
	c.Attempts = cloneRunAttempts(c.Attempts)
	c.Rail = cloneStageRail(c.Rail)
	c.Transitions = slices.Clone(c.Transitions)
	c.ReviewRounds = cloneCycleReviewRounds(c.ReviewRounds)
	if c.PRs != nil {
		prs := make([]PRUsage, len(c.PRs))
		for i, p := range c.PRs {
			p.ResolvedAt = clonePtr(p.ResolvedAt)
			p.Usage = cloneUsage(p.Usage)
			prs[i] = p
		}
		c.PRs = prs
	}
	return c
}

type UnresolvedDelivery struct {
	CycleID    string
	Repository string
	Kind       string
	PRURL      string
}

func UnresolvedDeliveries(outcomes []CycleOutcome) []UnresolvedDelivery {
	var out []UnresolvedDelivery
	for i := range outcomes {
		c := &outcomes[i]
		if c.PRURL == "" || c.prChecked || c.Status == TaskSucceeded || c.Status == TaskRunning {
			continue
		}
		out = append(out, UnresolvedDelivery{CycleID: c.CycleID, Repository: c.Repository, Kind: c.Kind, PRURL: c.PRURL})
	}
	return out
}

func (c *CycleOutcome) active() bool {
	return c.Runs.Running > 0
}

type DayTasks struct {
	Day   string     `json:"day"`
	Tasks TaskCounts `json:"tasks"`
}

type TaskSummary struct {
	Counts       TaskCounts     `json:"counts"`
	ByDay        []DayTasks     `json:"by_day"`
	Usage        Usage          `json:"usage"`
	Attributed   Usage          `json:"attributed"`
	Unattributed Usage          `json:"unattributed"`
	Active       []CycleOutcome `json:"active"`
	Waiting      []CycleOutcome `json:"waiting"`
	History      []CycleOutcome `json:"history"`
}

func cloneTaskSummary(s TaskSummary) TaskSummary {
	s.ByDay = slices.Clone(s.ByDay)
	s.Usage = cloneUsage(s.Usage)
	s.Attributed = cloneUsage(s.Attributed)
	s.Unattributed = cloneUsage(s.Unattributed)
	s.Active = cloneCycleOutcomes(s.Active)
	s.Waiting = cloneCycleOutcomes(s.Waiting)
	s.History = cloneCycleOutcomes(s.History)
	return s
}

func cloneCycleOutcomes(in []CycleOutcome) []CycleOutcome {
	if in == nil {
		return nil
	}
	out := make([]CycleOutcome, len(in))
	for i, c := range in {
		out[i] = cloneCycleOutcome(c)
	}
	return out
}

func (s *TaskSummary) advance(now time.Time) {
	for _, group := range [][]CycleOutcome{s.Active, s.Waiting, s.History} {
		for i := range group {
			group[i].advance(now)
		}
	}
}

func SummarizeTasks(outcomes []CycleOutcome, historyLimit int) TaskSummary {
	sum := TaskSummary{ByDay: []DayTasks{}, Active: []CycleOutcome{}, Waiting: []CycleOutcome{}, History: []CycleOutcome{}}
	days := map[string]*DayTasks{}
	for i := range outcomes {
		c := &outcomes[i]
		sum.Counts.add(c.Status)
		sum.Usage.merge(c.Usage)
		sum.Unattributed.merge(c.Unattributed)
		for _, p := range c.PRs {
			sum.Attributed.merge(p.Usage)
		}
		k := c.EffectiveAt.UTC().Format(DayLayout)
		d := days[k]
		if d == nil {
			d = &DayTasks{Day: k}
			days[k] = d
		}
		d.Tasks.add(c.Status)
		switch {
		case c.Status == TaskWaiting:
			sum.Waiting = append(sum.Waiting, cloneCycleOutcome(*c))
		case c.active():
			sum.Active = append(sum.Active, cloneCycleOutcome(*c))
		default:
			sum.History = append(sum.History, cloneCycleOutcome(*c))
		}
	}
	sortByStart(sum.Active)
	sortByStart(sum.Waiting)
	for _, d := range days {
		sum.ByDay = append(sum.ByDay, *d)
	}
	sort.Slice(sum.ByDay, func(i, j int) bool { return sum.ByDay[i].Day < sum.ByDay[j].Day })
	sort.SliceStable(sum.History, func(i, j int) bool {
		a, b := &sum.History[i], &sum.History[j]
		if !a.EffectiveAt.Equal(b.EffectiveAt) {
			return a.EffectiveAt.After(b.EffectiveAt)
		}
		return a.CycleID < b.CycleID
	})
	sum.limitHistory(historyLimit)
	return sum
}

func (s *TaskSummary) limitHistory(limit int) {
	if limit > 0 && len(s.History) > limit {
		s.History = s.History[:limit]
	}
}

func sortByStart(cycles []CycleOutcome) {
	sort.SliceStable(cycles, func(i, j int) bool {
		a, b := &cycles[i], &cycles[j]
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		return a.CycleID < b.CycleID
	})
}

func ReduceCycles(runs []RunSummary, cycleOf func(runID string) string, now time.Time) []CycleOutcome {
	latest := latestRuns(runs)
	groups := map[string][]*RunSummary{}
	inferred := map[string]bool{}
	for _, r := range latest {
		key := cycleKey(r, cycleOf)
		if r.CycleID == "" {
			inferred[key] = true
		}
		groups[key] = append(groups[key], r)
	}
	out := make([]CycleOutcome, 0, len(groups))
	for id, members := range groups {
		c := reduceCycle(id, members, now)
		c.Inferred = c.Inferred || inferred[id]
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CycleID < out[j].CycleID })
	return out
}

func cycleKey(r *RunSummary, cycleOf func(runID string) string) string {
	key := r.CycleID
	if key == "" && cycleOf != nil {
		key = cycleOf(r.RunID)
	}
	if key == "" {
		key = cycleIDPrefix + r.RunID
	}
	return key
}

func boundRun(ordered []*RunSummary) *RunSummary {
	for i := len(ordered) - 1; i >= 0; i-- {
		if ordered[i].PRURL != "" {
			return ordered[i]
		}
	}
	return nil
}

func latestRuns(runs []RunSummary) []*RunSummary {
	last := make(map[string]int, len(runs))
	order := make([]string, 0, len(runs))
	for i := range runs {
		j, seen := last[runs[i].RunID]
		if !seen {
			order = append(order, runs[i].RunID)
		} else if runs[j].Revision > runs[i].Revision {
			continue
		}
		last[runs[i].RunID] = i
	}
	out := make([]*RunSummary, 0, len(order))
	for _, id := range order {
		out = append(out, &runs[last[id]])
	}
	return out
}

func orderCycleRuns(runs []*RunSummary) {
	sequenced := true
	for _, r := range runs {
		sequenced = sequenced && r.RunSequence > 0
	}
	sort.SliceStable(runs, func(i, j int) bool {
		a, b := runs[i], runs[j]
		if sequenced && a.RunSequence != b.RunSequence {
			return a.RunSequence < b.RunSequence
		}
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		return a.RunID < b.RunID
	})
}

func reduceCycle(id string, runs []*RunSummary, now time.Time) CycleOutcome {
	orderCycleRuns(runs)
	c := CycleOutcome{CycleID: id, Status: TaskUnknown, RunIDs: make([]string, 0, len(runs)), Attempts: make([]RunAttempt, 0, len(runs))}
	var evidence *DeliveryEvidence
	legacyEvidence := false
	executions := map[string]bool{}
	occurrences := map[string]bool{}
	ledger := newSpendLedger()
	for _, r := range runs {
		c.RunIDs = append(c.RunIDs, r.RunID)
		c.Runs.add(r.Status)
		c.describe(r)
		ledger.addRun(r)
		ev, legacy := runDelivery(r)
		if preferred := preferDelivery(evidence, ev); preferred != evidence {
			evidence, legacyEvidence = preferred, legacy
		}
		attempt := newRunAttempt(r)
		for i := range r.Steps {
			st := &r.Steps[i]
			key := executionKey(r.RunID, i, st)
			if executions[key] {
				continue
			}
			executions[key] = true
			ledger.addStep(r, st)
			attempt.addStep(key, st)
			if st.OccurrenceID != "" {
				occurrences[st.OccurrenceID] = true
			}
		}
		if a := r.ActiveStep; a != nil {
			key := executionKey(r.RunID, len(r.Steps), a)
			if !executions[key] && r.Status == StatusRunning {
				attempt.setActive(key, a)
			}
			executions[key] = true
			if a.OccurrenceID != "" {
				occurrences[a.OccurrenceID] = true
			}
		}
		c.Attempts = append(c.Attempts, attempt)
	}
	c.Executions, c.Occurrences = len(executions), len(occurrences)
	c.settle(runs, evidence, legacyEvidence)
	c.measure(runs, ledger, now)
	c.project(runs)
	return c
}

func (c *CycleOutcome) settle(runs []*RunSummary, evidence *DeliveryEvidence, legacyEvidence bool) {
	last := runs[len(runs)-1]
	var closure *DeliveryEvidence
	if bound := boundRun(runs); bound != nil && bound.PRClosure.closedPR(bound.PRURL) {
		closure, c.prChecked = bound.PRClosure, true
	}
	if evidence != nil && evidence.Kind == DeliveryNoWork && c.PRURL != "" && closure == nil {
		evidence = nil
	}
	if evidence != nil {
		c.Status, c.Reason, c.Inferred = TaskSucceeded, evidence.Kind, legacyEvidence
		c.EffectiveAt = evidence.At.UTC()
		if evidence.Kind == DeliveryMerged {
			c.mergedHead = evidence.HeadSHA
		}
		if evidence.PRURL != "" {
			c.PRURL = evidence.PRURL
		}
		return
	}
	if closure != nil && !closure.At.Before(last.StartedAt) {
		c.Status, c.Reason, c.EffectiveAt = TaskFailed, DeliveryClosed, closure.At.UTC()
		return
	}
	c.Status = physicalTaskStatus(last)
	c.EffectiveAt = effectiveRunTime(last)
}

func (c *CycleOutcome) describe(r *RunSummary) {
	if c.StartedAt.IsZero() || r.StartedAt.Before(c.StartedAt) {
		c.StartedAt = r.StartedAt.UTC()
	}
	if r.Repository != "" {
		c.Repository = r.Repository
	}
	switch {
	case r.archiveTarget():
		c.Kind = KindArchive
	case r.Kind == KindResume:
		c.Kind = KindIssue
	case r.Kind != "":
		c.Kind = r.Kind
	}
	if r.IssueNumber > 0 {
		c.IssueNumber = r.IssueNumber
	}
	if r.MilestoneNumber > 0 {
		c.MilestoneNumber = r.MilestoneNumber
	}
	if r.FeatureNumber > 0 {
		c.FeatureNumber = r.FeatureNumber
	}
	if r.Milestone != "" {
		c.Milestone = r.Milestone
	}
	if r.PRURL != "" {
		c.PRURL = r.PRURL
	}
}

func runDelivery(r *RunSummary) (*DeliveryEvidence, bool) {
	if r.Delivery.delivered() {
		if r.Delivery.Kind == DeliveryNoWork && !r.archiveTarget() {
			return nil, false
		}
		return r.Delivery, false
	}
	if r.deliveredMerge() {
		return &DeliveryEvidence{Kind: DeliveryMerged, At: effectiveRunTime(r), PRURL: r.PRURL}, true
	}
	return nil, false
}

func physicalTaskStatus(r *RunSummary) TaskStatus {
	switch r.Status {
	case StatusRunning:
		if r.SlotReleased() {
			return TaskWaiting
		}
		return TaskRunning
	case StatusFailed:
		return TaskFailed
	case StatusEscalated:
		return TaskEscalated
	case StatusInterrupted:
		if r.SlotReleased() {
			return TaskWaiting
		}
		return TaskInterrupted
	case StatusSucceeded:
		switch r.Summary {
		case SummaryReady, SummaryConflictRepaired, SummaryBranchUpdated:
			return TaskWaiting
		}
	}
	return TaskUnknown
}

func effectiveRunTime(r *RunSummary) time.Time {
	switch {
	case r.FinishedAt != nil && !r.FinishedAt.IsZero():
		return r.FinishedAt.UTC()
	case !r.UpdatedAt.IsZero():
		return r.UpdatedAt.UTC()
	}
	return r.StartedAt.UTC()
}
