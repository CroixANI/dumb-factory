package scheduling

import (
	"cmp"
	"slices"
)

const FeatureLabel = "type:feature"

type Decision uint8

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

func Rank[T any](candidates []T, number func(T) int) {
	slices.SortFunc(candidates, func(a, b T) int {
		return cmp.Compare(number(a), number(b))
	})
}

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
