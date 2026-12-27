package dashboard

import (
	"strconv"
	"time"

	"dumb-factory/internal/panel"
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
	Checked  panel.Time
	Complete panel.Time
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
	chipEscalated   = chipView{Class: "escalated", Glyph: "↑"}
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
	case store.ReleaseStateEscalated:
		return chipEscalated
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
	Started panel.Time
	Updated panel.Time
	URL     string
}

func newPublication(a store.PublicationAttempt) publicationView {
	v := publicationView{
		RunID:   strconv.FormatInt(a.RunID, 10),
		Attempt: a.Attempt,
		Event:   a.Event,
		Title:   a.DisplayTitle,
		Outcome: a.Status,
		Updated: panel.NewTime(a.UpdatedAt),
		URL:     a.URL,
	}
	if a.StartedAt != nil {
		v.Started = panel.NewTime(*a.StartedAt)
	} else {
		v.Started = panel.NewTime(a.CreatedAt)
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
	Published      panel.Time
	Latest         panel.Time
	FailedAttempts int
	Attempts       []publicationView
	Facts          releaseFactsView

	ReleaseRead  bool
	AttemptsRead bool
}

type releasePRView struct {
	Number int
	URL    string
}

type releaseMilestoneView struct {
	Number int
	Title  string
	URL    string
}

type releaseFactsView struct {
	PRsCollected bool
	PRs          []releasePRView
	Milestone    *releaseMilestoneView
	FromMerge    string
	Escalation   string
	Uncollected  []string
}

func newReleaseFacts(r store.ReleaseVersion) releaseFactsView {
	v := releaseFactsView{PRsCollected: r.PullRequests != nil, FromMerge: timeFromFirstMerge(r)}
	for _, p := range r.PullRequests {
		v.PRs = append(v.PRs, releasePRView{Number: p.Number, URL: store.SafeLink(p.URL)})
	}
	if m := r.Milestone; m != nil {
		v.Milestone = &releaseMilestoneView{Number: m.Number, Title: m.Title, URL: store.SafeLink(m.URL)}
	}
	if !v.PRsCollected {
		v.Uncollected = append(v.Uncollected, "0 PRs merged")
	}
	if v.Milestone == nil {
		v.Uncollected = append(v.Uncollected, "milestone 0")
	}
	if !v.PRsCollected {
		v.Uncollected = append(v.Uncollected, "0m from first merge")
	}
	if r.State == store.ReleaseStateEscalated {
		v.Escalation = r.EscalationReason
		if v.Escalation == "" {
			v.Uncollected = append(v.Uncollected, "no escalation reason")
		}
	}
	return v
}

func publishedAt(r store.ReleaseVersion) (time.Time, bool) {
	if r.Release == nil || r.Release.Draft || r.Release.PublishedAt == nil {
		return time.Time{}, false
	}
	return *r.Release.PublishedAt, true
}

func timeFromFirstMerge(r store.ReleaseVersion) string {
	published, ok := publishedAt(r)
	if !ok || len(r.PullRequests) == 0 {
		return ""
	}
	var first time.Time
	for _, p := range r.PullRequests {
		if p.MergedAt.IsZero() {
			return ""
		}
		if first.IsZero() || p.MergedAt.Before(first) {
			first = p.MergedAt
		}
	}
	span := published.Sub(first)
	if span < 0 {
		return ""
	}
	return compactSpan(span)
}

func compactSpan(d time.Duration) string {
	if d < time.Minute {
		return formatDuration(d.Milliseconds())
	}
	minutes := int(d.Round(time.Minute) / time.Minute)
	days, hours, minutes := minutes/(24*60), minutes/60%24, minutes%60
	switch {
	case days > 0:
		return strconv.Itoa(days) + "d " + strconv.Itoa(hours) + "h"
	case hours > 0:
		return strconv.Itoa(hours) + "h " + strconv.Itoa(minutes) + "m"
	}
	return strconv.Itoa(minutes) + "m"
}

func releaseLabel(state string) string {
	switch state {
	case store.ReleaseStatePublished:
		return "published"
	case store.ReleaseStateFailed:
		return "failed"
	case store.ReleaseStateEscalated:
		return "escalated"
	case store.ReleaseStateInProgress:
		return "in progress"
	}
	return "unresolved"
}

func sourceRead(c store.SourceCoverage) bool {
	return c.CompleteAt != nil || c.State == store.CoverageComplete || c.State == store.CoveragePartial
}

func newReleaseVersion(r store.ReleaseVersion, c store.ReleaseCoverage) releaseVersionView {
	v := releaseVersionView{
		Key:            "release:" + r.Tag,
		Tag:            r.Tag,
		State:          r.State,
		Label:          releaseLabel(r.State),
		Recovered:      r.Recovered,
		Latest:         panel.NewTime(r.LatestAt),
		FailedAttempts: r.FailedAttempts,
		Attempts:       newPublications(r.Attempts),
		Facts:          newReleaseFacts(r),
		ReleaseRead:    r.Release != nil || sourceRead(c.Releases),
		AttemptsRead:   len(r.Attempts) > 0 || sourceRead(c.Attempts),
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
	NoData      bool
}

func releaseStats(c store.ReleaseCounts) []releaseStatView {
	escalated := releaseStatView{Key: "escalated", Label: "Escalated", Note: "handed to a human", NoData: c.Escalated == nil}
	if c.Escalated != nil {
		escalated.Count = *c.Escalated
	}
	return []releaseStatView{
		{Key: "versions", Label: "Versions", Count: c.Versions, Note: "counted separately from tasks"},
		{Key: "published", Label: "Published", Count: c.Published, Detail: c.Recovered, DetailLabel: "recovered after a failed attempt"},
		{Key: "failed", Label: "Failed", Count: c.Failed, Note: "no release published"},
		escalated,
		{Key: "in_progress", Label: "In progress", Count: c.InProgress, Note: "publication still running"},
		{Key: "unknown", Label: "Unresolved", Count: c.Unknown, Note: "outcome not confirmed"},
		{Key: "attempts", Label: "Attempts", Count: c.Attempts, Detail: c.FailedAttempts, DetailLabel: "failed"},
	}
}

const recentReleaseWindow = 7 * 24 * time.Hour

type recentReleasesView struct {
	Count int
	Until panel.Time
}

func recentReleases(o *store.ReleaseOutcomes, now time.Time) *recentReleasesView {
	if now.IsZero() || releaseDataState(o) != ReleaseDataCurrent || len(o.Versions) < o.Counts.Versions {
		return nil
	}
	v := &recentReleasesView{Until: panel.NewTime(now)}
	for _, r := range o.Versions {
		if at, ok := publishedAt(r); ok && !at.After(now) && at.After(now.Add(-recentReleaseWindow)) {
			v.Count++
		}
	}
	return v
}

func newReleaseDistribution(o *store.ReleaseOutcomes) distributionView {
	d := distributionView{
		ID:    "release-distribution",
		Label: "Release outcomes",
		Note:  "One entry per version. Retries add attempts, not releases.",
		Empty: "No release versions yet. Outcomes appear here after the first release attempt.",
	}
	state := releaseDataState(o)
	if state == ReleaseDataUnavailable {
		d.Unavailable = true
		return d
	}
	c := o.Counts
	d.Total, d.Unit = c.Versions, plural(c.Versions, "release", "releases")
	d.Stale, d.CompleteAt = state == ReleaseDataStale, newTimePtr(staleSince(o.Coverage))
	d.add("released", "released", releaseChip(store.ReleaseStatePublished), c.Published)
	d.add("failed", "failed", releaseChip(store.ReleaseStateFailed), c.Failed)
	escalated := 0
	if c.Escalated != nil {
		escalated = *c.Escalated
	}
	d.add("escalated", "escalated", releaseChip(store.ReleaseStateEscalated), escalated)
	d.Outcomes[len(d.Outcomes)-1].NoData = c.Escalated == nil
	d.add("in_progress", releaseLabel(store.ReleaseStateInProgress), releaseChip(store.ReleaseStateInProgress), c.InProgress)
	if c.Unknown > 0 {
		d.add("unresolved", releaseLabel(store.ReleaseStateUnknown), releaseChip(store.ReleaseStateUnknown), c.Unknown)
	}
	return d
}

type releasesView struct {
	Distribution distributionView
	Recent       *recentReleasesView
	State        string
	Measured     bool
	Stats        []releaseStatView
	Observed     panel.Time
	LastComplete panel.Time
	Releases     sourceCoverageView
	Attempts     sourceCoverageView
	Assignment   string
	HistoryStart panel.Time
	Expired      int
	Counts       store.ReleaseCounts
	Versions     []releaseVersionView
	Unassigned   []publicationView
}

func newReleases(o *store.ReleaseOutcomes, limit int) releasesView {
	v := releasesView{
		Distribution: newReleaseDistribution(o),
		State:        releaseDataState(o),
		Releases:     newSourceCoverage(store.SourceCoverage{}),
		Attempts:     newSourceCoverage(store.SourceCoverage{}),
	}
	v.Measured = v.State != ReleaseDataUnavailable
	if o == nil {
		return v
	}
	v.Observed = panel.NewTime(o.ObservedAt)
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
		v.Versions = append(v.Versions, newReleaseVersion(r, o.Coverage))
	}
	v.Unassigned = newPublications(limited(o.Unassigned, limit))
	return v
}
