package store

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	MilestoneClaimed       = "claimed"
	MilestonePublished     = "published"
	MilestoneApproved      = "approved"
	MilestoneReady         = "ready"
	MilestoneHeadChanged   = "head_changed"
	MilestoneRepairStarted = "repair_started"
	MilestoneMerged        = "merged"
	MilestoneClosed        = "closed"
)

const (
	RetryCausePreparation    = "preparation"
	RetryCauseWorkerFailure  = "worker_failure"
	RetryCauseQuota          = "quota"
	RetryCauseReviewFeedback = "review_feedback"
	RetryCauseConflict       = "conflict"
	RetryCauseInterruption   = "interruption"
	RetryCauseShutdown       = "shutdown"
	RetryCauseManual         = "manual_retry"
	RetryCauseUnknown        = "unknown"
)

const (
	StepStatusError            = "error"
	StepStatusFailed           = "failed"
	StepStatusQuota            = "quota"
	StepStatusCanceled         = "canceled"
	StepStatusChangesRequested = "request_changes"
	StepStatusRunning          = "running"
	StepStatusInterrupted      = "interrupted"
	StepStatusTimedOut         = "timed_out"
	StepStatusSuccess          = "success"
)

const MaxDeliveryMilestones = 256

const prPathMarker = "/pull/"

type DeliveryMilestone struct {
	Kind    string    `json:"kind"`
	Time    time.Time `json:"ts"`
	PRURL   string    `json:"pr_url,omitempty"`
	PR      int       `json:"pr,omitempty"`
	HeadSHA string    `json:"head_sha,omitempty"`
}

type Interval struct {
	Start time.Time
	End   time.Time
}

func (i Interval) Duration() time.Duration { return i.End.Sub(i.Start) }

func knownMilestone(kind string) bool {
	switch kind {
	case MilestoneClaimed, MilestonePublished, MilestoneApproved, MilestoneReady,
		MilestoneHeadChanged, MilestoneRepairStarted, MilestoneMerged, MilestoneClosed:
		return true
	}
	return false
}

func terminalMilestone(kind string) bool {
	return kind == MilestoneMerged || kind == MilestoneClosed
}

func PRNumber(url string) int {
	_, rest, ok := strings.Cut(canonicalPRURL(url), prPathMarker)
	if !ok {
		return 0
	}
	rest, _, _ = strings.Cut(rest, "/")
	n, err := strconv.Atoi(rest)
	if err != nil || n <= 0 || strconv.Itoa(n) != rest {
		return 0
	}
	return n
}

func (r *RunSummary) RecordMilestone(m DeliveryMilestone) (DeliveryMilestone, bool) {
	if !knownMilestone(m.Kind) || m.Time.IsZero() {
		return m, false
	}
	m.Time = m.Time.UTC()
	m.PRURL = strings.TrimSpace(m.PRURL)
	if m.PRURL == "" {
		m.PRURL = strings.TrimSpace(r.PRURL)
	}
	if m.PR <= 0 {
		m.PR = PRNumber(m.PRURL)
	}
	m.HeadSHA = strings.ToLower(strings.TrimSpace(m.HeadSHA))
	if !r.acceptsMilestone(m) {
		return m, false
	}
	if extra := len(r.DeliveryMilestones) - MaxDeliveryMilestones + 1; extra > 0 {
		r.DeliveryMilestones = slices.Delete(slices.Clone(r.DeliveryMilestones), 0, extra)
	}
	r.DeliveryMilestones = append(r.DeliveryMilestones, m)
	return m, true
}

func (r *RunSummary) acceptsMilestone(m DeliveryMilestone) bool {
	pr := canonicalPRURL(m.PRURL)
	if m.Kind == MilestoneHeadChanged && (m.HeadSHA == "" || m.HeadSHA == r.latestHead(pr)) {
		return false
	}
	for i := len(r.DeliveryMilestones) - 1; i >= 0; i-- {
		got := r.DeliveryMilestones[i]
		if canonicalPRURL(got.PRURL) != pr {
			continue
		}
		if terminalMilestone(got.Kind) {
			return false
		}
		if i == len(r.DeliveryMilestones)-1 && got.Kind == m.Kind && got.HeadSHA == m.HeadSHA {
			return false
		}
	}
	return true
}

func (r *RunSummary) latestHead(pr string) string {
	for i := len(r.DeliveryMilestones) - 1; i >= 0; i-- {
		if m := r.DeliveryMilestones[i]; m.HeadSHA != "" && canonicalPRURL(m.PRURL) == pr {
			return m.HeadSHA
		}
	}
	return ""
}

func (r *RunSummary) CurrentApproval() (DeliveryMilestone, bool) {
	var approval DeliveryMilestone
	valid := false
	for _, m := range r.DeliveryMilestones {
		switch {
		case m.Kind == MilestoneApproved && m.HeadSHA != "":
			approval, valid = m, true
		case !valid:
		case canonicalPRURL(m.PRURL) != canonicalPRURL(approval.PRURL),
			m.HeadSHA != "" && m.HeadSHA != approval.HeadSHA:
			valid = false
		}
	}
	if !valid {
		return DeliveryMilestone{}, false
	}
	return approval, true
}

func (r *RunSummary) ReadyIntervals(now time.Time) []Interval {
	end := now.UTC()
	if r.FinishedAt != nil {
		end = r.FinishedAt.UTC()
	}
	tagged, _ := r.readyWaits(end)
	waits := make([]Interval, 0, len(tagged))
	for _, w := range tagged {
		waits = append(waits, w.Interval)
	}
	return subtractIntervals(MergeIntervals(waits), r.workerIntervals())
}

type readyWait struct {
	Interval
	pr string
}

func (r *RunSummary) readyWaits(openEnd time.Time) ([]readyWait, bool) {
	var waits []readyWait
	var open *DeliveryMilestone
	for i := range r.DeliveryMilestones {
		m := &r.DeliveryMilestones[i]
		switch {
		case m.Kind == MilestoneReady && open == nil:
			open = m
		case open == nil:
		case m.Kind == MilestoneRepairStarted, terminalMilestone(m.Kind):
			waits = append(waits, readyWait{Interval: Interval{Start: open.Time, End: m.Time}, pr: open.PRURL})
			open = nil
		}
	}
	if open == nil {
		return waits, false
	}
	return append(waits, readyWait{Interval: Interval{Start: open.Time, End: openEnd}, pr: open.PRURL}), true
}

func (r *RunSummary) ReadyWait(now time.Time) time.Duration {
	return UnionDuration(r.ReadyIntervals(now))
}

func (r *RunSummary) workerIntervals() []Interval {
	var out []Interval
	for _, s := range r.Steps {
		if s.WorkerID == WorkerHost || s.StartedAt == nil || s.FinishedAt == nil {
			continue
		}
		start := s.StartedAt.Add(-time.Duration(max(s.WaitMS, 0)) * time.Millisecond)
		out = append(out, Interval{Start: start, End: *s.FinishedAt})
	}
	return out
}

func MergeIntervals(in []Interval) []Interval {
	var valid []Interval
	for _, i := range in {
		if i.End.After(i.Start) {
			valid = append(valid, Interval{Start: i.Start.UTC(), End: i.End.UTC()})
		}
	}
	sort.Slice(valid, func(a, b int) bool {
		if !valid[a].Start.Equal(valid[b].Start) {
			return valid[a].Start.Before(valid[b].Start)
		}
		return valid[a].End.Before(valid[b].End)
	})
	var out []Interval
	for _, i := range valid {
		if n := len(out); n > 0 && !i.Start.After(out[n-1].End) {
			if i.End.After(out[n-1].End) {
				out[n-1].End = i.End
			}
			continue
		}
		out = append(out, i)
	}
	return out
}

func UnionDuration(in []Interval) time.Duration {
	var total time.Duration
	for _, i := range MergeIntervals(in) {
		total += i.Duration()
	}
	return total
}

func subtractIntervals(base, cuts []Interval) []Interval {
	cuts = MergeIntervals(cuts)
	var out []Interval
	for _, b := range base {
		start := b.Start
		for _, c := range cuts {
			if !c.End.After(start) || !c.Start.Before(b.End) {
				continue
			}
			if c.Start.After(start) {
				out = append(out, Interval{Start: start, End: c.Start})
			}
			start = c.End
		}
		if b.End.After(start) {
			out = append(out, Interval{Start: start, End: b.End})
		}
	}
	return out
}

func FailureAttribution(r *RunSummary, status Status) (string, Stage) {
	stage := r.Stage
	switch stage {
	case StageCompleted, StageEscalated, StageFailed:
		stage = ""
	}
	switch status {
	case StatusSucceeded, StatusRunning, "":
		return "", ""
	case StatusInterrupted:
		return RetryCauseInterruption, stage
	}
	step, ok := lastWorkerStep(r.Steps)
	switch {
	case ok:
		return stepFailureCause(step), stage
	case stage == StagePreparingWorktree:
		return RetryCausePreparation, stage
	}
	return RetryCauseUnknown, stage
}

func ShutdownAttribution(r *RunSummary) (string, Stage) {
	_, stage := FailureAttribution(r, StatusInterrupted)
	return RetryCauseShutdown, stage
}

func lastWorkerStep(steps []Step) (Step, bool) {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].WorkerID != WorkerHost {
			return steps[i], true
		}
	}
	return Step{}, false
}

func stepFailureCause(s Step) string {
	switch {
	case s.Status == StepStatusQuota:
		return RetryCauseQuota
	case s.Status == StepStatusCanceled, s.Status == StepStatusInterrupted:
		return RetryCauseInterruption
	case s.StageID == StageIDConflictRepair:
		return RetryCauseConflict
	case s.Status == StepStatusChangesRequested:
		return RetryCauseReviewFeedback
	case s.Status == StepStatusError, s.Status == StepStatusFailed:
		return RetryCauseWorkerFailure
	}
	return RetryCauseUnknown
}

func assignStepRetryCauses(r *RunSummary) {
	last := map[string]int{}
	entries := map[string]int{}
	previous := ""
	repairs := 0
	repairsAt := map[string]int{}
	for i := range r.Steps {
		s := &r.Steps[i]
		if s.StageID != previous {
			entries[s.StageID]++
			previous = s.StageID
		}
		if s.WorkerID == WorkerHost || s.StageID == "" {
			continue
		}
		key := s.StageID + "/round-" + strconv.Itoa(s.Round)
		if s.StageID == StageIDConflictRepair {
			key += "/" + strconv.Itoa(entries[s.StageID])
		}
		if prev, seen := last[key]; seen && s.RetryCause == "" {
			s.RetryCause = stepFailureCause(r.Steps[prev])
			if s.StageID != StageIDConflictRepair && repairs > repairsAt[key] {
				s.RetryCause = RetryCauseConflict
			}
		}
		last[key] = i
		if s.StageID == StageIDConflictRepair {
			repairs++
		}
		repairsAt[key] = repairs
	}
}

type DeliveryKind string

const (
	DeliveryMerged DeliveryKind = "merged"
	DeliveryNoWork DeliveryKind = "no_work"
	DeliveryClosed DeliveryKind = "closed"
)

const (
	SummaryReady            = "ready"
	SummaryConflictRepaired = "conflict repair finished"
	SummaryBranchUpdated    = "branch updated from main"
)

var (
	ErrUnsupportedDelivery = errors.New("unsupported delivery evidence")
	ErrStaleDelivery       = errors.New("delivery evidence names another PR")
)

type DeliveryEvidence struct {
	Kind    DeliveryKind `json:"kind"`
	At      time.Time    `json:"at"`
	PRURL   string       `json:"pr_url,omitempty"`
	HeadSHA string       `json:"head_sha,omitempty"`
}

func (e *DeliveryEvidence) strength() int {
	if e == nil {
		return 0
	}
	switch e.Kind {
	case DeliveryMerged:
		return 2
	case DeliveryNoWork:
		return 1
	}
	return 0
}

func (e *DeliveryEvidence) delivered() bool {
	return e.strength() > 0
}

func (e *DeliveryEvidence) closedPR(prURL string) bool {
	return e != nil && e.Kind == DeliveryClosed && prURL != "" && SamePR(e.PRURL, prURL)
}

func SamePR(a, b string) bool {
	return canonicalPRURL(a) == canonicalPRURL(b)
}

func cloneDelivery(e *DeliveryEvidence) *DeliveryEvidence {
	if e == nil {
		return nil
	}
	c := *e
	c.At = c.At.UTC()
	return &c
}

func validDelivery(r *RunSummary, e DeliveryEvidence, now time.Time) (DeliveryEvidence, error) {
	switch e.Kind {
	case DeliveryMerged:
	case DeliveryNoWork:
		if !r.archiveTarget() {
			return e, fmt.Errorf("%w: %s for a %s run", ErrUnsupportedDelivery, e.Kind, r.Kind)
		}
	case DeliveryClosed:
		if e.PRURL == "" && r.PRURL == "" {
			return e, fmt.Errorf("%w: %s without a PR", ErrUnsupportedDelivery, e.Kind)
		}
	default:
		return e, fmt.Errorf("%w: kind %q", ErrUnsupportedDelivery, e.Kind)
	}
	switch {
	case e.PRURL == "":
		e.PRURL = r.PRURL
	case r.PRURL != "" && !SamePR(r.PRURL, e.PRURL):
		return e, fmt.Errorf("%w: %s, run tracks %s", ErrStaleDelivery, e.PRURL, r.PRURL)
	}
	if e.At.IsZero() {
		e.At = now
	}
	e.At = e.At.UTC()
	return e, nil
}

func preferDelivery(current, next *DeliveryEvidence) *DeliveryEvidence {
	if next.strength() > current.strength() {
		return next
	}
	return current
}

func (r *RunSummary) archiveTarget() bool {
	return r.Kind == KindArchive || r.BlueprintID == BlueprintArchive
}
