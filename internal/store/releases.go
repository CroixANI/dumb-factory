package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	ReleasesFileName       = "releases.json"
	ReleaseSchemaVersion   = 1
	MaxReleaseRecords      = 1000
	MaxPublicationAttempts = 2000
	MaxDisplayTitleBytes   = 256
	githubLinkPrefix       = "https://github.com/"
)

const (
	CoverageUnknown     = "unknown"
	CoverageComplete    = "complete"
	CoveragePartial     = "partial"
	CoverageUnavailable = "unavailable"
)

const (
	CoverageReasonForbidden   = "forbidden"
	CoverageReasonNotFound    = "not_found"
	CoverageReasonRateLimited = "rate_limited"
	CoverageReasonIncomplete  = "incomplete"
	CoverageReasonRetention   = "retention"
	CoverageReasonLimit       = "limit"
	CoverageReasonError       = "error"
)

type ReleaseRecord struct {
	ID          int64      `json:"id"`
	Tag         string     `json:"tag"`
	Draft       bool       `json:"draft"`
	Prerelease  bool       `json:"prerelease"`
	CreatedAt   time.Time  `json:"created_at"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	URL         string     `json:"url,omitempty"`
}

type PublicationAttempt struct {
	RunID        int64      `json:"run_id"`
	Attempt      int        `json:"attempt"`
	WorkflowID   int64      `json:"workflow_id"`
	WorkflowPath string     `json:"workflow_path,omitempty"`
	DisplayTitle string     `json:"display_title,omitempty"`
	Event        string     `json:"event"`
	HeadBranch   string     `json:"head_branch,omitempty"`
	HeadSHA      string     `json:"head_sha,omitempty"`
	Status       string     `json:"status"`
	Conclusion   string     `json:"conclusion,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
	URL          string     `json:"url,omitempty"`
}

func (a PublicationAttempt) Completed() bool { return a.Status == "completed" }

type AttemptKey struct {
	RunID   int64
	Attempt int
}

func (a PublicationAttempt) Key() AttemptKey { return AttemptKey{RunID: a.RunID, Attempt: a.Attempt} }

type SourceCoverage struct {
	State      string     `json:"state"`
	Reason     string     `json:"reason,omitempty"`
	CheckedAt  *time.Time `json:"checked_at,omitempty"`
	CompleteAt *time.Time `json:"complete_at,omitempty"`
}

type ReleaseCoverage struct {
	Releases        SourceCoverage `json:"releases"`
	Attempts        SourceCoverage `json:"attempts"`
	Milestones      SourceCoverage `json:"milestones"`
	PullRequests    SourceCoverage `json:"pull_requests"`
	Escalations     SourceCoverage `json:"escalations"`
	HistoryStart    *time.Time     `json:"history_start,omitempty"`
	ExpiredAttempts int            `json:"expired_attempts,omitempty"`
}

type ReleaseObservation struct {
	SchemaVersion int                  `json:"schema_version"`
	Repository    string               `json:"repository,omitempty"`
	ObservedAt    time.Time            `json:"observed_at"`
	Releases      []ReleaseRecord      `json:"releases"`
	Attempts      []PublicationAttempt `json:"attempts"`
	Milestones    []MilestoneRecord    `json:"milestones"`
	Escalations   []ReleaseEscalation  `json:"escalations"`
	Coverage      ReleaseCoverage      `json:"coverage"`
}

func (o ReleaseObservation) Attempt(k AttemptKey) (PublicationAttempt, bool) {
	i := sort.Search(len(o.Attempts), func(i int) bool { return !attemptKeyLess(o.Attempts[i].Key(), k) })
	if i < len(o.Attempts) && o.Attempts[i].Key() == k {
		return clonePublicationAttempt(o.Attempts[i]), true
	}
	return PublicationAttempt{}, false
}

func (s *Store) ReleasesPath() string { return filepath.Join(s.dir, ReleasesFileName) }

func (s *Store) WriteReleases(o ReleaseObservation) error {
	data, err := json.MarshalIndent(cloneReleaseObservation(o), "", "  ")
	if err != nil {
		return fmt.Errorf("encode release observations: %w", err)
	}
	return WriteFileAtomic(s.ReleasesPath(), append(data, '\n'))
}

func (s *Store) ReadReleases() (*ReleaseObservation, error) {
	data, err := os.ReadFile(s.ReleasesPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read release observations: %w", err)
	}
	var o ReleaseObservation
	if err := json.Unmarshal(data, &o); err != nil {
		return nil, fmt.Errorf("decode release observations: %w", err)
	}
	if o.SchemaVersion > ReleaseSchemaVersion {
		return nil, fmt.Errorf("release observations: unsupported schema version %d", o.SchemaVersion)
	}
	o = cloneReleaseObservation(o)
	o.SchemaVersion = ReleaseSchemaVersion
	o.Releases, _ = normalizeReleases(o.Releases)
	o.Attempts, _ = unionAttempts(nil, o.Attempts)
	o.Coverage.Releases = mergeCoverage(SourceCoverage{}, o.Coverage.Releases)
	o.Coverage.Attempts = mergeCoverage(SourceCoverage{}, o.Coverage.Attempts)
	milestones, gap, limited := normalizeMilestones(o.Milestones)
	o.Milestones = milestones
	if gap != "" && o.Coverage.Milestones.State == CoverageComplete {
		o.Coverage.Milestones.State, o.Coverage.Milestones.Reason = CoveragePartial, gap
	}
	o.Coverage.Milestones = mergeCoverage(SourceCoverage{}, o.Coverage.Milestones)
	escalations, escalationsLimited := normalizeEscalations(o.Escalations)
	o.Escalations = escalations
	o.Coverage.Escalations = mergeCoverage(SourceCoverage{}, limitedCoverage(o.Coverage.Escalations, escalationsLimited))
	o.Coverage.Milestones = o.milestoneCoverage()
	o.Coverage.PullRequests = mergeCoverage(SourceCoverage{}, o.pullRequestCoverage(o.Coverage.PullRequests, limited))
	o.Coverage.ExpiredAttempts = max(o.Coverage.ExpiredAttempts, 0)
	o.Coverage.HistoryStart = historyStart(o.Attempts)
	return &o, nil
}

func mergeReleaseObservation(prev *ReleaseObservation, next ReleaseObservation) ReleaseObservation {
	if prev == nil {
		prev = &ReleaseObservation{}
	}
	out := ReleaseObservation{
		SchemaVersion: ReleaseSchemaVersion,
		Repository:    next.Repository,
		ObservedAt:    next.ObservedAt.UTC(),
	}
	if out.Repository == "" {
		out.Repository = prev.Repository
	}
	releasesLimited := false
	out.Coverage.Releases = mergeCoverage(prev.Coverage.Releases, next.Coverage.Releases)
	if next.Coverage.Releases.State == CoverageComplete {
		out.Releases, releasesLimited = normalizeReleases(next.Releases)
	} else {
		out.Releases, _ = normalizeReleases(prev.Releases)
	}
	if releasesLimited {
		out.Coverage.Releases.State, out.Coverage.Releases.Reason = CoveragePartial, CoverageReasonLimit
	}
	attempts, attemptsLimited := unionAttempts(prev.Attempts, next.Attempts)
	out.Attempts = attempts
	out.Coverage.Attempts = mergeCoverage(prev.Coverage.Attempts, next.Coverage.Attempts)
	out.Coverage.ExpiredAttempts = max(next.Coverage.ExpiredAttempts, 0)
	if next.Coverage.Attempts.State == "" || next.Coverage.Attempts.State == CoverageUnknown ||
		next.Coverage.Attempts.State == CoverageUnavailable {
		out.Coverage.ExpiredAttempts = max(prev.Coverage.ExpiredAttempts, out.Coverage.ExpiredAttempts)
	}
	out.Coverage.HistoryStart = historyStart(out.Attempts)
	switch {
	case attemptsLimited:
		out.Coverage.Attempts.State, out.Coverage.Attempts.Reason = CoveragePartial, CoverageReasonLimit
	case out.Coverage.Attempts.State == CoverageComplete && retentionGap(out):
		out.Coverage.Attempts.State, out.Coverage.Attempts.Reason = CoveragePartial, CoverageReasonRetention
	}
	pullRequestsLimited := mergeMilestones(prev, next, &out)
	mergeEscalations(prev, next, &out)
	out.Coverage.Milestones = out.milestoneCoverage()
	out.Coverage.PullRequests = mergeCoverage(prev.Coverage.PullRequests, out.pullRequestCoverage(next.Coverage.PullRequests, pullRequestsLimited))
	return out
}

func mergeCoverage(prev, next SourceCoverage) SourceCoverage {
	out := SourceCoverage{State: next.State, Reason: next.Reason, CheckedAt: utcPtr(next.CheckedAt)}
	if !knownCoverage(out.State) {
		out.State, out.Reason = CoverageUnknown, ""
	}
	if out.State == CoverageComplete {
		out.Reason = ""
	} else if !knownReason(out.Reason) {
		out.Reason = CoverageReasonError
	}
	if out.State == CoverageUnknown {
		out.Reason = ""
	}
	out.CompleteAt = utcPtr(prev.CompleteAt)
	if next.CompleteAt != nil && (out.CompleteAt == nil || next.CompleteAt.After(*out.CompleteAt)) {
		out.CompleteAt = utcPtr(next.CompleteAt)
	}
	if out.State == CoverageComplete && out.CheckedAt != nil {
		out.CompleteAt = utcPtr(out.CheckedAt)
	}
	return out
}

func knownCoverage(state string) bool {
	switch state {
	case CoverageUnknown, CoverageComplete, CoveragePartial, CoverageUnavailable:
		return true
	}
	return false
}

func knownReason(reason string) bool {
	switch reason {
	case CoverageReasonForbidden, CoverageReasonNotFound, CoverageReasonRateLimited, CoverageReasonIncomplete,
		CoverageReasonRetention, CoverageReasonLimit, CoverageReasonError:
		return true
	}
	return false
}

func retentionGap(o ReleaseObservation) bool {
	if o.Coverage.ExpiredAttempts > 0 {
		return true
	}
	for _, r := range o.Releases {
		if r.Draft || r.PublishedAt == nil {
			continue
		}
		if o.Coverage.HistoryStart == nil || r.PublishedAt.Before(*o.Coverage.HistoryStart) {
			return true
		}
	}
	return false
}

func historyStart(attempts []PublicationAttempt) *time.Time {
	var start *time.Time
	for _, a := range attempts {
		if start == nil || a.CreatedAt.Before(*start) {
			t := a.CreatedAt
			start = &t
		}
	}
	return start
}

func normalizeReleases(in []ReleaseRecord) ([]ReleaseRecord, bool) {
	byID := make(map[int64]ReleaseRecord, len(in))
	for _, r := range in {
		r = cloneReleaseRecord(r)
		if r.ID <= 0 || r.Tag == "" || r.CreatedAt.IsZero() {
			continue
		}
		byID[r.ID] = r
	}
	out := make([]ReleaseRecord, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	limited := len(out) > MaxReleaseRecords
	if limited {
		out = out[:MaxReleaseRecords]
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, limited
}

func unionAttempts(prev, next []PublicationAttempt) ([]PublicationAttempt, bool) {
	byKey := make(map[AttemptKey]PublicationAttempt, len(prev)+len(next))
	for _, list := range [][]PublicationAttempt{prev, next} {
		for _, a := range list {
			a = clonePublicationAttempt(a)
			if a.RunID <= 0 || a.Attempt <= 0 || a.WorkflowID <= 0 || a.Status == "" || a.CreatedAt.IsZero() {
				continue
			}
			if old, ok := byKey[a.Key()]; ok && a.UpdatedAt.Before(old.UpdatedAt) {
				continue
			}
			byKey[a.Key()] = a
		}
	}
	out := make([]PublicationAttempt, 0, len(byKey))
	for _, a := range byKey {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return attemptKeyLess(out[j].Key(), out[i].Key())
	})
	limited := len(out) > MaxPublicationAttempts
	if limited {
		out = out[:MaxPublicationAttempts]
	}
	sort.Slice(out, func(i, j int) bool { return attemptKeyLess(out[i].Key(), out[j].Key()) })
	return out, limited
}

func attemptKeyLess(a, b AttemptKey) bool {
	if a.RunID != b.RunID {
		return a.RunID < b.RunID
	}
	return a.Attempt < b.Attempt
}

func cloneReleaseRecord(r ReleaseRecord) ReleaseRecord {
	r.CreatedAt = r.CreatedAt.UTC()
	r.PublishedAt = utcPtr(r.PublishedAt)
	r.URL = SafeLink(r.URL)
	return r
}

func clonePublicationAttempt(a PublicationAttempt) PublicationAttempt {
	a.CreatedAt = a.CreatedAt.UTC()
	a.UpdatedAt = a.UpdatedAt.UTC()
	a.StartedAt = utcPtr(a.StartedAt)
	a.DisplayTitle = truncateUTF8(a.DisplayTitle, MaxDisplayTitleBytes)
	a.URL = SafeLink(a.URL)
	return a
}

func SafeLink(link string) string {
	if strings.HasPrefix(link, githubLinkPrefix) {
		return link
	}
	return ""
}

func cloneSourceCoverage(c SourceCoverage) SourceCoverage {
	c.CheckedAt = utcPtr(c.CheckedAt)
	c.CompleteAt = utcPtr(c.CompleteAt)
	return c
}

func cloneReleaseObservation(o ReleaseObservation) ReleaseObservation {
	o.ObservedAt = o.ObservedAt.UTC()
	if o.Releases != nil {
		releases := make([]ReleaseRecord, len(o.Releases))
		for i, r := range o.Releases {
			releases[i] = cloneReleaseRecord(r)
		}
		o.Releases = releases
	}
	if o.Attempts != nil {
		attempts := make([]PublicationAttempt, len(o.Attempts))
		for i, a := range o.Attempts {
			attempts[i] = clonePublicationAttempt(a)
		}
		o.Attempts = attempts
	}
	if o.Milestones != nil {
		milestones := make([]MilestoneRecord, len(o.Milestones))
		for i, m := range o.Milestones {
			milestones[i] = cloneMilestoneRecord(m)
		}
		o.Milestones = milestones
	}
	if o.Escalations != nil {
		escalations := make([]ReleaseEscalation, len(o.Escalations))
		for i, e := range o.Escalations {
			escalations[i] = cloneReleaseEscalation(e)
		}
		o.Escalations = escalations
	}
	o.Coverage.Releases = cloneSourceCoverage(o.Coverage.Releases)
	o.Coverage.Attempts = cloneSourceCoverage(o.Coverage.Attempts)
	o.Coverage.Milestones = cloneSourceCoverage(o.Coverage.Milestones)
	o.Coverage.PullRequests = cloneSourceCoverage(o.Coverage.PullRequests)
	o.Coverage.Escalations = cloneSourceCoverage(o.Coverage.Escalations)
	o.Coverage.HistoryStart = utcPtr(o.Coverage.HistoryStart)
	return o
}
