package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const shortSHALength = 7

type taskTokensView struct {
	Input        metricView
	Output       metricView
	SameCoverage bool
}

func (v taskTokensView) Complete() bool {
	return v.Input.State == "complete" && v.Output.State == "complete"
}

func (v taskTokensView) Partial() bool {
	return v.Input.State == "partial" || v.Output.State == "partial"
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
	Noun  string
	Count int
}

type roundRunsView struct {
	Executions int
	Running    int
	Failed     int
	Finished   int
	Duration   string
	Cost       metricView
}

type reviewCardView struct {
	Round      int
	RunID      string
	MaxRounds  int
	Started    panel.Time
	VerdictAt  panel.Time
	Outcome    string
	Label      string
	Chip       chipView
	Verdict    string
	Reviewer   string
	Head       string
	HeadSHA    string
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
	Key         string
	ExecutionID string
	Run         int
	ShowRun     bool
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
	MergeWait   bool
	Started     panel.Clock
	Duration    string
	Wait        string
	Cost        metricView
	RetryCause  string
	Log         string
}

type taskPageView struct {
	CycleID      string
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
	ElapsedExact string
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
	Cost         metricView
	Tokens       taskTokensView
	Time         timeSpentView
	Detail       taskView
	Transitions  []transitionView
	Loops        int
	Rounds       int
	RoundDetails int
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
	string(store.PRMerged):           {"merged", chipSucceeded},
	string(store.PRClosed):           {"closed", chipFailed},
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

func newTaskPage(c store.CycleOutcome) taskPageView {
	details, rounds := countReviewRounds(c)
	v := taskPageView{
		CycleID:     c.CycleID,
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
		Elapsed:     taskElapsed(c),
		ElapsedOpen: c.Timing.ElapsedOpen,
		Rail:        newRail("page:"+c.CycleID, withReviewRounds(c.Rail, rounds)),
		Steps:       c.Steps,
		Rounds:      rounds,
		PassLabel:   "code",
		Occurrences: c.Occurrences,
		Executions:  c.Executions,
		Runs:        max(len(c.Attempts), len(c.RunIDs)),
		Cost:        compactCost(costMetric(c.Usage.CostUSD), c.Usage.CostUSD.Total),
		Tokens:      newTaskTokens(c.Usage),
		Time:        newTimeSpent(c),
		Detail:      newTaskDetail(c),
		Timeline:    newTimeline(c),
	}
	if v.Status == "" {
		v.Status = string(store.TaskUnknown)
	}
	v.RoundDetails = details
	if v.Elapsed != "" {
		v.ElapsedExact = spacedDuration(c.Timing.ElapsedMS)
	}
	v.Glyph = outcomeGlyph(v.Status)
	v.LogicalKnown = c.Occurrences > 0 || c.Executions == 0
	if v.Branch == "" {
		v.Branch = lastBranch(c.Attempts)
	}
	if archiveWorkflow(c) {
		v.PassLabel = "archive"
	}
	v.Transitions, v.Loops = newTransitions(c.Transitions)
	for _, r := range c.ReviewRounds {
		v.Reviews = append(v.Reviews, newReviewCard(c, r))
	}
	return v
}

func countReviewRounds(c store.CycleOutcome) (details, total int) {
	seen := map[string]bool{}
	for _, r := range c.ReviewRounds {
		seen[strings.ToLower(r.PRURL)+"/"+strconv.Itoa(r.Round)+"/"+r.HeadSHA] = true
	}
	return len(seen), max(c.Steps.ReviewRounds, len(seen))
}

func withReviewRounds(r store.StageRail, rounds int) store.StageRail {
	r.Stages = slices.Clone(r.Stages)
	for i := range r.Stages {
		if r.Stages[i].Key == store.RailReview {
			r.Stages[i].Count = rounds
		}
	}
	return r
}

func taskElapsed(c store.CycleOutcome) string {
	if c.StartedAt.IsZero() || c.EffectiveAt.IsZero() && !c.Timing.ElapsedOpen {
		return ""
	}
	return briefDuration(c.Timing.ElapsedMS)
}

func compactCost(v metricView, total *float64) metricView {
	if total != nil {
		v.Exact, v.Text = v.Text, panel.CompactCost(*total)
	}
	return v
}

func newTaskTokens(u store.Usage) taskTokensView {
	in, out := countMetric(u.InputTokens), countMetric(u.OutputTokens)
	return taskTokensView{Input: in, Output: out, SameCoverage: in.Measured == out.Measured && in.Eligible == out.Eligible}
}

func newTaskDetail(c store.CycleOutcome) taskView {
	v := newTask(c)
	for i := range v.Attempts {
		v.Attempts[i].Key = "page-" + v.Attempts[i].Key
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

func nextRoundStart(c store.CycleOutcome, r store.CycleReviewRound) time.Time {
	var next time.Time
	for _, o := range c.ReviewRounds {
		if o.RunID == r.RunID && o.Round == r.Round && strings.EqualFold(o.PRURL, r.PRURL) &&
			o.StartedAt.After(r.StartedAt) && (next.IsZero() || o.StartedAt.Before(next)) {
			next = o.StartedAt
		}
	}
	return next
}

func roundCost(c store.CycleOutcome, r store.CycleReviewRound, stageID string) store.Metric[float64] {
	var cost store.Metric[float64]
	next := nextRoundStart(c, r)
	for _, a := range c.Attempts {
		if a.RunID != r.RunID {
			continue
		}
		for _, s := range a.Steps {
			if s.StageID != stageID || s.Round != r.Round || s.StartedAt == nil || s.StartedAt.Before(r.StartedAt) ||
				!next.IsZero() && !s.StartedAt.Before(next) || s.Usage.CostUSD.Total == nil {
				continue
			}
			total := *s.Usage.CostUSD.Total
			if cost.Total != nil {
				total += *cost.Total
			}
			cost.Total = &total
			cost.Measured++
		}
	}
	return cost
}

func newRoundRuns(e store.ReviewRoundExecutions, cost store.Metric[float64]) roundRunsView {
	cost.Eligible = e.Executions
	return roundRunsView{
		Executions: e.Executions, Running: e.Running, Failed: e.Failed, Finished: max(e.Executions-e.Running, 0),
		Duration: spacedDuration(e.DurationMS), Cost: compactCost(costMetric(cost), cost.Total),
	}
}

func newSeverities(s store.ReviewSeverities) []severityView {
	var out []severityView
	for _, sv := range []severityView{
		{"blocker", "blocker", s.Blocker}, {"critical", "critical finding", s.Critical}, {"major", "major finding", s.Major},
		{"minor", "minor finding", s.Minor}, {"suggestion", "suggestion", s.Suggestion}, {"other", "other finding", s.Other},
	} {
		if sv.Count > 0 {
			if sv.Count > 1 {
				sv.Noun += "s"
			}
			out = append(out, sv)
		}
	}
	return out
}

func newReviewCard(c store.CycleOutcome, r store.CycleReviewRound) reviewCardView {
	v := reviewCardView{
		Round: r.Round, RunID: r.RunID, Started: panel.NewTime(r.StartedAt), VerdictAt: newTimePtr(r.VerdictAt), MaxRounds: r.MaxRounds, Outcome: r.Outcome, Verdict: r.Verdict,
		Reviewer: joinWorker(r.Provider, r.Model), Head: shortSHA(r.HeadSHA), HeadSHA: r.HeadSHA,
		Findings: r.Findings, Severities: newSeverities(r.Severities), Files: r.Files,
		Escalation: string(r.Escalation), ReviewURL: r.ReviewURL, FixURL: r.FixURL, FixSHA: shortSHA(r.FixSHA),
		Review: newRoundRuns(r.Review, roundCost(c, r, "review")), Fix: newRoundRuns(r.Fix, roundCost(c, r, "fix")),
	}
	if o, ok := reviewOutcomes[r.Outcome]; ok {
		v.Label, v.Chip = o.label, o.chip
	} else {
		v.Outcome, v.Label, v.Chip = "unknown", "unknown", chipUnknown
	}
	return v
}

func newExecution(c store.CycleOutcome, run int, a store.RunAttempt, s store.StepAttempt, active bool) executionView {
	v := executionView{
		Key: "execution:" + c.CycleID + ":" + s.ExecutionID, ExecutionID: s.ExecutionID, Run: run, RunID: a.RunID, Stage: stepLabel(s.StageID, ""),
		Attempt: s.Attempt, Round: s.Round, Worker: joinWorker(s.Provider, s.Model),
		Result: s.Status, Active: active, Host: s.WorkerID == store.WorkerHost,
		MergeWait: s.StageID == store.StageIDMergeWait,
		Cost:      compactCost(costMetric(s.Usage.CostUSD), s.Usage.CostUSD.Total), RetryCause: s.RetryCause, Log: s.LogFile,
	}
	if s.StartedAt != nil {
		v.Started = panel.NewClock(*s.StartedAt, c.StartedAt)
	}
	if durationKnown(s) {
		v.Duration = spacedDuration(s.DurationMS)
	}
	if s.StageID == "" && s.Role != "" {
		v.Stage = s.Role
	}
	if v.Worker == "" && v.Host {
		v.Worker = store.WorkerHost
	}
	if s.WaitMS > 0 {
		v.Wait = spacedDuration(s.WaitMS)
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

func newTimeline(c store.CycleOutcome) []executionView {
	var out []executionView
	for i, a := range c.Attempts {
		for _, s := range a.Steps {
			out = append(out, newExecution(c, i+1, a, s, false))
		}
		if a.Active != nil {
			out = append(out, newExecution(c, i+1, a, *a.Active, true))
		}
	}
	for i := range out {
		out[i].ShowRun = len(c.Attempts) > 1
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
	add := func(cycles []store.CycleOutcome) {
		for _, c := range cycles {
			if c.CycleID == "" || seen[c.CycleID] {
				continue
			}
			seen[c.CycleID] = true
			out = append(out, newTaskPage(c))
		}
	}
	add(t.Active)
	add(t.Waiting)
	add(history)
	return out
}
