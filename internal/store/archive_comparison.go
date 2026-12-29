package store

import (
	"regexp"
	"slices"
)

const (
	ArchiveComparisonMatch       = "match"
	ArchiveComparisonMismatch    = "mismatch"
	ArchiveComparisonUnsupported = "unsupported"
	ArchiveComparisonInvalid     = "invalid"
	ArchiveComparisonUnavailable = "unavailable"
	ArchiveComparisonSkipped     = "skipped"

	MaxArchiveComparisonReasons = 8
	maxArchiveComparisonCount   = 1 << 20
)

var (
	archiveComparisonReason = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	archiveComparisonSHA    = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

const maxArchiveComparisonReasonBytes = 40

type ArchiveComparison struct {
	Outcome         string   `json:"outcome"`
	MilestoneNumber int      `json:"milestone_number,omitempty"`
	FeatureNumber   int      `json:"feature_number,omitempty"`
	BaseSHA         string   `json:"base_sha,omitempty"`
	ArchiveSHA      string   `json:"archive_sha,omitempty"`
	Resumed         bool     `json:"resumed,omitempty"`
	Differences     int      `json:"differences,omitempty"`
	Missing         int      `json:"missing,omitempty"`
	Unexpected      int      `json:"unexpected,omitempty"`
	Content         int      `json:"content,omitempty"`
	Mode            int      `json:"mode,omitempty"`
	Reasons         []string `json:"reasons,omitempty"`
}

func validArchiveComparisonOutcome(outcome string) bool {
	switch outcome {
	case ArchiveComparisonMatch, ArchiveComparisonMismatch, ArchiveComparisonUnsupported,
		ArchiveComparisonInvalid, ArchiveComparisonUnavailable, ArchiveComparisonSkipped:
		return true
	}
	return false
}

func NormalizeArchiveComparison(c ArchiveComparison) (ArchiveComparison, bool) {
	if !validArchiveComparisonOutcome(c.Outcome) || c.MilestoneNumber < 0 || c.FeatureNumber < 0 ||
		c.MilestoneNumber > 0 && c.FeatureNumber > 0 {
		return ArchiveComparison{}, false
	}
	for _, count := range []int{c.Differences, c.Missing, c.Unexpected, c.Content, c.Mode} {
		if count < 0 || count > maxArchiveComparisonCount {
			return ArchiveComparison{}, false
		}
	}
	if !consistentArchiveCounts(c) {
		return ArchiveComparison{}, false
	}
	if !archiveComparisonSHA.MatchString(c.BaseSHA) {
		c.BaseSHA = ""
	}
	if !archiveComparisonSHA.MatchString(c.ArchiveSHA) {
		c.ArchiveSHA = ""
	}
	reasons := make([]string, 0, len(c.Reasons))
	for _, reason := range c.Reasons {
		if len(reason) <= maxArchiveComparisonReasonBytes && archiveComparisonReason.MatchString(reason) {
			reasons = append(reasons, reason)
		}
	}
	slices.Sort(reasons)
	reasons = slices.Compact(reasons)
	if len(reasons) > MaxArchiveComparisonReasons {
		reasons = reasons[:MaxArchiveComparisonReasons]
	}
	c.Reasons = nil
	if len(reasons) > 0 {
		c.Reasons = reasons
	}
	return c, true
}

func consistentArchiveCounts(c ArchiveComparison) bool {
	switch c.Outcome {
	case ArchiveComparisonMatch:
		return c.Differences == 0 && c.Missing == 0 && c.Unexpected == 0 && c.Content == 0 && c.Mode == 0
	case ArchiveComparisonMismatch:
		return c.Differences > 0 && c.Missing+c.Unexpected <= c.Differences &&
			c.Content <= c.Differences && c.Mode <= c.Differences
	}
	return c.Differences == 0 && c.Missing == 0 && c.Unexpected == 0 && c.Content == 0 && c.Mode == 0
}

func keepArchiveComparison(prev, next *ArchiveComparison) *ArchiveComparison {
	if prev != nil {
		return cloneArchiveComparison(prev)
	}
	if next == nil {
		return nil
	}
	normalized, ok := NormalizeArchiveComparison(*next)
	if !ok {
		return nil
	}
	return &normalized
}

func cloneArchiveComparison(c *ArchiveComparison) *ArchiveComparison {
	if c == nil {
		return nil
	}
	clone := *c
	clone.Reasons = slices.Clone(c.Reasons)
	return &clone
}
