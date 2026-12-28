package dashboard

import (
	"strconv"
	"strings"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

type detailUsageView struct {
	Steps      int
	Duration   string
	Cost       metricView
	Input      metricView
	Output     metricView
	CacheRead  metricView
	CacheWrite metricView
	Reasoning  metricView
}

func newDetailUsage(u store.Usage) detailUsageView {
	return detailUsageView{
		Steps:      u.Steps,
		Duration:   spacedDuration(u.DurationMS),
		Cost:       costMetric(u.CostUSD),
		Input:      countMetric(u.InputTokens),
		Output:     countMetric(u.OutputTokens),
		CacheRead:  countMetric(u.CacheReadTokens),
		CacheWrite: countMetric(u.CacheWriteTokens),
		Reasoning:  countMetric(u.ReasoningTokens),
	}
}

type durationsView struct {
	Worker    string
	Host      string
	QuotaWait string
	ReadyWait string
	ReadyOpen bool
}

func newDurations(d store.Durations) durationsView {
	return durationsView{
		Worker:    spacedDuration(d.WorkerMS),
		Host:      spacedDuration(d.HostMS),
		QuotaWait: spacedDuration(d.QuotaWaitMS),
		ReadyWait: spacedDuration(openDuration(d.ReadyWaitMS, d.ReadyWaitOpen)),
		ReadyOpen: d.ReadyWaitOpen,
	}
}

type prView struct {
	URL        string
	Number     int
	Status     string
	Merge      string
	Resolved   panel.Time
	Executions int
	Usage      detailUsageView
	Durations  durationsView
}

func newPR(p store.PRUsage) prView {
	v := prView{
		URL:        p.URL,
		Number:     p.Number,
		Status:     string(p.Status),
		Resolved:   newTimePtr(p.ResolvedAt),
		Executions: p.Executions,
		Usage:      newDetailUsage(p.Usage),
		Durations:  newDurations(p.Durations),
	}
	switch {
	case p.Status == store.PRMerged && !p.Inferred:
		v.Merge = "confirmed merged"
	case p.Status == store.PRMerged:
		v.Merge = "merge inferred"
	case p.Status == store.PRClosed:
		v.Merge = "closed without merge"
	default:
		v.Status = string(store.PRUnresolved)
		v.Merge = "merge not confirmed"
	}
	return v
}

type stepAttemptView struct {
	ExecutionID string
	Stage       string
	Attempt     int
	Round       int
	Role        string
	Provider    string
	Model       string
	Status      string
	RetryCause  string
	Started     panel.Time
	Duration    string
	Wait        string
	Turns       string
	Log         string
	Usage       detailUsageView
}

func newStepAttempt(s store.StepAttempt) stepAttemptView {
	v := stepAttemptView{
		ExecutionID: s.ExecutionID,
		Stage:       s.StageID,
		Attempt:     s.Attempt,
		Round:       s.Round,
		Role:        s.Role,
		Provider:    s.Provider,
		Model:       s.Model,
		Status:      s.Status,
		RetryCause:  s.RetryCause,
		Started:     newTimePtr(s.StartedAt),
		Duration:    spacedDuration(s.DurationMS),
		Log:         s.LogFile,
		Usage:       newDetailUsage(s.Usage),
	}
	if v.Status == "" {
		v.Status = "unknown"
	}
	if s.WaitMS > 0 {
		v.Wait = spacedDuration(s.WaitMS)
	}
	if s.NumTurns != nil {
		v.Turns = strconv.Itoa(*s.NumTurns)
	}
	return v
}

type runAttemptView struct {
	Key          string
	Number       int
	RunID        string
	Kind         string
	Status       string
	Stage        string
	Slot         string
	Branch       string
	PRURL        string
	Started      panel.Time
	Finished     panel.Time
	Duration     string
	FailureCause string
	FailureStage string
	RetryCause   string
	RetryStage   string
	Usage        detailUsageView
	Steps        []stepAttemptView
}

func newRunAttempt(cycleID string, n int, a store.RunAttempt) runAttemptView {
	v := runAttemptView{
		Key:          "run:" + cycleID + ":" + a.RunID,
		Number:       n,
		RunID:        a.RunID,
		Kind:         a.Kind,
		Status:       string(a.Status),
		Stage:        string(a.Stage),
		Branch:       a.Branch,
		PRURL:        a.PRURL,
		Started:      panel.NewTime(a.StartedAt),
		Finished:     newTimePtr(a.FinishedAt),
		FailureCause: a.FailureCause,
		FailureStage: string(a.FailureStage),
		RetryCause:   a.RetryCause,
		RetryStage:   string(a.RetryStage),
		Usage:        newDetailUsage(a.Usage),
	}
	if v.Status == "" {
		v.Status = "unknown"
	}
	if a.Slot > 0 {
		v.Slot = strconv.Itoa(a.Slot)
	}
	if a.DurationMS > 0 {
		v.Duration = spacedDuration(a.DurationMS)
	}
	for _, s := range a.Steps {
		v.Steps = append(v.Steps, newStepAttempt(s))
	}
	return v
}

type causeView struct {
	Cause string
	Count int
}

type taskView struct {
	Key          string
	CycleID      string
	TaskLink     string
	Target       string
	Title        string
	Stage        string
	Providers    []string
	Status       string
	Glyph        string
	Group        string
	Order        int
	StartRank    int
	Inferred     bool
	RunCounts    store.RunCounts
	PRURL        string
	PRNumber     int
	Started      panel.Time
	Effective    panel.Time
	Elapsed      string
	ElapsedOpen  bool
	Cost         metricView
	Durations    durationsView
	Usage        detailUsageView
	Unattributed detailUsageView
	PRs          []prView
	RetryCauses  []causeView
	Attempts     []runAttemptView
}

func newTask(c store.CycleOutcome) taskView {
	v := taskView{
		Key:          "task:" + c.CycleID,
		CycleID:      c.CycleID,
		TaskLink:     "task:" + c.CycleID,
		Target:       cycleTarget(c),
		Title:        listTitle(c.Title),
		Stage:        taskStage(c),
		Providers:    taskProviders(c),
		Status:       string(c.Status),
		Inferred:     c.Inferred,
		RunCounts:    c.Runs,
		PRURL:        c.PRURL,
		PRNumber:     store.PRNumber(c.PRURL),
		Started:      panel.NewTime(c.StartedAt),
		Effective:    panel.NewTime(c.EffectiveAt),
		Elapsed:      taskElapsed(c),
		ElapsedOpen:  c.Timing.ElapsedOpen,
		Cost:         compactCost(costMetric(c.Usage.CostUSD), c.Usage.CostUSD.Total),
		Durations:    newDurations(c.Timing.Durations),
		Usage:        newDetailUsage(c.Usage),
		Unattributed: newDetailUsage(c.Unattributed),
		RetryCauses:  retryCauses(c.Attempts),
	}
	if v.Status == "" {
		v.Status = string(store.TaskUnknown)
	}
	if v.Elapsed != "" {
		v.Elapsed = spacedDuration(openDuration(c.Timing.ElapsedMS, c.Timing.ElapsedOpen))
	}
	v.Glyph = outcomeGlyph(v.Status)
	for _, p := range c.PRs {
		v.PRs = append(v.PRs, newPR(p))
	}
	for i, a := range c.Attempts {
		v.Attempts = append(v.Attempts, newRunAttempt(c.CycleID, i+1, a))
	}
	return v
}

var issueTitlePrefixes = []string{"[Task]: ", "[Feature]: ", "[Bug]: "}

func listTitle(title string) string {
	for _, prefix := range issueTitlePrefixes {
		if rest, found := strings.CutPrefix(title, prefix); found && strings.TrimSpace(rest) != "" {
			return strings.TrimSpace(rest)
		}
	}
	return title
}

func cycleTarget(c store.CycleOutcome) string {
	switch {
	case c.IssueNumber > 0:
		return "#" + strconv.Itoa(c.IssueNumber)
	case c.Kind == store.KindArchive && c.Milestone != "":
		return "archive " + c.Milestone
	case c.Kind != "":
		return c.Kind
	default:
		return "(unknown)"
	}
}

func retryCauses(attempts []store.RunAttempt) []causeView {
	var out []causeView
	index := map[string]int{}
	note := func(cause, stage string) {
		cause = strings.TrimSpace(cause)
		if cause == "" {
			return
		}
		if stage != "" {
			cause += " at " + stage
		}
		if i, ok := index[cause]; ok {
			out[i].Count++
			return
		}
		index[cause] = len(out)
		out = append(out, causeView{Cause: cause, Count: 1})
	}
	for _, a := range attempts {
		note(a.RetryCause, string(a.RetryStage))
		for _, s := range a.Steps {
			note(s.RetryCause, s.StageID)
		}
	}
	return out
}

type tasksView struct {
	Counts       store.TaskCounts
	Finished     int
	Usage        detailUsageView
	Attributed   detailUsageView
	Unattributed detailUsageView
	Active       []taskView
	Waiting      []taskView
	History      []taskView
	Filters      []historyFilterView
	PageSize     int
}

func newTasks(t store.TaskSummary, limit int) tasksView {
	v := tasksView{
		Counts:       t.Counts,
		Finished:     t.Counts.Total - t.Counts.Running - t.Counts.Waiting,
		Usage:        newDetailUsage(t.Usage),
		Attributed:   newDetailUsage(t.Attributed),
		Unattributed: newDetailUsage(t.Unattributed),
		History:      historyEntries(t.History, limit),
		Filters:      historyFilters(),
		PageSize:     historyPageSize,
	}
	for _, c := range t.Active {
		v.Active = append(v.Active, newTask(c))
	}
	for _, c := range t.Waiting {
		v.Waiting = append(v.Waiting, newTask(c))
	}
	if v.Finished < len(t.History) {
		v.Finished = len(t.History)
	}
	return v
}
