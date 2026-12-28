package dashboard

import (
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/store"
)

const (
	timeCode   = "code"
	timeReview = "review"
	timeOther  = "other"
	timeReady  = "ready"
	timeQuota  = "quota"

	minTimeSegment = 1.5
)

type timePartView struct {
	Key     string
	Label   string
	Text    string
	State   string
	Timed   int
	Steps   int
	Pending bool
	Missing bool
	Open    bool
}

type timeSegmentView struct {
	Key   string
	X     string
	Width string
}

type timeSpentView struct {
	Agents   timePartView
	Worker   timePartView
	Ready    timePartView
	Parts    []timePartView
	Segments []timeSegmentView
}

type phaseTime struct {
	ms      int64
	steps   int
	timed   int
	pending bool
	missing bool
}

func (p *phaseTime) add(s store.StepAttempt, active bool) {
	if active {
		p.pending = true
		return
	}
	p.steps++
	if durationKnown(s) {
		p.timed++
		p.ms += max(s.DurationMS, 0)
	}
}

func (p phaseTime) plus(o phaseTime) phaseTime {
	return phaseTime{
		ms: p.ms + o.ms, steps: p.steps + o.steps, timed: p.timed + o.timed,
		pending: p.pending || o.pending, missing: p.missing || o.missing,
	}
}

func (p *phaseTime) checkEvidence(rail store.StageRail, key store.RailStageKey, ranWithoutSteps, missingWithoutStage bool) {
	if p.steps > 0 || p.pending {
		return
	}
	stage, shown := rail.Stage(key)
	switch {
	case !shown:
		p.missing = ranWithoutSteps || missingWithoutStage
	case rail.Active == key && rail.Repair == "":
		p.pending = true
	case stage.State == store.RailPending || stage.State == store.RailSkipped:
		p.missing = ranWithoutSteps
	default:
		p.missing = true
	}
}

func (p phaseTime) part(key, label string, format func(int64) string) timePartView {
	v := timePartView{Key: key, Label: label, State: "complete", Timed: p.timed, Steps: p.steps, Pending: p.pending, Missing: p.missing}
	switch {
	case p.steps == 0 && p.pending:
		v.State = "pending"
	case p.steps == 0 && p.missing, p.steps > 0 && p.timed == 0:
		v.State, v.Text = "unknown", "unknown"
	default:
		v.Text = format(p.ms)
		if p.timed < p.steps || p.missing {
			v.State = "partial"
		}
	}
	return v
}

func durationKnown(s store.StepAttempt) bool {
	return s.DurationMS > 0 || s.StartedAt != nil && s.FinishedAt != nil
}

func stepPhase(s store.StepAttempt) string {
	return labelPhase(stepLabel(s.StageID, store.Stage(s.Role)))
}

func labelPhase(label string) string {
	switch label {
	case "Code", "Archive", "Fix", "Conflict repair":
		return timeCode
	case "Review":
		return timeReview
	default:
		return timeOther
	}
}

func firstPass(s store.StepAttempt) bool {
	label := stepLabel(s.StageID, store.Stage(s.Role))
	return label == "Code" || label == "Archive"
}

func newTimeSpent(c store.CycleOutcome) timeSpentView {
	phases := map[string]*phaseTime{timeCode: {}, timeReview: {}, timeOther: {}}
	recorded, coded, quota := false, false, c.Timing.QuotaWaitMS
	for _, a := range c.Attempts {
		for _, s := range a.Steps {
			recorded, coded = true, coded || firstPass(s)
			if s.WorkerID != store.WorkerHost {
				phases[stepPhase(s)].add(s, false)
			}
		}
		if a.Active != nil {
			recorded, coded = true, coded || firstPass(*a.Active)
			quota += max(a.Active.WaitMS, 0)
			if a.Active.WorkerID != store.WorkerHost {
				phases[stepPhase(*a.Active)].add(*a.Active, true)
			}
		}
	}
	rounds := newRoundHistory(c)
	if phase := phases[enteredPhase(c)]; phase != nil {
		phase.pending = true
	}
	if rounds.open() {
		phases[timeReview].pending = true
	}
	code, review, other := *phases[timeCode], *phases[timeReview], *phases[timeOther]
	codeKey, codeLabel := store.RailCode, "Code"
	if archiveWorkflow(c) {
		codeKey, codeLabel = store.RailArchive, "Archive"
	}
	if recorded {
		entered := map[string]bool{timeReview: len(c.ReviewRounds) > 0}
		for _, t := range c.Transitions {
			entered[labelPhase(stepLabel(t.StageID, t.Stage))] = true
		}
		repairedOnly := !coded && (code.steps > 0 || code.pending)
		code.checkEvidence(c.Rail, codeKey, entered[timeCode], true)
		code.missing = code.missing || repairedOnly
		review.checkEvidence(c.Rail, store.RailReview, entered[timeReview], code.missing)
		review.missing = review.missing || rounds.unexecuted
	} else {
		code.missing, review.missing = true, true
	}
	agents := code.plus(review).plus(other)
	v := timeSpentView{
		Agents: agents.part("agents", "agents", briefDuration),
		Worker: agents.part("worker", "worker time", spacedDuration),
		Ready:  readyPart(c, briefDuration),
		Parts: []timePartView{
			code.part(timeCode, codeLabel, spacedDuration),
			review.part(timeReview, "Review", spacedDuration),
		},
	}
	if other.steps > 0 || other.pending {
		v.Parts = append(v.Parts, other.part(timeOther, "Other steps", spacedDuration))
	}
	quotaPart := timePartView{Key: timeQuota, Label: "Quota pauses", State: "complete", Text: spacedDuration(quota)}
	if agents.missing {
		quotaPart.State, quotaPart.Missing = "partial", true
		if quota <= 0 {
			quotaPart.State, quotaPart.Text = "unknown", "unknown"
		}
	}
	v.Parts = append(v.Parts, readyPart(c, spacedDuration), quotaPart)
	v.Segments = timeSegments([]string{timeCode, timeReview, timeOther, timeReady, timeQuota},
		[]int64{code.ms, review.ms, other.ms, c.Timing.ReadyWaitMS, quota})
	return v
}

func (v *timeSpentView) markPaused() {
	for i := range v.Parts {
		if v.Parts[i].Key != timeQuota {
			continue
		}
		v.Parts[i].Pending = true
		if v.Parts[i].State == "unknown" {
			v.Parts[i].State, v.Parts[i].Text = "pending", ""
		}
	}
}

func readyPart(c store.CycleOutcome, format func(int64) string) timePartView {
	v := timePartView{Key: timeReady, Label: "Ready wait", State: "complete", Text: format(openDuration(c.Timing.ReadyWaitMS, c.Timing.ReadyWaitOpen)), Open: c.Timing.ReadyWaitOpen}
	if !readyWaitKnown(c) {
		v.State, v.Text = "unknown", "unknown"
	}
	return v
}

func readyWaitKnown(c store.CycleOutcome) bool {
	if c.Timing.ReadyWaitMS > 0 || c.Timing.ReadyWaitOpen {
		return true
	}
	if ready, ok := c.Rail.Stage(store.RailReady); ok {
		return ready.State != store.RailUnknown
	}
	merge, ok := c.Rail.Stage(store.RailMerge)
	return ok && (merge.State == store.RailPending || merge.State == store.RailSkipped)
}

func archiveWorkflow(c store.CycleOutcome) bool {
	return c.Rail.Workflow == store.KindArchive || c.Kind == store.KindArchive
}

func timeSegments(keys []string, durations []int64) []timeSegmentView {
	var total float64
	for _, ms := range durations {
		total += float64(max(ms, 0))
	}
	if total == 0 {
		return nil
	}
	widths := make([]float64, len(durations))
	var sum float64
	for i, ms := range durations {
		if ms > 0 {
			widths[i] = max(float64(ms)/total*100, minTimeSegment)
			sum += widths[i]
		}
	}
	var out []timeSegmentView
	var x float64
	for i, width := range widths {
		if width == 0 {
			continue
		}
		width = width / sum * 100
		out = append(out, timeSegmentView{Key: keys[i], X: percent(x), Width: percent(width)})
		x += width
	}
	return out
}

func openDuration(ms int64, open bool) int64 {
	if d := time.Duration(ms) * time.Millisecond; open && d < time.Second {
		return d.Round(time.Second).Milliseconds()
	}
	return ms
}

func spacedDuration(ms int64) string {
	d := time.Duration(max(ms, 0)) * time.Millisecond
	if d == 0 {
		return "0s"
	}
	if d < time.Second {
		return d.String()
	}
	d = d.Round(time.Second)
	var parts []string
	for _, unit := range []struct {
		size time.Duration
		name string
	}{{time.Hour, "h"}, {time.Minute, "m"}, {time.Second, "s"}} {
		if n := d / unit.size; n > 0 {
			parts = append(parts, strconv.FormatInt(int64(n), 10)+unit.name)
			d -= n * unit.size
		}
	}
	return strings.Join(parts, " ")
}

func briefDuration(ms int64) string {
	if d := time.Duration(ms) * time.Millisecond; d.Round(time.Second) >= time.Minute {
		return spacedDuration(d.Round(time.Minute).Milliseconds())
	}
	return spacedDuration(ms)
}
