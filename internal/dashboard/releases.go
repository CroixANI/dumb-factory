package dashboard

import (
	"strconv"
	"time"

	"dumb-factory/internal/store"
)

const (
	ReleaseDataUnavailable = "unavailable"
	ReleaseDataStale       = "stale"
	ReleaseDataCurrent     = "current"
)

type ReleaseStatus struct {
	State      string                     `json:"state"`
	ObservedAt *time.Time                 `json:"observed_at,omitempty"`
	Coverage   *store.ReleaseCoverage     `json:"coverage,omitempty"`
	Assignment string                     `json:"assignment,omitempty"`
	Counts     *store.ReleaseCounts       `json:"counts"`
	Versions   []store.ReleaseVersion     `json:"versions"`
	Unassigned []store.PublicationAttempt `json:"unassigned"`
}

func releaseDataState(o *store.ReleaseOutcomes) string {
	if o == nil {
		return ReleaseDataUnavailable
	}
	rel, att := o.Coverage.Releases, o.Coverage.Attempts
	switch {
	case rel.State != store.CoverageComplete && rel.CompleteAt == nil:
		return ReleaseDataUnavailable
	case rel.State != store.CoverageComplete,
		att.State == store.CoverageUnavailable && att.CompleteAt != nil:
		return ReleaseDataStale
	}
	return ReleaseDataCurrent
}

func staleSince(c store.ReleaseCoverage) *time.Time {
	var since *time.Time
	for _, s := range []store.SourceCoverage{c.Releases, c.Attempts} {
		if s.State == store.CoverageComplete || s.CompleteAt == nil {
			continue
		}
		if since == nil || s.CompleteAt.Before(*since) {
			since = s.CompleteAt
		}
	}
	return since
}

func statusReleases(o *store.ReleaseOutcomes, limit int) ReleaseStatus {
	st := ReleaseStatus{
		State:      releaseDataState(o),
		Versions:   []store.ReleaseVersion{},
		Unassigned: []store.PublicationAttempt{},
	}
	if o == nil {
		return st
	}
	cov := o.Coverage
	st.ObservedAt = timePtr(o.ObservedAt)
	st.Coverage = &cov
	st.Assignment = o.Assignment
	if st.State != ReleaseDataUnavailable {
		counts := o.Counts
		st.Counts = &counts
	}
	st.Versions = append(st.Versions, limited(o.Versions, limit)...)
	for i := range st.Versions {
		st.Versions[i].Attempts = nonNil(st.Versions[i].Attempts)
	}
	st.Unassigned = append(st.Unassigned, limited(o.Unassigned, limit)...)
	return st
}

func limited[T any](s []T, limit int) []T {
	if limit > 0 && len(s) > limit {
		return s[:limit]
	}
	return s
}

type sourceCoverageView struct {
	State    string
	Reason   string
	Checked  timeView
	Complete timeView
}

func newSourceCoverage(c store.SourceCoverage) sourceCoverageView {
	v := sourceCoverageView{
		State:    c.State,
		Reason:   c.Reason,
		Checked:  newTimePtr(c.CheckedAt),
		Complete: newTimePtr(c.CompleteAt),
	}
	if v.State == "" {
		v.State = store.CoverageUnknown
	}
	return v
}

type chipView struct {
	Class string
	Glyph string
}

var (
	chipSucceeded   = chipView{Class: "succeeded", Glyph: "✓"}
	chipFailed      = chipView{Class: "failed", Glyph: "✕"}
	chipRunning     = chipView{Class: "running", Glyph: "●"}
	chipWaiting     = chipView{Class: "waiting", Glyph: "‖"}
	chipInterrupted = chipView{Class: "interrupted", Glyph: "⊘"}
	chipSkipped     = chipView{Class: "unknown", Glyph: "–"}
	chipUnknown     = chipView{Class: "unknown", Glyph: "?"}
)

var outcomeChips = map[string]chipView{
	"success":         chipSucceeded,
	"failure":         chipFailed,
	"timed_out":       chipFailed,
	"startup_failure": chipFailed,
	"cancelled":       chipInterrupted,
	"skipped":         chipSkipped,
	"neutral":         chipSkipped,
	"stale":           chipSkipped,
	"action_required": chipWaiting,
	"in_progress":     chipRunning,
	"queued":          chipRunning,
	"requested":       chipRunning,
	"waiting":         chipWaiting,
	"pending":         chipRunning,
}

func outcomeChip(outcome string) chipView {
	if c, ok := outcomeChips[outcome]; ok {
		return c
	}
	return chipUnknown
}

func releaseChip(state string) chipView {
	switch state {
	case store.ReleaseStatePublished:
		return chipSucceeded
	case store.ReleaseStateFailed:
		return chipFailed
	case store.ReleaseStateInProgress:
		return chipRunning
	}
	return chipUnknown
}

type publicationView struct {
	RunID   string
	Attempt int
	Event   string
	Title   string
	Outcome string
	Chip    chipView
	Started timeView
	Updated timeView
	URL     string
}

func newPublication(a store.PublicationAttempt) publicationView {
	v := publicationView{
		RunID:   strconv.FormatInt(a.RunID, 10),
		Attempt: a.Attempt,
		Event:   a.Event,
		Title:   a.DisplayTitle,
		Outcome: a.Status,
		Updated: newTime(a.UpdatedAt),
		URL:     a.URL,
	}
	if a.StartedAt != nil {
		v.Started = newTime(*a.StartedAt)
	} else {
		v.Started = newTime(a.CreatedAt)
	}
	if a.Completed() {
		v.Outcome = a.Conclusion
	}
	if v.Outcome == "" {
		v.Outcome = "unknown"
	}
	v.Chip = outcomeChip(v.Outcome)
	return v
}

func newPublications(in []store.PublicationAttempt) []publicationView {
	out := make([]publicationView, 0, len(in))
	for _, a := range in {
		out = append(out, newPublication(a))
	}
	return out
}

type releaseVersionView struct {
	Key            string
	Tag            string
	State          string
	Label          string
	Chip           chipView
	Recovered      bool
	Prerelease     bool
	Draft          bool
	URL            string
	Published      timeView
	Latest         timeView
	FailedAttempts int
	Attempts       []publicationView
}

func releaseLabel(state string) string {
	switch state {
	case store.ReleaseStatePublished:
		return "published"
	case store.ReleaseStateFailed:
		return "failed"
	case store.ReleaseStateInProgress:
		return "in progress"
	}
	return "unresolved"
}

func newReleaseVersion(r store.ReleaseVersion) releaseVersionView {
	v := releaseVersionView{
		Key:            "release:" + r.Tag,
		Tag:            r.Tag,
		State:          r.State,
		Label:          releaseLabel(r.State),
		Recovered:      r.Recovered,
		Latest:         newTime(r.LatestAt),
		FailedAttempts: r.FailedAttempts,
		Attempts:       newPublications(r.Attempts),
	}
	if v.State == "" {
		v.State = store.ReleaseStateUnknown
	}
	v.Chip = releaseChip(v.State)
	if r.Release != nil {
		v.Prerelease, v.Draft, v.URL = r.Release.Prerelease, r.Release.Draft, r.Release.URL
		v.Published = newTimePtr(r.Release.PublishedAt)
	}
	return v
}

type releaseStatView struct {
	Key         string
	Label       string
	Count       int
	Detail      int
	DetailLabel string
	Note        string
}

func releaseStats(c store.ReleaseCounts) []releaseStatView {
	return []releaseStatView{
		{Key: "versions", Label: "Versions", Count: c.Versions, Note: "counted separately from tasks"},
		{Key: "published", Label: "Published", Count: c.Published, Detail: c.Recovered, DetailLabel: "recovered after a failed attempt"},
		{Key: "failed", Label: "Failed", Count: c.Failed, Note: "no release published"},
		{Key: "in_progress", Label: "In progress", Count: c.InProgress, Note: "publication still running"},
		{Key: "unknown", Label: "Unresolved", Count: c.Unknown, Note: "outcome not confirmed"},
		{Key: "attempts", Label: "Attempts", Count: c.Attempts, Detail: c.FailedAttempts, DetailLabel: "failed"},
	}
}

type releasesView struct {
	State        string
	Measured     bool
	Stats        []releaseStatView
	Observed     timeView
	LastComplete timeView
	Releases     sourceCoverageView
	Attempts     sourceCoverageView
	Assignment   string
	HistoryStart timeView
	Expired      int
	Counts       store.ReleaseCounts
	Versions     []releaseVersionView
	Unassigned   []publicationView
}

func newReleases(o *store.ReleaseOutcomes, limit int) releasesView {
	v := releasesView{
		State:    releaseDataState(o),
		Releases: newSourceCoverage(store.SourceCoverage{}),
		Attempts: newSourceCoverage(store.SourceCoverage{}),
	}
	v.Measured = v.State != ReleaseDataUnavailable
	if o == nil {
		return v
	}
	v.Observed = newTime(o.ObservedAt)
	v.LastComplete = newTimePtr(staleSince(o.Coverage))
	v.Releases = newSourceCoverage(o.Coverage.Releases)
	v.Attempts = newSourceCoverage(o.Coverage.Attempts)
	v.Assignment = o.Assignment
	v.HistoryStart = newTimePtr(o.Coverage.HistoryStart)
	v.Expired = o.Coverage.ExpiredAttempts
	v.Counts = o.Counts
	if v.Measured {
		v.Stats = releaseStats(o.Counts)
	}
	for _, r := range limited(o.Versions, limit) {
		v.Versions = append(v.Versions, newReleaseVersion(r))
	}
	v.Unassigned = newPublications(limited(o.Unassigned, limit))
	return v
}
