package store

import (
	"slices"
	"strings"
	"time"
)

const (
	MaxStageTransitions = 256
	MaxCIObservations   = 64
)

const (
	CIPending = "pending"
	CIPassed  = "passed"
	CIFailed  = "failed"
)

const (
	ReasonReady     = "ready"
	ReasonCIFailure = "ci_failure"
)

type StageTransition struct {
	Time         time.Time `json:"ts"`
	Stage        Stage     `json:"stage"`
	StageID      string    `json:"stage_id,omitempty"`
	Attempt      int       `json:"attempt,omitempty"`
	OccurrenceID string    `json:"occurrence_id,omitempty"`
	Outcome      Status    `json:"outcome,omitempty"`
	Reason       string    `json:"reason,omitempty"`
}

type CIObservation struct {
	Time       time.Time `json:"ts"`
	PRURL      string    `json:"pr_url,omitempty"`
	PR         int       `json:"pr,omitempty"`
	HeadSHA    string    `json:"head_sha"`
	Conclusion string    `json:"conclusion"`
	RunID      int64     `json:"run_id,omitempty"`
	RunAttempt int       `json:"run_attempt,omitempty"`
}

func knownCIConclusion(c string) bool {
	switch c {
	case CIPending, CIPassed, CIFailed:
		return true
	}
	return false
}

func (r *RunSummary) RecordTransition(t StageTransition) (StageTransition, bool) {
	if t.Stage == "" || t.Time.IsZero() {
		return t, false
	}
	t.Time = t.Time.UTC()
	if t.Outcome == "" {
		t.Outcome = StatusRunning
	}
	if n := len(r.StageTransitions); n > 0 {
		last := r.StageTransitions[n-1]
		if t.Time.Before(last.Time) {
			t.Time = last.Time
		}
		if last.Stage == t.Stage && last.StageID == t.StageID && last.Attempt == t.Attempt &&
			last.Outcome == t.Outcome && last.Reason == t.Reason {
			return t, false
		}
	}
	if extra := len(r.StageTransitions) - MaxStageTransitions + 1; extra > 0 {
		r.StageTransitions = slices.Delete(slices.Clone(r.StageTransitions), 0, extra)
	}
	r.StageTransitions = append(r.StageTransitions, t)
	return t, true
}

func (r *RunSummary) RecordCIObservation(o CIObservation) (CIObservation, bool) {
	o.HeadSHA = strings.ToLower(strings.TrimSpace(o.HeadSHA))
	if !knownCIConclusion(o.Conclusion) || o.HeadSHA == "" || o.Time.IsZero() {
		return o, false
	}
	o.Time = o.Time.UTC()
	o.PRURL = strings.TrimSpace(o.PRURL)
	if o.PRURL == "" {
		o.PRURL = strings.TrimSpace(r.PRURL)
	}
	if o.PR <= 0 {
		o.PR = PRNumber(o.PRURL)
	}
	if o.Conclusion != CIFailed {
		o.RunID, o.RunAttempt = 0, 0
	}
	if got, ok := r.CIForHead(o.PRURL, o.HeadSHA); ok && got.Conclusion == o.Conclusion &&
		got.RunID == o.RunID && got.RunAttempt == o.RunAttempt {
		return o, false
	}
	if extra := len(r.CIObservations) - MaxCIObservations + 1; extra > 0 {
		r.CIObservations = slices.Delete(slices.Clone(r.CIObservations), 0, extra)
	}
	r.CIObservations = append(r.CIObservations, o)
	return o, true
}

func (r *RunSummary) CIForHead(prURL, head string) (CIObservation, bool) {
	pr := canonicalPRURL(prURL)
	if pr == "" {
		pr = canonicalPRURL(r.PRURL)
	}
	head = strings.ToLower(strings.TrimSpace(head))
	for i := len(r.CIObservations) - 1; i >= 0; i-- {
		o := r.CIObservations[i]
		if head != "" && o.HeadSHA == head && canonicalPRURL(o.PRURL) == pr {
			return o, true
		}
	}
	return CIObservation{}, false
}

func (r *RunSummary) CurrentReady() (DeliveryMilestone, bool) {
	var ready DeliveryMilestone
	valid := false
	for _, m := range r.DeliveryMilestones {
		switch {
		case m.Kind == MilestoneReady:
			ready, valid = m, true
		case !valid:
		case canonicalPRURL(m.PRURL) != canonicalPRURL(ready.PRURL):
		case m.Kind == MilestoneRepairStarted, m.Kind == MilestoneClosed,
			m.Kind == MilestoneHeadChanged && m.HeadSHA != ready.HeadSHA:
			valid = false
		}
	}
	if !valid {
		return DeliveryMilestone{}, false
	}
	return ready, true
}

func assignTransitionOccurrences(r *RunSummary) {
	for i := range r.StageTransitions {
		t := &r.StageTransitions[i]
		if t.OccurrenceID != "" || t.StageID == "" || t.Attempt <= 0 {
			continue
		}
		t.OccurrenceID = occurrenceFor(r, t.StageID, t.Attempt)
	}
}

func occurrenceFor(r *RunSummary, stageID string, attempt int) string {
	if a := r.ActiveStep; a != nil && a.StageID == stageID && a.Attempt == attempt && a.OccurrenceID != "" {
		return a.OccurrenceID
	}
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if s := r.Steps[i]; s.StageID == stageID && s.Attempt == attempt {
			return s.OccurrenceID
		}
	}
	return ""
}
