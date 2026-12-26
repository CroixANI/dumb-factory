package store

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	ReleaseWorkflowPath = ".github/workflows/release.yml"
	releaseTitlePrefix  = "Release | "
)

const (
	ReleaseStatePublished  = "published"
	ReleaseStateFailed     = "failed"
	ReleaseStateEscalated  = "escalated"
	ReleaseStateInProgress = "in_progress"
	ReleaseStateUnknown    = "unknown"
)

const (
	conclusionSuccess  = "success"
	conclusionFailure  = "failure"
	conclusionTimedOut = "timed_out"
	conclusionSkipped  = "skipped"
)

var releaseTagSyntax = regexp.MustCompile(`^release/[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

type ReleaseCounts struct {
	Versions       int  `json:"versions"`
	Published      int  `json:"published"`
	Failed         int  `json:"failed"`
	Escalated      *int `json:"escalated"`
	InProgress     int  `json:"in_progress"`
	Unknown        int  `json:"unknown"`
	Recovered      int  `json:"recovered"`
	Attempts       int  `json:"attempts"`
	FailedAttempts int  `json:"failed_attempts"`
	Unassigned     int  `json:"unassigned"`
	Ignored        int  `json:"ignored"`
}

type ReleaseMilestone struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url"`
}

type ReleasePullRequest struct {
	Number   int       `json:"number"`
	URL      string    `json:"url"`
	MergedAt time.Time `json:"merged_at"`
}

type ReleaseVersion struct {
	Tag            string               `json:"tag"`
	State          string               `json:"state"`
	Release        *ReleaseRecord       `json:"release,omitempty"`
	Recovered      bool                 `json:"recovered,omitempty"`
	FailedAttempts int                  `json:"failed_attempts"`
	Attempts       []PublicationAttempt `json:"attempts"`
	LatestAt       time.Time            `json:"latest_at"`

	Milestone        *ReleaseMilestone    `json:"milestone"`
	PullRequests     []ReleasePullRequest `json:"pull_requests"`
	EscalationReason string               `json:"escalation_reason,omitempty"`
}

type ReleaseOutcomes struct {
	Repository string               `json:"repository,omitempty"`
	ObservedAt time.Time            `json:"observed_at"`
	Coverage   ReleaseCoverage      `json:"coverage"`
	Assignment string               `json:"assignment"`
	Counts     ReleaseCounts        `json:"counts"`
	Versions   []ReleaseVersion     `json:"versions"`
	Unassigned []PublicationAttempt `json:"unassigned"`
}

func ReleaseTagOf(a PublicationAttempt) (string, bool) {
	if !releaseWorkflow(a.WorkflowPath) {
		return "", false
	}
	title, structured := strings.CutPrefix(a.DisplayTitle, releaseTitlePrefix)
	switch a.Event {
	case "milestone":
		if !structured {
			return "", false
		}
		return leadingReleaseTag(title)
	case "push":
		tag, ok := validReleaseTag(a.HeadBranch)
		if !ok || (structured && title != tag) {
			return "", false
		}
		return tag, true
	}
	return "", false
}

func releaseWorkflow(path string) bool {
	return path == ReleaseWorkflowPath || strings.HasPrefix(path, ReleaseWorkflowPath+"@")
}

func validReleaseTag(tag string) (string, bool) {
	if releaseTagSyntax.MatchString(tag) {
		return tag, true
	}
	return "", false
}

func ReconcileReleases(o ReleaseObservation) ReleaseOutcomes {
	o = cloneReleaseObservation(o)
	out := ReleaseOutcomes{
		Repository: o.Repository,
		ObservedAt: o.ObservedAt,
		Coverage:   o.Coverage,
		Assignment: CoverageComplete,
		Versions:   []ReleaseVersion{},
		Unassigned: []PublicationAttempt{},
	}
	if o.Coverage.Escalations.CompleteAt != nil {
		out.Counts.Escalated = new(int)
	}
	byTag := map[string]*ReleaseVersion{}
	version := func(tag string) *ReleaseVersion {
		v := byTag[tag]
		if v == nil {
			v = &ReleaseVersion{Tag: tag, Attempts: []PublicationAttempt{}}
			byTag[tag] = v
		}
		return v
	}
	for _, r := range o.Releases {
		v := version(r.Tag)
		if preferRelease(r, v.Release) {
			rel := r
			v.Release = &rel
		}
	}
	attempts, _ := unionAttempts(nil, o.Attempts)
	for _, a := range attempts {
		tag, ok := ReleaseTagOf(a)
		switch {
		case ok:
			v := version(tag)
			v.Attempts = append(v.Attempts, a)
		case a.Completed() && a.Conclusion == conclusionSkipped:
			out.Counts.Ignored++
		default:
			out.Unassigned = append(out.Unassigned, a)
		}
	}
	sortReleaseAttempts(out.Unassigned)
	if len(out.Unassigned) > 0 {
		out.Assignment = CoveragePartial
	}
	conclusive := lookupConclusive(o.Coverage)
	o.Milestones, _, _ = normalizeMilestones(o.Milestones)
	o.Escalations, _ = normalizeEscalations(o.Escalations)
	milestoneOf, escalationsOf := milestonesByTag(o.Milestones), o.escalationsByTag()
	for tag := range escalationsOf {
		version(tag)
	}
	for _, v := range byTag {
		if m, ok := milestoneOf[v.Tag]; ok {
			v.Milestone = &ReleaseMilestone{Number: m.Number, Title: m.Title, URL: m.URL}
			v.PullRequests = m.PullRequests
		}
		sortReleaseAttempts(v.Attempts)
		settleVersion(v, escalationsOf[v.Tag], conclusive)
		out.Versions = append(out.Versions, *v)
		out.Counts.add(*v)
	}
	out.Counts.Unassigned = len(out.Unassigned)
	sort.Slice(out.Versions, func(i, j int) bool {
		a, b := out.Versions[i], out.Versions[j]
		if !a.LatestAt.Equal(b.LatestAt) {
			return a.LatestAt.After(b.LatestAt)
		}
		return a.Tag < b.Tag
	})
	return out
}

func reconcileOutcomes(o ReleaseObservation) *ReleaseOutcomes {
	out := ReconcileReleases(o)
	return &out
}

func (c *ReleaseCounts) add(v ReleaseVersion) {
	c.Versions++
	switch v.State {
	case ReleaseStatePublished:
		c.Published++
	case ReleaseStateFailed:
		c.Failed++
	case ReleaseStateEscalated:
		if c.Escalated != nil {
			*c.Escalated++
		}
	case ReleaseStateInProgress:
		c.InProgress++
	default:
		c.Unknown++
	}
	if v.Recovered {
		c.Recovered++
	}
	c.Attempts += len(v.Attempts)
	c.FailedAttempts += v.FailedAttempts
}

func publishedRelease(r *ReleaseRecord) bool {
	return r != nil && !r.Draft && r.PublishedAt != nil
}

func preferRelease(r ReleaseRecord, current *ReleaseRecord) bool {
	if current == nil {
		return true
	}
	if publishedRelease(&r) != publishedRelease(current) {
		return publishedRelease(&r)
	}
	if publishedRelease(&r) && !r.PublishedAt.Equal(*current.PublishedAt) {
		return r.PublishedAt.Before(*current.PublishedAt)
	}
	return r.ID < current.ID
}

func lookupConclusive(c ReleaseCoverage) bool {
	if c.Releases.State != CoverageComplete {
		return false
	}
	return c.Attempts.State == CoverageComplete || c.Attempts.State == CoveragePartial
}

func failedAttempt(a PublicationAttempt) bool {
	return a.Completed() && (a.Conclusion == conclusionFailure || a.Conclusion == conclusionTimedOut)
}

func relevantAttempt(a PublicationAttempt) bool {
	return !a.Completed() || a.Conclusion == conclusionSuccess || failedAttempt(a)
}

func attemptStart(a PublicationAttempt) time.Time {
	if a.StartedAt != nil && !a.StartedAt.IsZero() {
		return *a.StartedAt
	}
	return a.CreatedAt
}

func sortReleaseAttempts(list []PublicationAttempt) {
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.RunID != b.RunID {
			if !a.CreatedAt.Equal(b.CreatedAt) {
				return a.CreatedAt.Before(b.CreatedAt)
			}
			return a.RunID < b.RunID
		}
		if a.Attempt != b.Attempt {
			return a.Attempt < b.Attempt
		}
		return attemptStart(a).Before(attemptStart(b))
	})
}

func laterAttempt(a, b PublicationAttempt) bool {
	sa, sb := attemptStart(a), attemptStart(b)
	if !sa.Equal(sb) {
		return sa.After(sb)
	}
	return attemptKeyLess(b.Key(), a.Key())
}

func settleVersion(v *ReleaseVersion, escalations []ReleaseEscalation, conclusive bool) {
	var latest *PublicationAttempt
	for i := range v.Attempts {
		a := v.Attempts[i]
		if failedAttempt(a) {
			v.FailedAttempts++
		}
		v.LatestAt = laterTime(v.LatestAt, attemptStart(a))
		if relevantAttempt(a) && (latest == nil || laterAttempt(a, *latest)) {
			latest = &v.Attempts[i]
		}
	}
	if v.Release != nil {
		v.LatestAt = laterTime(v.LatestAt, v.Release.CreatedAt)
	}
	lasting := slices.DeleteFunc(slices.Clone(escalations), func(e ReleaseEscalation) bool { return e.endedBy(latest) })
	switch {
	case publishedRelease(v.Release):
		v.State = ReleaseStatePublished
		v.LatestAt = laterTime(v.LatestAt, *v.Release.PublishedAt)
		v.Recovered = failedBefore(v.Attempts, *v.Release.PublishedAt)
	case latest != nil && !latest.Completed():
		v.State = ReleaseStateInProgress
	case len(lasting) > 0:
		v.State, v.EscalationReason = ReleaseStateEscalated, lasting[0].description()
		for _, e := range lasting {
			v.LatestAt = laterTime(v.LatestAt, e.At)
		}
	case latest == nil:
		v.State = ReleaseStateUnknown
	case failedAttempt(*latest) && conclusive:
		v.State = ReleaseStateFailed
	default:
		v.State = ReleaseStateUnknown
	}
}

func failedBefore(attempts []PublicationAttempt, publishedAt time.Time) bool {
	for _, a := range attempts {
		if failedAttempt(a) && !a.UpdatedAt.After(publishedAt) {
			return true
		}
	}
	return false
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
