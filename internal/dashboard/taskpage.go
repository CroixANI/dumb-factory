package dashboard

import (
	"strconv"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const (
	taskPlaceActive   = "In progress"
	taskPlaceWaiting  = "Waiting for merge"
	taskPlaceFinished = "Finished"

	shortSHALength = 12
)

type taskMetricView struct {
	Key    string
	Label  string
	Metric metricView
}

type transitionView struct {
	Time    panel.Time
	Stage   string
	StageID string
	Label   string
	Attempt int
	Outcome string
	Reason  string
	RunID   string
	Loop    bool
}

type severityView struct {
	Key   string
	Count int
}

type roundRunsView struct {
	Executions int
	Running    int
	Failed     int
	Duration   string
	Cost       metricView
}

type reviewCardView struct {
	Round      int
	MaxRounds  int
	Outcome    string
	Label      string
	Chip       chipView
	Verdict    string
	VerdictAt  panel.Time
	Started    panel.Time
	Reviewer   string
	Head       string
	Findings   int
	Severities []severityView
	Files      int
	Escalation string
	ReviewURL  string
	FixURL     string
	FixSHA     string
	Review     roundRunsView
	Fix        roundRunsView
}

type executionView struct {
	ExecutionID string
	Run         int
	RunID       string
	Stage       string
	Attempt     int
	Round       int
	Worker      string
	Result      string
	Label       string
	Chip        chipView
	Active      bool
	Host        bool
	Started     panel.Time
	Duration    string
	Wait        string
	Cost        metricView
	RetryCause  string
	Log         string
}

type taskPageView struct {
	CycleID      string
	Place        string
	Target       string
	TargetURL    string
	Title        string
	Status       string
	Glyph        string
	Reason       string
	Workflow     string
	PRURL        string
	PRLabel      string
	Branch       string
	Started      panel.Time
	Elapsed      string
	ElapsedOpen  bool
	Slot         int
	Card         *slotView
	Rail         railView
	Steps        store.StepCounts
	PassLabel    string
	Occurrences  int
	LogicalKnown bool
	Executions   int
	Runs         int
	Usage        []taskMetricView
	Durations    durationsView
	Transitions  []transitionView
	Loops        int
	Reviews      []reviewCardView
	Timeline     []executionView
}

var stageIDLabels = map[string]string{
	"implementation":            "Code",
	"review":                    "Review",
	"fix":                       "Fix",
	"archive":                   "Archive",
	store.StageIDConflictRepair: "Conflict repair",
	store.StageIDMergeWait:      "Merge",
}

var stageLabels = map[store.Stage]string{
	store.StagePreparingWorktree: "Prepare",
	store.StageCoding:            "Code",
	store.StagePublishingPR:      "PR",
	store.StageReviewing:         "Review",
	store.StageFixing:            "Fix",
	store.StageWaitingMerge:      "Merge",
	store.StageArchiving:         "Archive",
	store.StageCompleted:         "Completed",
	store.StageEscalated:         "Escalated",
	store.StageFailed:            "Failed",
}

var (
	chipChangesRequested = chipView{Class: "waiting", Glyph: "↺"}
	chipStopped          = chipView{Class: "interrupted", Glyph: "■"}
)

var stepResults = map[string]struct {
	label string
	chip  chipView
}{
	"success":                        {"succeeded", chipSucceeded},
	"approve":                        {"approved", chipSucceeded},
	"approved":                       {"approved", chipSucceeded},
	store.StepStatusChangesRequested: {"changes requested", chipChangesRequested},
	store.StepStatusFailed:           {"failed", chipFailed},
	store.StepStatusError:            {"error", chipFailed},
	store.StepStatusQuota:            {"quota pause", chipWaiting},
	store.StepStatusCanceled:         {"canceled", chipInterrupted},
	store.StepStatusInterrupted:      {"interrupted", chipInterrupted},
	store.StepStatusRunning:          {"running", chipRunning},
}

var reviewOutcomes = map[string]struct {
	label string
	chip  chipView
}{
	store.ReviewRoundApproved:         {"approved", chipSucceeded},
	store.ReviewRoundChangesRequested: {"changes requested", chipChangesRequested},
	store.ReviewRoundFailed:           {"review failed", chipFailed},
	store.ReviewRoundStopped:          {"stopped", chipStopped},
	store.ReviewRoundPending:          {"in review", chipRunning},
}

func newTaskPage(c store.CycleOutcome, place string) taskPageView {
	v := taskPageView{
		CycleID:     c.CycleID,
		Place:       place,
		Target:      cycleTarget(c),
		TargetURL:   c.IssueURL,
		Title:       cardTitle(c.Title, c.ArchiveChange),
		Status:      string(c.Status),
		Reason:      string(c.Reason),
		Workflow:    c.Kind,
		PRURL:       c.PRURL,
		PRLabel:     prLabel(c),
		Branch:      c.Branch,
		Started:     panel.NewTime(c.StartedAt),
		Elapsed:     formatDuration(c.Timing.ElapsedMS),
		ElapsedOpen: c.Timing.ElapsedOpen,
		Rail:        newRail("page:"+c.CycleID, c.Rail),
		Steps:       c.Steps,
		PassLabel:   "Code passes",
		Occurrences: c.Occurrences,
		Executions:  c.Executions,
		Runs:        max(len(c.Attempts), len(c.RunIDs)),
		Usage: []taskMetricView{
			{Key: "cost", Label: "Cost (USD)", Metric: costMetric(c.Usage.CostUSD)},
			{Key: "input", Label: "Input tokens", Metric: countMetric(c.Usage.InputTokens)},
			{Key: "output", Label: "Output tokens", Metric: countMetric(c.Usage.OutputTokens)},
		},
		Durations: newDurations(c.Timing.Durations),
		Timeline:  newTimeline(c.Attempts),
	}
	if v.Status == "" {
		v.Status = string(store.TaskUnknown)
	}
	v.Glyph = outcomeGlyph(v.Status)
	v.LogicalKnown = c.Occurrences > 0 || c.Executions == 0
	if v.Branch == "" {
		v.Branch = lastBranch(c.Attempts)
	}
	if c.Rail.Workflow == store.KindArchive || c.Kind == store.KindArchive {
		v.PassLabel = "Archive passes"
	}
	v.Transitions, v.Loops = newTransitions(c.Transitions)
	for _, r := range c.ReviewRounds {
		v.Reviews = append(v.Reviews, newReviewCard(r))
	}
	return v
}

func stepLabel(stageID string, stage store.Stage) string {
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

var forwardStageRanks = map[string]int{
	"Prepare": 1,
	"Code":    2,
	"Archive": 2,
	"PR":      3,
	"Review":  4,
	"Merge":   5,
}

var reworkStages = map[string]bool{
	"Fix":             true,
	"Conflict repair": true,
}

func newTransitions(in []store.CycleTransition) ([]transitionView, int) {
	var out []transitionView
	previous, furthest, loops := "", 0, 0
	for _, t := range in {
		label := stepLabel(t.StageID, t.Stage)
		if t.StageID == "" && t.Stage == store.StageFixing && t.Reason == store.RetryCauseConflict {
			label = stageIDLabels[store.StageIDConflictRepair]
		}
		rank := forwardStageRanks[label]
		v := transitionView{
			Time: panel.NewTime(t.Time), Stage: string(t.Stage), StageID: t.StageID, Label: label,
			Attempt: t.Attempt, Outcome: string(t.Outcome), Reason: t.Reason, RunID: t.RunID,
			Loop: label != previous && (reworkStages[label] || (rank > 0 && rank < furthest)),
		}
		if v.Outcome == "" {
			v.Outcome = "unknown"
		}
		if v.Loop {
			loops++
		}
		furthest, previous = max(furthest, rank), label
		out = append(out, v)
	}
	return out, loops
}

func shortSHA(sha string) string {
	if len(sha) > shortSHALength {
		return sha[:shortSHALength]
	}
	return sha
}

func joinWorker(provider, model string) string {
	switch {
	case provider != "" && model != "":
		return provider + " / " + model
	case provider != "":
		return provider
	case model != "":
		return "(unknown) / " + model
	default:
		return ""
	}
}

func newRoundRuns(e store.ReviewRoundExecutions) roundRunsView {
	cost := coverage(e.Measured, e.Executions)
	if e.CostUSD != nil {
		cost.Text = "$" + strconv.FormatFloat(*e.CostUSD, 'f', 4, 64)
	}
	return roundRunsView{
		Executions: e.Executions, Running: e.Running, Failed: e.Failed,
		Duration: formatDuration(e.DurationMS), Cost: cost,
	}
}

func newSeverities(s store.ReviewSeverities) []severityView {
	var out []severityView
	for _, sv := range []severityView{
		{"blocker", s.Blocker}, {"critical", s.Critical}, {"major", s.Major},
		{"minor", s.Minor}, {"suggestion", s.Suggestion}, {"other", s.Other},
	} {
		if sv.Count > 0 {
			out = append(out, sv)
		}
	}
	return out
}

func newReviewCard(r store.CycleReviewRound) reviewCardView {
	v := reviewCardView{
		Round: r.Round, MaxRounds: r.MaxRounds, Outcome: r.Outcome, Verdict: r.Verdict,
		VerdictAt: newTimePtr(r.VerdictAt), Started: panel.NewTime(r.StartedAt),
		Reviewer: joinWorker(r.Provider, r.Model), Head: shortSHA(r.HeadSHA),
		Findings: r.Findings, Severities: newSeverities(r.Severities), Files: r.Files,
		Escalation: string(r.Escalation), ReviewURL: r.ReviewURL, FixURL: r.FixURL, FixSHA: shortSHA(r.FixSHA),
		Review: newRoundRuns(r.Review), Fix: newRoundRuns(r.Fix),
	}
	if o, ok := reviewOutcomes[r.Outcome]; ok {
		v.Label, v.Chip = o.label, o.chip
	} else {
		v.Outcome, v.Label, v.Chip = "unknown", "unknown", chipUnknown
	}
	return v
}

func newExecution(run int, a store.RunAttempt, s store.StepAttempt, active bool) executionView {
	v := executionView{
		ExecutionID: s.ExecutionID, Run: run, RunID: a.RunID, Stage: stepLabel(s.StageID, ""),
		Attempt: s.Attempt, Round: s.Round, Worker: joinWorker(s.Provider, s.Model),
		Result: s.Status, Active: active, Host: s.WorkerID == store.WorkerHost,
		Started: newTimePtr(s.StartedAt), Duration: formatDuration(s.DurationMS),
		Cost: costMetric(s.Usage.CostUSD), RetryCause: s.RetryCause, Log: s.LogFile,
	}
	if s.StageID == "" && s.Role != "" {
		v.Stage = s.Role
	}
	if v.Worker == "" && v.Host {
		v.Worker = store.WorkerHost
	}
	if s.WaitMS > 0 {
		v.Wait = formatDuration(s.WaitMS)
	}
	if active && v.Result == "" {
		v.Result = store.StepStatusRunning
	}
	if r, ok := stepResults[v.Result]; ok {
		v.Label, v.Chip = r.label, r.chip
	} else if v.Result == "" {
		v.Result, v.Label, v.Chip = "unknown", "unknown", chipUnknown
	} else {
		v.Label, v.Chip = v.Result, chipUnknown
	}
	return v
}

func newTimeline(attempts []store.RunAttempt) []executionView {
	var out []executionView
	for i, a := range attempts {
		for _, s := range a.Steps {
			out = append(out, newExecution(i+1, a, s, false))
		}
		if a.Active != nil {
			out = append(out, newExecution(i+1, a, *a.Active, true))
		}
	}
	return out
}

func lastBranch(attempts []store.RunAttempt) string {
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].Branch != "" {
			return attempts[i].Branch
		}
	}
	return ""
}

func newTaskPages(t store.TaskSummary, limit int) []taskPageView {
	history := t.History
	if len(history) > limit {
		history = history[:limit]
	}
	seen := map[string]bool{}
	var out []taskPageView
	add := func(cycles []store.CycleOutcome, place string) {
		for _, c := range cycles {
			if c.CycleID == "" || seen[c.CycleID] {
				continue
			}
			seen[c.CycleID] = true
			out = append(out, newTaskPage(c, place))
		}
	}
	add(t.Active, taskPlaceActive)
	add(t.Waiting, taskPlaceWaiting)
	add(history, taskPlaceFinished)
	return out
}
