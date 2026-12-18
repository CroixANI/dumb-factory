// Package scheduling defines the policy for choosing the next issue to work on.
package scheduling

import (
	"cmp"
	"slices"
)

// FeatureLabel identifies a parent tracking issue.
const FeatureLabel = "type:feature"

// Decision is the outcome of an issue eligibility check.
type Decision uint8

// Decisions indicate whether to proceed or why to skip a candidate.
const (
	Proceed Decision = iota
	Excluded
	ParentFeature
	MissingRequiredLabel
	IncompleteBlockers
	Blocked
	Unverified
	ClosedOrMerged
)

// Rank sorts candidates in place by ascending issue number.
func Rank[T any](candidates []T, number func(T) int) {
	slices.SortFunc(candidates, func(a, b T) int {
		return cmp.Compare(number(a), number(b))
	})
}

// BeforeBlockers checks the facts available before reading blockers.
func BeforeBlockers(excluded, feature, meetsLabelRequirement bool) Decision {
	switch {
	case excluded:
		return Excluded
	case feature:
		return ParentFeature
	case !meetsLabelRequirement:
		return MissingRequiredLabel
	default:
		return Proceed
	}
}

// AfterBlockers checks whether the blocker read allows selection to continue.
func AfterBlockers(complete, blocked bool) Decision {
	switch {
	case !complete:
		return IncompleteBlockers
	case blocked:
		return Blocked
	default:
		return Proceed
	}
}

// AfterVerification checks fresh state and requires a new reopen event after a merge.
func AfterVerification(verified, open bool, count, previous int, merged bool) Decision {
	switch {
	case !verified:
		return Unverified
	case !open || (merged && count <= previous):
		return ClosedOrMerged
	default:
		return Proceed
	}
}
