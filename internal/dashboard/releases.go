package dashboard

import (
	"cmp"
	"slices"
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
	chipUnknown     = chipView{Class: "unknown", Glyph: "?"}
)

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
	PRsCollected   bool
	PRCount        int
	PRs            []int
	MorePRs        int
	Milestone      *releaseMilestoneView
	FromMerge      string
	Escalation     string
	Attempts       int
	FailedAttempts int
	LatestRun      string

	ReleaseRead  bool
	AttemptsRead bool
}

type releaseMilestoneView struct {
	Number int
	Title  string
}

const shownPullRequests = 5

func latestRunURL(attempts []store.PublicationAttempt) string {
	if len(attempts) == 0 {
		return ""
	}
	return store.SafeLink(slices.MaxFunc(attempts, compareAttemptStarts).URL)
}

func compareAttemptStarts(a, b store.PublicationAttempt) int {
	if order := attemptStart(a).Compare(attemptStart(b)); order != 0 {
		return order
	}
	if order := cmp.Compare(a.RunID, b.RunID); order != 0 {
		return order
	}
	return cmp.Compare(a.Attempt, b.Attempt)
}

func attemptStart(a store.PublicationAttempt) time.Time {
	if a.StartedAt != nil && !a.StartedAt.IsZero() {
		return *a.StartedAt
	}
	return a.CreatedAt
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
		return "released"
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
		PRsCollected:   r.PullRequests != nil,
		PRCount:        len(r.PullRequests),
		FromMerge:      timeFromFirstMerge(r),
		Escalation:     r.EscalationReason,
		Attempts:       len(r.Attempts),
		FailedAttempts: r.FailedAttempts,
		LatestRun:      latestRunURL(r.Attempts),
		ReleaseRead:    r.Release != nil || sourceRead(c.Releases),
		AttemptsRead:   len(r.Attempts) > 0 || sourceRead(c.Attempts),
	}
	for _, p := range limited(r.PullRequests, shownPullRequests) {
		v.PRs = append(v.PRs, p.Number)
	}
	v.MorePRs = v.PRCount - len(v.PRs)
	if m := r.Milestone; m != nil {
		v.Milestone = &releaseMilestoneView{Number: m.Number, Title: m.Title}
	}
	if v.State == "" {
		v.State = store.ReleaseStateUnknown
	}
	v.Chip = releaseChip(v.State)
	if r.Release != nil {
		v.Prerelease, v.Draft, v.URL = r.Release.Prerelease, r.Release.Draft, store.SafeLink(r.Release.URL)
		v.Published = newTimePtr(r.Release.PublishedAt)
	}
	return v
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

type unassignedView struct {
	Count int
	URL   string
}

type releasesView struct {
	Distribution distributionView
	Recent       *recentReleasesView
	State        string
	Observed     panel.Time
	LastComplete panel.Time
	Total        int
	Versions     []releaseVersionView
	Unassigned   *unassignedView

	AttemptsPartial bool
}

func attemptsPartlyRead(o *store.ReleaseOutcomes) bool {
	att := o.Coverage.Attempts
	if att.State == store.CoveragePartial {
		return true
	}
	stored := o.Counts.Attempts > 0 || len(o.Unassigned) > 0
	return att.State != store.CoverageComplete && att.CompleteAt == nil && stored
}

func newReleases(o *store.ReleaseOutcomes, limit int) releasesView {
	v := releasesView{
		Distribution: newReleaseDistribution(o),
		State:        releaseDataState(o),
	}
	if o == nil {
		return v
	}
	v.Observed = panel.NewTime(o.ObservedAt)
	v.LastComplete = newTimePtr(staleSince(o.Coverage))
	v.Total = o.Counts.Versions
	v.AttemptsPartial = attemptsPartlyRead(o)
	for _, r := range limited(o.Versions, limit) {
		v.Versions = append(v.Versions, newReleaseVersion(r, o.Coverage))
	}
	if n := len(o.Unassigned); n > 0 {
		v.Unassigned = &unassignedView{Count: n, URL: latestRunURL(o.Unassigned)}
	}
	return v
}
