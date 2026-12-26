package store

import (
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	MaxReleaseMilestones     = 1000
	MaxMilestonePullRequests = 1000
	MaxMilestoneTitleBytes   = 1024
)

const (
	milestoneOpen   = "open"
	milestoneClosed = "closed"
)

type MilestoneRecord struct {
	Number       int                  `json:"number"`
	Title        string               `json:"title"`
	State        string               `json:"state"`
	OpenIssues   int                  `json:"open_issues"`
	ClosedIssues int                  `json:"closed_issues"`
	ClosedAt     *time.Time           `json:"closed_at,omitempty"`
	URL          string               `json:"url,omitempty"`
	PullRequests []ReleasePullRequest `json:"pull_requests"`
}

func (m MilestoneRecord) SameContent(other MilestoneRecord) bool {
	if m.Number != other.Number || m.State != other.State || m.OpenIssues != other.OpenIssues ||
		m.ClosedIssues != other.ClosedIssues {
		return false
	}
	if m.ClosedAt == nil || other.ClosedAt == nil {
		return m.ClosedAt == other.ClosedAt
	}
	return m.ClosedAt.Equal(*other.ClosedAt)
}

func (m MilestoneRecord) valid() bool {
	return m.Number > 0 && (m.State == milestoneOpen || m.State == milestoneClosed) && m.OpenIssues >= 0 && m.ClosedIssues >= 0
}

func (m MilestoneRecord) OpenRelease() bool {
	_, tagged := leadingReleaseTag(m.Title)
	return tagged && m.State == milestoneOpen
}

func (o ReleaseObservation) MilestonesToRead(next ReleaseObservation) []MilestoneRecord {
	return mergeReleaseObservation(&o, next).unreadMilestones()
}

func (o ReleaseObservation) unreadMilestones() []MilestoneRecord {
	versions := map[string]bool{}
	for _, r := range o.Releases {
		versions[r.Tag] = true
	}
	for _, a := range o.Attempts {
		if tag, ok := ReleaseTagOf(a); ok {
			versions[tag] = true
		}
	}
	for tag := range o.escalationsByTag() {
		versions[tag] = true
	}
	var out []MilestoneRecord
	for tag, m := range milestonesByTag(o.Milestones) {
		if versions[tag] && m.PullRequests == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

func leadingReleaseTag(title string) (string, bool) {
	fields := strings.Fields(title)
	if len(fields) == 0 || !strings.HasPrefix(title, fields[0]) {
		return "", false
	}
	return validReleaseTag(fields[0])
}

func milestonesByTag(list []MilestoneRecord) map[string]MilestoneRecord {
	byTag := make(map[string]MilestoneRecord, len(list))
	ambiguous := map[string]bool{}
	for _, m := range list {
		tag, ok := leadingReleaseTag(m.Title)
		if !ok {
			continue
		}
		if _, taken := byTag[tag]; taken {
			ambiguous[tag] = true
		}
		byTag[tag] = m
	}
	for tag := range ambiguous {
		delete(byTag, tag)
	}
	return byTag
}

func mergeMilestones(prev *ReleaseObservation, next ReleaseObservation, out *ReleaseObservation) bool {
	listing := next.Coverage.Milestones
	limited := false
	if listing.State == CoverageComplete {
		var gap string
		out.Milestones, gap, limited = normalizeMilestones(next.Milestones)
		keepPullRequests(out.Milestones, prev.Milestones)
		if gap != "" {
			listing.State, listing.Reason = CoveragePartial, gap
		}
	} else {
		out.Milestones, _, _ = normalizeMilestones(prev.Milestones)
	}
	out.Coverage.Milestones = mergeCoverage(prev.Coverage.Milestones, listing)
	return limited
}

func keepPullRequests(milestones, previous []MilestoneRecord) {
	byNumber := make(map[int]MilestoneRecord, len(previous))
	for _, m := range previous {
		byNumber[m.Number] = m
	}
	for i, m := range milestones {
		if old, ok := byNumber[m.Number]; ok && m.PullRequests == nil && m.SameContent(old) {
			milestones[i].PullRequests, _ = normalizePullRequests(old.PullRequests)
		}
	}
}

func (o ReleaseObservation) pullRequestCoverage(c SourceCoverage, limited bool) SourceCoverage {
	if c.State != CoverageComplete {
		return c
	}
	listing := o.Coverage.Milestones
	switch {
	case limited:
		c.State, c.Reason = CoveragePartial, CoverageReasonLimit
	case listing.State != CoverageComplete:
		c.State, c.Reason = CoveragePartial, listing.Reason
	case o.Coverage.Releases.CompleteAt == nil, len(o.unreadMilestones()) > 0:
		c.State, c.Reason = CoveragePartial, CoverageReasonIncomplete
	}
	return c
}

func normalizeMilestones(in []MilestoneRecord) ([]MilestoneRecord, string, bool) {
	byNumber := make(map[int]MilestoneRecord, len(in))
	unresolved := map[string]bool{}
	gap, pullRequestsLimited := "", false
	for _, m := range in {
		m = cloneMilestoneRecord(m)
		tag, ok := leadingReleaseTag(m.Title)
		if !ok {
			continue
		}
		if !m.valid() {
			unresolved[tag], gap = true, CoverageReasonIncomplete
			continue
		}
		var limited bool
		m.PullRequests, limited = normalizePullRequests(m.PullRequests)
		pullRequestsLimited = pullRequestsLimited || limited
		byNumber[m.Number] = m
	}
	out := make([]MilestoneRecord, 0, len(byNumber))
	for _, m := range byNumber {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	if n := len(out) - MaxReleaseMilestones; n > 0 {
		for _, m := range out[:n] {
			tag, _ := leadingReleaseTag(m.Title)
			unresolved[tag] = true
		}
		out, gap = out[n:], CoverageReasonLimit
	}
	out = slices.DeleteFunc(out, func(m MilestoneRecord) bool {
		tag, _ := leadingReleaseTag(m.Title)
		return unresolved[tag]
	})
	return out, gap, pullRequestsLimited
}

func normalizePullRequests(in []ReleasePullRequest) ([]ReleasePullRequest, bool) {
	if len(in) > MaxMilestonePullRequests {
		return nil, true
	}
	seen := make(map[int]bool, len(in))
	for _, p := range in {
		if p.Number <= 0 || p.MergedAt.IsZero() || seen[p.Number] {
			return nil, false
		}
		seen[p.Number] = true
	}
	out := clonePullRequests(in)
	sort.Slice(out, func(i, j int) bool {
		if !out[i].MergedAt.Equal(out[j].MergedAt) {
			return out[i].MergedAt.Before(out[j].MergedAt)
		}
		return out[i].Number < out[j].Number
	})
	return out, false
}

func cloneMilestoneRecord(m MilestoneRecord) MilestoneRecord {
	m.Title = truncateUTF8(m.Title, MaxMilestoneTitleBytes)
	m.ClosedAt = utcPtr(m.ClosedAt)
	m.URL = SafeLink(m.URL)
	m.PullRequests = clonePullRequests(m.PullRequests)
	return m
}

func clonePullRequests(in []ReleasePullRequest) []ReleasePullRequest {
	if in == nil {
		return nil
	}
	out := make([]ReleasePullRequest, len(in))
	for i, p := range in {
		p.MergedAt = p.MergedAt.UTC()
		p.URL = SafeLink(p.URL)
		out[i] = p
	}
	return out
}
