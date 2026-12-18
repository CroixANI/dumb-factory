package scheduling

import (
	"slices"
	"testing"
)

func TestBeforeBlockers(t *testing.T) {
	tests := []struct {
		name              string
		excluded, feature bool
		meetsLabel        bool
		want              Decision
	}{
		{"exclusion wins over feature and label", true, true, false, Excluded},
		{"feature wins over label", false, true, false, ParentFeature},
		{"matching feature is still skipped", false, true, true, ParentFeature},
		{"missing label", false, false, false, MissingRequiredLabel},
		{"eligible candidate", false, false, true, Proceed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := BeforeBlockers(tc.excluded, tc.feature, tc.meetsLabel); got != tc.want {
				t.Errorf("BeforeBlockers() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAfterBlockers(t *testing.T) {
	tests := []struct {
		name              string
		complete, blocked bool
		want              Decision
	}{
		{"unknown blockers", false, false, IncompleteBlockers},
		{"incomplete data wins over known blockers", false, true, IncompleteBlockers},
		{"known blockers", true, true, Blocked},
		{"no blockers", true, false, Proceed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := AfterBlockers(tc.complete, tc.blocked); got != tc.want {
				t.Errorf("AfterBlockers() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAfterVerification(t *testing.T) {
	tests := []struct {
		name            string
		verified, open  bool
		count, previous int
		merged          bool
		want            Decision
	}{
		{"verification failed", false, false, 0, 0, true, Unverified},
		{"closed after new reopen", true, false, 2, 1, true, ClosedOrMerged},
		{"closure delayed after merge", true, true, 1, 1, true, ClosedOrMerged},
		{"count went backward", true, true, 0, 1, true, ClosedOrMerged},
		{"reopened after merge", true, true, 2, 1, true, Proceed},
		{"open with no observed merge", true, true, 0, 0, false, Proceed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := AfterVerification(tc.verified, tc.open, tc.count, tc.previous, tc.merged); got != tc.want {
				t.Errorf("AfterVerification() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRank(t *testing.T) {
	numbers := []int{20, 1, 11, 3, 7}
	Rank(numbers, func(number int) int { return number })
	if want := []int{1, 3, 7, 11, 20}; !slices.Equal(numbers, want) {
		t.Errorf("Rank() = %v, want %v", numbers, want)
	}
}
