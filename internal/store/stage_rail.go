package store

import (
	"slices"
	"sort"
	"strconv"
	"time"
)

type RailStageKey string

const (
	RailPrepare RailStageKey = "prepare"
	RailCode    RailStageKey = "code"
	RailArchive RailStageKey = "archive"
	RailPR      RailStageKey = "pr"
	RailReview  RailStageKey = "review"
	RailReady   RailStageKey = "ready"
	RailMerge   RailStageKey = "merge"
)

type RailState string

const (
	RailPending RailState = "pending"
	RailActive  RailState = "active"
	RailWaiting RailState = "waiting"
	RailDone    RailState = "done"
	RailFailed  RailState = "failed"
	RailStopped RailState = "stopped"
	RailSkipped RailState = "skipped"
	RailUnknown RailState = "unknown"
)

const (
	RepairReviewFeedback = RetryCauseReviewFeedback
	RepairConflict       = RetryCauseConflict
)

const (
	implementationStageID = "implementation"
	archiveStageID        = "archive"
)

var (
	issueRail   = []RailStageKey{RailPrepare, RailCode, RailPR, RailReview, RailReady, RailMerge}
	archiveRail = []RailStageKey{RailPrepare, RailArchive, RailPR, RailMerge}
)

type RailStage struct {
	Key   RailStageKey `json:"key"`
	State RailState    `json:"state"`
	Count int          `json:"count,omitempty"`
}

type StageRail struct {
	Workflow  string         `json:"workflow"`
	Stages    []RailStage    `json:"stages"`
	Active    RailStageKey   `json:"active,omitempty"`
	LastStage RailStageKey   `json:"last_stage,omitempty"`
	Outcome   TaskStatus     `json:"outcome,omitempty"`
	Repair    string         `json:"repair,omitempty"`
	CI        *CIObservation `json:"ci,omitempty"`
}

func cloneStageRail(r StageRail) StageRail {
	r.Stages = slices.Clone(r.Stages)
	r.CI = clonePtr(r.CI)
	return r
}

func (r StageRail) Stage(key RailStageKey) (RailStage, bool) {
	for _, s := range r.Stages {
		if s.Key == key {
			return s, true
		}
	}
	return RailStage{}, false
}

func (r StageRail) paused() StageRail {
	out := cloneStageRail(r)
	for i := range out.Stages {
		if out.Stages[i].Key == out.Active && out.Stages[i].State == RailActive {
			out.Stages[i].State = RailWaiting
		}
	}
	return out
}

type railSignalKind int

const (
	railEnter railSignalKind = iota + 1
	railFix
	railRepair
	railMilestone
	railOutcome
)

type railSignal struct {
	at        time.Time
	order     int
	kind      railSignalKind
	key       RailStageKey
	milestone string
	status    Status
	released  bool
	pass      string
	round     string
}

type railBuilder struct {
	workflow string
	stages   []RailStage
	cur      int
	repair   string

	passes          map[string]bool
	rounds          map[string]bool
	codeSinceReview bool
	codePasses      int
	reviewRounds    int
	reviewSeen      bool
	readySeen       bool
	changeRequests  map[string]bool
}

func newRailBuilder(workflow string) *railBuilder {
	keys := issueRail
	if workflow == KindArchive {
		keys = archiveRail
	}
	b := &railBuilder{workflow: workflow, cur: -1, passes: map[string]bool{}, rounds: map[string]bool{}, changeRequests: map[string]bool{}}
	for _, k := range keys {
		b.stages = append(b.stages, RailStage{Key: k, State: RailPending})
	}
	return b
}

func (b *railBuilder) pos(k RailStageKey) int {
	for i, s := range b.stages {
		if s.Key == k {
			return i
		}
	}
	return -1
}

func (b *railBuilder) set(k RailStageKey, s RailState) {
	if i := b.pos(k); i >= 0 {
		b.stages[i].State = s
	}
}

func (b *railBuilder) state(k RailStageKey) RailState {
	if i := b.pos(k); i >= 0 {
		return b.stages[i].State
	}
	return ""
}

func (b *railBuilder) enter(k RailStageKey) {
	i := b.pos(k)
	if i < 0 {
		return
	}
	if b.cur >= 0 && b.cur != i {
		if b.cur < i {
			b.leaveForward(b.cur)
		} else {
			for j := i + 1; j < len(b.stages); j++ {
				if b.stages[j].State != RailDone {
					b.stages[j].State = RailPending
				}
			}
		}
	}
	b.stages[i].State = RailActive
	b.cur = i
}

func (b *railBuilder) leaveForward(i int) {
	switch b.stages[i].State {
	case RailActive, RailWaiting:
		b.stages[i].State = RailDone
	case RailFailed, RailStopped:
		b.stages[i].State = RailUnknown
	}
}

func (b *railBuilder) apply(s railSignal) {
	switch s.kind {
	case railEnter:
		b.repair = ""
		b.enter(s.key)
	case railFix:
		b.enter(RailReview)
		b.repair = RepairReviewFeedback
	case railRepair:
		b.set(RailMerge, RailPending)
		b.set(RailReady, RailPending)
		b.enter(s.key)
		b.repair = RepairConflict
	case railMilestone:
		b.milestone(s.milestone)
	case railOutcome:
		b.outcome(s.status, s.released)
	}
	b.count(s)
}

func (b *railBuilder) count(s railSignal) {
	if s.pass != "" && !b.passes[s.pass] {
		b.passes[s.pass] = true
		b.codePasses++
		b.codeSinceReview = true
	}
	if s.round == "" {
		return
	}
	b.reviewSeen = true
	if !b.rounds[s.round] || b.codeSinceReview {
		b.reviewRounds++
	}
	b.rounds[s.round] = true
	b.codeSinceReview = false
}

func (b *railBuilder) milestone(kind string) {
	switch kind {
	case MilestonePublished:
		b.set(RailPR, RailDone)
	case MilestoneApproved:
		if b.state(RailReview) == RailActive {
			b.set(RailReview, RailDone)
		}
	case MilestoneReady:
		if b.workflow == KindArchive {
			return
		}
		b.readySeen = true
		if b.state(RailReview) == RailActive {
			b.set(RailReview, RailDone)
		}
		b.set(RailReady, RailDone)
	case MilestoneHeadChanged:
		if b.state(RailReady) == RailDone {
			b.set(RailReady, RailPending)
		}
	case MilestoneRepairStarted:
		b.set(RailReady, RailPending)
		b.set(RailMerge, RailPending)
	case MilestoneMerged:
		b.set(RailMerge, RailDone)
		b.cur = b.pos(RailMerge)
	case MilestoneClosed:
		b.set(RailMerge, RailFailed)
		b.cur = b.pos(RailMerge)
	}
}

func (b *railBuilder) outcome(status Status, released bool) {
	if b.cur < 0 {
		return
	}
	st := &b.stages[b.cur]
	if st.State != RailActive && st.State != RailWaiting {
		return
	}
	switch {
	case status == StatusFailed:
		st.State = RailFailed
	case status == StatusEscalated, status == StatusInterrupted && !released:
		st.State = RailStopped
	}
}

func (b *railBuilder) finish(c *CycleOutcome, ci *CIObservation) StageRail {
	switch {
	case c.Status == TaskSucceeded && c.Reason == DeliveryNoWork:
		b.finishNoWork()
	case c.Status == TaskSucceeded:
		b.leaveCurrent()
		b.set(RailMerge, RailDone)
		b.cur = b.pos(RailMerge)
	case c.Status == TaskFailed && c.Reason == DeliveryClosed:
		b.set(RailMerge, RailFailed)
		b.cur = b.pos(RailMerge)
	case c.Status == TaskWaiting && b.state(RailMerge) == RailPending:
		b.enter(RailMerge)
	}
	b.settleCurrent(c.Status)
	b.fillGaps(c.Status)
	if b.workflow != KindArchive && !b.reviewSeen && (b.readySeen || b.reachedMerge()) {
		b.omit(RailReview)
	}
	rail := StageRail{Workflow: b.workflow, Stages: b.stages, CI: ci}
	for i := range rail.Stages {
		switch rail.Stages[i].Key {
		case RailCode, RailArchive:
			rail.Stages[i].Count = shownCount(b.codePasses)
		case RailReview:
			rail.Stages[i].Count = shownCount(b.reviewRounds)
		}
	}
	if b.cur >= 0 {
		rail.LastStage = rail.Stages[b.cur].Key
		if s := rail.Stages[b.cur].State; s == RailActive || s == RailWaiting {
			rail.Active = rail.LastStage
		}
	}
	switch c.Status {
	case TaskSucceeded, TaskFailed, TaskEscalated, TaskInterrupted:
		rail.Outcome = c.Status
	case TaskRunning:
		rail.Repair = b.repair
	}
	return rail
}

func (b *railBuilder) omit(k RailStageKey) {
	var current RailStageKey
	if b.cur >= 0 {
		current = b.stages[b.cur].Key
	}
	b.stages = slices.DeleteFunc(b.stages, func(s RailStage) bool { return s.Key == k })
	b.cur = b.pos(current)
}

func shownCount(n int) int {
	if n > 1 {
		return n
	}
	return 0
}

func (b *railBuilder) reachedMerge() bool {
	switch b.state(RailMerge) {
	case RailActive, RailWaiting, RailDone, RailFailed:
		return true
	}
	return false
}

func (b *railBuilder) leaveCurrent() {
	if b.cur < 0 || b.stages[b.cur].Key == RailMerge {
		return
	}
	switch b.stages[b.cur].State {
	case RailActive, RailWaiting, RailFailed, RailStopped:
		b.stages[b.cur].State = RailUnknown
	}
}

func (b *railBuilder) finishNoWork() {
	if b.cur >= 0 && b.stages[b.cur].State == RailActive {
		b.stages[b.cur].State = RailDone
	}
	for i := max(b.cur+1, 0); i < len(b.stages); i++ {
		if b.stages[i].State == RailPending {
			b.stages[i].State = RailSkipped
		}
	}
}

func (b *railBuilder) settleCurrent(status TaskStatus) {
	if b.cur < 0 {
		return
	}
	st := &b.stages[b.cur]
	if st.State != RailActive && st.State != RailWaiting {
		return
	}
	switch status {
	case TaskFailed:
		st.State = RailFailed
	case TaskEscalated, TaskInterrupted:
		st.State = RailStopped
	case TaskUnknown:
		st.State = RailUnknown
	}
}

func (b *railBuilder) fillGaps(status TaskStatus) {
	end := b.cur
	if end < 0 && status != TaskRunning && status != TaskWaiting {
		end = len(b.stages)
	}
	for i := 0; i < end; i++ {
		if b.stages[i].State == RailPending {
			b.stages[i].State = RailUnknown
		}
	}
}

func cycleWorkflow(c *CycleOutcome) string {
	if c.Kind == KindArchive {
		return KindArchive
	}
	return KindIssue
}

func buildStageRail(c *CycleOutcome, runs []*RunSummary) (StageRail, StepCounts) {
	b := newRailBuilder(cycleWorkflow(c))
	signals := railSignals(c.CycleID, b.workflow, runs)
	for _, s := range signals {
		b.apply(s)
	}
	b.recordChangeRequests(c.CycleID, runs)
	counts := StepCounts{CodePasses: b.codePasses, ReviewRounds: b.reviewRounds, ChangeRequests: len(b.changeRequests)}
	return b.finish(c, cycleCI(c.PRURL, runs)), counts
}

func (b *railBuilder) recordChangeRequests(cycleID string, runs []*RunSummary) {
	var recorded []ReviewRound
	var first time.Time
	for _, r := range runs {
		for _, rr := range r.ReviewRounds {
			recorded = append(recorded, rr)
			if first.IsZero() || rr.StartedAt.Before(first) {
				first = rr.StartedAt
			}
			if rr.Verdict == ReviewVerdictRequestChanges {
				b.changeRequests[canonicalPRURL(rr.PRURL)+"/"+strconv.Itoa(rr.Round)+"/"+rr.HeadSHA] = true
			}
		}
	}
	unrecorded := func(r *RunSummary, st *Step) bool {
		return len(recorded) == 0 || st.StartedAt != nil && st.StartedAt.Before(first) &&
			!slices.ContainsFunc(recorded, func(rr ReviewRound) bool { return rr.Round == st.Round && prsAgree(rr.PRURL, r.PRURL) })
	}
	for _, r := range runs {
		entries := map[string]int{}
		previous := ""
		for i := range r.Steps {
			st := &r.Steps[i]
			stageID := stepStageID(st)
			if stageID != previous {
				entries[stageID]++
				previous = stageID
			}
			if stageID == reviewStageID && st.Status == StepStatusChangesRequested && unrecorded(r, st) {
				b.changeRequests[stepOccurrence(cycleID, r, st, stageID, entries[stageID])] = true
			}
		}
	}
}

func railSignals(cycleID, workflow string, runs []*RunSummary) []railSignal {
	var out []railSignal
	add := func(s railSignal) {
		s.order = len(out)
		out = append(out, s)
	}
	for _, r := range runs {
		for _, t := range r.StageTransitions {
			if t.Outcome != "" && t.Outcome != StatusRunning {
				continue
			}
			if s, ok := transitionSignal(workflow, t); ok {
				s.at = t.Time
				add(s)
			}
		}
		entries := map[string]int{}
		previous := ""
		steps := r.Steps
		if r.ActiveStep != nil && r.Status == StatusRunning {
			steps = append(slices.Clip(steps), *r.ActiveStep)
		}
		for i := range steps {
			st := &steps[i]
			stageID := stepStageID(st)
			if stageID != previous {
				entries[stageID]++
				previous = stageID
			}
			s, ok := stepSignal(workflow, stageID)
			if !ok {
				continue
			}
			s.at = r.StartedAt
			if st.StartedAt != nil && !st.StartedAt.IsZero() {
				s.at = *st.StartedAt
			}
			key := stepOccurrence(cycleID, r, st, stageID, entries[stageID])
			switch s.key {
			case RailReview:
				if s.kind == railEnter {
					s.round = key
				} else {
					s.pass = key
				}
			case RailCode, RailArchive:
				s.pass = key
			}
			add(s)
		}
		for _, m := range r.DeliveryMilestones {
			add(railSignal{at: m.Time, kind: railMilestone, milestone: m.Kind})
		}
		if r.Finished() {
			add(railSignal{at: effectiveRunTime(r), kind: railOutcome, status: r.Status, released: r.SlotReleased()})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].at.Equal(out[j].at) {
			return out[i].at.Before(out[j].at)
		}
		return out[i].order < out[j].order
	})
	return out
}

func transitionSignal(workflow string, t StageTransition) (railSignal, bool) {
	switch t.Stage {
	case StagePreparingWorktree:
		return railSignal{kind: railEnter, key: RailPrepare}, true
	case StageCoding:
		return railSignal{kind: railEnter, key: workKey(workflow)}, true
	case StageArchiving:
		if t.StageID == StageIDConflictRepair {
			return railSignal{kind: railRepair, key: RailArchive}, true
		}
		return railSignal{kind: railEnter, key: workKey(workflow)}, true
	case StagePublishingPR:
		return railSignal{kind: railEnter, key: RailPR}, true
	case StageReviewing:
		return railSignal{kind: railEnter, key: RailReview}, true
	case StageFixing:
		return stepSignal(workflow, t.StageID)
	case StageWaitingMerge:
		return railSignal{kind: railEnter, key: RailMerge}, true
	}
	return railSignal{}, false
}

func stepSignal(workflow, stageID string) (railSignal, bool) {
	switch stageID {
	case implementationStageID, archiveStageID:
		return railSignal{kind: railEnter, key: workKey(workflow)}, true
	case fixStageID:
		if workflow == KindArchive {
			return railSignal{kind: railRepair, key: RailArchive}, true
		}
		return railSignal{kind: railFix, key: RailReview}, true
	case StageIDConflictRepair, StageIDCheckRepair:
		return railSignal{kind: railRepair, key: workKey(workflow)}, true
	case reviewStageID:
		return railSignal{kind: railEnter, key: RailReview}, true
	case StageIDMergeWait:
		return railSignal{kind: railEnter, key: RailMerge}, true
	}
	return railSignal{}, false
}

func workKey(workflow string) RailStageKey {
	if workflow == KindArchive {
		return RailArchive
	}
	return RailCode
}

func stepStageID(st *Step) string {
	if st.StageID != "" {
		return st.StageID
	}
	switch Stage(st.Role) {
	case StageCoding:
		return implementationStageID
	case StageReviewing:
		return reviewStageID
	case StageFixing:
		return fixStageID
	case StageArchiving:
		return archiveStageID
	case StageWaitingMerge:
		return StageIDMergeWait
	}
	return ""
}

func stepOccurrence(cycleID string, r *RunSummary, st *Step, stageID string, entry int) string {
	if st.OccurrenceID != "" {
		return st.OccurrenceID
	}
	legacy := *st
	legacy.StageID = stageID
	return occurrenceID(&RunSummary{RunID: r.RunID, CycleID: cycleID}, legacy, entry)
}

func cycleCI(prURL string, runs []*RunSummary) *CIObservation {
	pr := canonicalPRURL(prURL)
	if pr == "" {
		return nil
	}
	var head string
	var headAt time.Time
	var latest *CIObservation
	for _, r := range runs {
		for _, m := range r.DeliveryMilestones {
			if m.HeadSHA != "" && canonicalPRURL(m.PRURL) == pr && !m.Time.Before(headAt) {
				head, headAt = m.HeadSHA, m.Time
			}
		}
		for i := range r.CIObservations {
			o := &r.CIObservations[i]
			if canonicalPRURL(o.PRURL) == pr && (latest == nil || !o.Time.Before(latest.Time)) {
				latest = o
			}
		}
	}
	if latest == nil || head != "" && latest.HeadSHA != head {
		return nil
	}
	return clonePtr(latest)
}
