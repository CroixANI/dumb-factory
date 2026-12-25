package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	ReviewsFileName       = "reviews.json"
	ReviewSchemaVersion   = 1
	MaxReviewedPRs        = 1000
	MaxHumanReviewCommits = 256
)

type HumanReview struct {
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type PRReviewObservation struct {
	PRURL        string         `json:"pr_url"`
	PR           int            `json:"pr"`
	HeadSHA      string         `json:"head_sha,omitempty"`
	Coverage     SourceCoverage `json:"coverage"`
	HumanReviews []HumanReview  `json:"human_reviews,omitempty"`
	Automated    int            `json:"automated"`
	Unverified   int            `json:"unverified"`
}

func (p PRReviewObservation) HumanReviewAt(commit string) (time.Time, bool) {
	commit = strings.ToLower(strings.TrimSpace(commit))
	if commit == "" || p.Coverage.CompleteAt == nil {
		return time.Time{}, false
	}
	var earliest time.Time
	for _, h := range p.HumanReviews {
		if h.CommitID == commit && !h.SubmittedAt.IsZero() && (earliest.IsZero() || h.SubmittedAt.Before(earliest)) {
			earliest = h.SubmittedAt.UTC()
		}
	}
	return earliest, !earliest.IsZero()
}

func (p PRReviewObservation) CurrentHumanReview() (time.Time, bool) {
	return p.HumanReviewAt(p.HeadSHA)
}

type ReviewObservation struct {
	SchemaVersion int                   `json:"schema_version"`
	Repository    string                `json:"repository,omitempty"`
	HumanLogins   []string              `json:"human_logins"`
	ObservedAt    time.Time             `json:"observed_at"`
	PRs           []PRReviewObservation `json:"prs"`
}

func (o ReviewObservation) PR(prURL string) (PRReviewObservation, bool) {
	key := canonicalPRURL(prURL)
	for _, p := range o.PRs {
		if p.PRURL == key {
			return clonePRReviewObservation(p), true
		}
	}
	return PRReviewObservation{}, false
}

type ReviewTarget struct {
	PRURL    string
	PR       int
	ClosedAt *time.Time
}

func NormalizeLogins(in []string) []string {
	out := make([]string, 0, len(in))
	for _, l := range in {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func (s *Store) ReviewsPath() string { return filepath.Join(s.dir, ReviewsFileName) }

func (s *Store) WriteReviews(o ReviewObservation) error {
	data, err := json.MarshalIndent(cloneReviewObservation(o), "", "  ")
	if err != nil {
		return fmt.Errorf("encode review observations: %w", err)
	}
	return WriteFileAtomic(s.ReviewsPath(), append(data, '\n'))
}

func (s *Store) ReadReviews() (*ReviewObservation, error) {
	data, err := os.ReadFile(s.ReviewsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read review observations: %w", err)
	}
	var o ReviewObservation
	if err := json.Unmarshal(data, &o); err != nil {
		return nil, fmt.Errorf("decode review observations: %w", err)
	}
	if o.SchemaVersion > ReviewSchemaVersion {
		return nil, fmt.Errorf("review observations: unsupported schema version %d", o.SchemaVersion)
	}
	merged := mergeReviewObservation(nil, o)
	merged.ObservedAt = o.ObservedAt.UTC()
	return &merged, nil
}

func mergeReviewObservation(prev *ReviewObservation, next ReviewObservation) ReviewObservation {
	logins := NormalizeLogins(next.HumanLogins)
	if prev != nil && !slices.Equal(prev.HumanLogins, logins) {
		prev = nil
	}
	out := ReviewObservation{
		SchemaVersion: ReviewSchemaVersion,
		Repository:    normalizedRepo(next.Repository),
		HumanLogins:   logins,
		ObservedAt:    next.ObservedAt.UTC(),
	}
	byPR := map[string]PRReviewObservation{}
	if prev != nil {
		if out.Repository == "" {
			out.Repository = prev.Repository
		}
		for _, p := range prev.PRs {
			if p, ok := normalizePRReview(p); ok {
				byPR[p.PRURL] = p
			}
		}
	}
	for _, p := range next.PRs {
		p, ok := normalizePRReview(p)
		if !ok {
			continue
		}
		byPR[p.PRURL] = mergePRReview(byPR[p.PRURL], p)
	}
	out.PRs = make([]PRReviewObservation, 0, len(byPR))
	for _, p := range byPR {
		out.PRs = append(out.PRs, p)
	}
	sort.Slice(out.PRs, func(i, j int) bool {
		a, b := checkedAt(out.PRs[i]), checkedAt(out.PRs[j])
		if !a.Equal(b) {
			return a.After(b)
		}
		return out.PRs[i].PRURL < out.PRs[j].PRURL
	})
	if len(out.PRs) > MaxReviewedPRs {
		out.PRs = out.PRs[:MaxReviewedPRs]
	}
	sort.Slice(out.PRs, func(i, j int) bool { return out.PRs[i].PRURL < out.PRs[j].PRURL })
	return out
}

func checkedAt(p PRReviewObservation) time.Time {
	if p.Coverage.CheckedAt == nil {
		return time.Time{}
	}
	return *p.Coverage.CheckedAt
}

func mergePRReview(prev, next PRReviewObservation) PRReviewObservation {
	coverage := mergeCoverage(prev.Coverage, next.Coverage)
	if coverage.State == CoverageComplete {
		next.Coverage = coverage
		return next
	}
	prev.PRURL, prev.PR = next.PRURL, next.PR
	prev.Coverage = coverage
	return prev
}

func normalizePRReview(p PRReviewObservation) (PRReviewObservation, bool) {
	p = clonePRReviewObservation(p)
	p.PRURL = canonicalPRURL(p.PRURL)
	p.PR = PRNumber(p.PRURL)
	if p.PR <= 0 || !strings.HasPrefix(p.PRURL, githubLinkPrefix) {
		return PRReviewObservation{}, false
	}
	p.HeadSHA = strings.ToLower(strings.TrimSpace(p.HeadSHA))
	p.Automated, p.Unverified = max(p.Automated, 0), max(p.Unverified, 0)
	p.HumanReviews = earliestHumanReviews(p.HumanReviews)
	return p, true
}

func earliestHumanReviews(in []HumanReview) []HumanReview {
	byCommit := map[string]time.Time{}
	for _, h := range in {
		commit := strings.ToLower(strings.TrimSpace(h.CommitID))
		if commit == "" || h.SubmittedAt.IsZero() {
			continue
		}
		at := h.SubmittedAt.UTC()
		if old, ok := byCommit[commit]; !ok || at.Before(old) {
			byCommit[commit] = at
		}
	}
	if len(byCommit) == 0 {
		return nil
	}
	out := make([]HumanReview, 0, len(byCommit))
	for commit, at := range byCommit {
		out = append(out, HumanReview{CommitID: commit, SubmittedAt: at})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].SubmittedAt.Equal(out[j].SubmittedAt) {
			return out[i].SubmittedAt.Before(out[j].SubmittedAt)
		}
		return out[i].CommitID < out[j].CommitID
	})
	if len(out) > MaxHumanReviewCommits {
		out = out[len(out)-MaxHumanReviewCommits:]
	}
	return out
}

func clonePRReviewObservation(p PRReviewObservation) PRReviewObservation {
	p.Coverage = cloneSourceCoverage(p.Coverage)
	p.HumanReviews = slices.Clone(p.HumanReviews)
	for i := range p.HumanReviews {
		p.HumanReviews[i].SubmittedAt = p.HumanReviews[i].SubmittedAt.UTC()
	}
	return p
}

func cloneReviewObservation(o ReviewObservation) ReviewObservation {
	o.ObservedAt = o.ObservedAt.UTC()
	o.HumanLogins = slices.Clone(o.HumanLogins)
	if o.PRs != nil {
		prs := make([]PRReviewObservation, len(o.PRs))
		for i, p := range o.PRs {
			prs[i] = clonePRReviewObservation(p)
		}
		o.PRs = prs
	}
	return o
}

func reviewTargets(runs map[string]*runState, repository string) []ReviewTarget {
	byPR := map[string]*ReviewTarget{}
	active := map[string]time.Time{}
	for _, rs := range runs {
		r := &rs.sum
		if repository != "" && r.Repository != "" && normalizedRepo(r.Repository) != repository {
			continue
		}
		for _, pr := range runPRs(r) {
			t := byPR[pr]
			if t == nil {
				t = &ReviewTarget{PRURL: pr, PR: PRNumber(pr)}
				byPR[pr] = t
			}
			if at, ok := prClosedAt(r, pr); ok && (t.ClosedAt == nil || at.After(*t.ClosedAt)) {
				t.ClosedAt = &at
			}
			if r.UpdatedAt.After(active[pr]) {
				active[pr] = r.UpdatedAt
			}
		}
	}
	out := make([]ReviewTarget, 0, len(byPR))
	for _, t := range byPR {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := active[out[i].PRURL], active[out[j].PRURL]
		if !a.Equal(b) {
			return a.After(b)
		}
		return out[i].PRURL < out[j].PRURL
	})
	if len(out) > MaxReviewedPRs {
		out = out[:MaxReviewedPRs]
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PRURL < out[j].PRURL })
	return out
}

func runPRs(r *RunSummary) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		pr := canonicalPRURL(raw)
		if PRNumber(pr) > 0 && strings.HasPrefix(pr, githubLinkPrefix) && !seen[pr] {
			seen[pr] = true
			out = append(out, pr)
		}
	}
	add(r.PRURL)
	for _, m := range r.DeliveryMilestones {
		add(m.PRURL)
	}
	return out
}

func prClosedAt(r *RunSummary, pr string) (time.Time, bool) {
	for _, e := range []*DeliveryEvidence{r.Delivery, r.PRClosure} {
		if e != nil && !e.At.IsZero() && (e.Kind == DeliveryMerged || e.Kind == DeliveryClosed) &&
			canonicalPRURL(e.PRURL) == pr {
			return e.At.UTC(), true
		}
	}
	for i := len(r.DeliveryMilestones) - 1; i >= 0; i-- {
		if m := r.DeliveryMilestones[i]; terminalMilestone(m.Kind) && canonicalPRURL(m.PRURL) == pr {
			return m.Time.UTC(), true
		}
	}
	return time.Time{}, false
}
