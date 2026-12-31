package factory

import (
	"context"
	"sync"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

type claimOwner struct {
	issue      int
	runID      uint64
	generation uint64
}

type issueClaim struct {
	watch       readypr.WatchState
	pr          readypr.Identity
	owner       claimOwner
	slot        int
	reopenCount int
	public      bool
	quarantined bool
	held        bool
}

type slotClaims struct {
	freeSlots      freeSlots
	launchFailures launchFailures
	stopDispatch   func(error)
	keepSlots      bool
	nextRunID      uint64
	mu             sync.Mutex
	issues         map[int]issueClaim
	busy           []bool
	idle           bool
}

func newSlotClaims(slots int) *slotClaims {
	return &slotClaims{issues: make(map[int]issueClaim), busy: make([]bool, slots+1)}
}

func (s *slotClaims) active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var count int
	for _, occupied := range s.busy {
		if occupied {
			count++
		}
	}
	return count
}

func (s *slotClaims) drained() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.issues) == 0
}

func (s *slotClaims) free() int { return len(s.busy) - 1 - s.active() }

func (s *slotClaims) excluded() map[int]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exclude := make(map[int]bool, len(s.issues))
	for n := range s.issues {
		exclude[n] = true
	}
	return exclude
}

func (s *slotClaims) available(issue int) int {
	if _, claimed := s.issues[issue]; s.idle || claimed {
		return 0
	}
	return s.freeSlot()
}

func (s *slotClaims) freeSlot() int {
	for i := 1; i < len(s.busy); i++ {
		if !s.busy[i] {
			return i
		}
	}
	return 0
}

func (s *slotClaims) reserveNew(ctx context.Context, issue github.Issue, capacity prCapacity) (int, claimOwner) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot := s.available(issue.Number)
	if slot == 0 || ctx.Err() != nil || s.launchFailures.dispatchStopped() {
		return 0, claimOwner{}
	}
	if capacity.limit > 0 {
		prs, reservations := capacity.count(s.issues)
		if prs+reservations >= capacity.limit {
			return 0, claimOwner{}
		}
	}
	return slot, s.reserve(issue.Number, slot, issue.ReopenCount, issue.PublicApprovalRequired, readypr.Identity{})
}

func (s *slotClaims) reserve(issue, slot, reopenCount int, public bool, pr readypr.Identity) claimOwner {
	s.nextRunID++
	owner := claimOwner{issue: issue, runID: s.nextRunID}
	claim := issueClaim{owner: owner, slot: slot, reopenCount: reopenCount, public: public, pr: pr}
	if slot == 0 {
		claim.watch = readypr.WatchUnknown
	}
	s.issues[issue] = claim
	s.reportFreeSlots()
	if slot > 0 {
		s.busy[slot] = true
	}
	return owner
}

func (s *slotClaims) reservePending(ctx context.Context, issue github.Issue, pr readypr.Identity) (claimOwner, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, claimed := s.issues[issue.Number]; claimed || ctx.Err() != nil {
		return claimOwner{}, false
	}
	return s.reserve(issue.Number, 0, issue.ReopenCount, issue.PublicApprovalRequired, pr), true
}

func (s *slotClaims) setHeld(owner claimOwner, held bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if claim, ok := s.issues[owner.issue]; ok && claim.owner == owner {
		claim.held = held
		s.issues[owner.issue] = claim
	}
}

func (s *slotClaims) working() bool {
	for _, claim := range s.issues {
		if !s.keepSlots || !claim.held || claim.slot != 0 {
			return true
		}
	}
	return false
}

func (s *slotClaims) acceptReady(owner claimOwner, pr readypr.Identity) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[owner.issue]
	if !ok || claim.owner != owner || claim.slot == 0 || claim.quarantined || pr.Number <= 0 || pr.Repo == "" || (claim.pr.Number != 0 && claim.pr != pr) {
		return false
	}
	for issue, other := range s.issues {
		if issue != owner.issue && other.pr == pr {
			return false
		}
	}
	claim.pr = pr
	s.issues[owner.issue] = claim
	return true
}

func (s *slotClaims) slotOf(owner claimOwner) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if claim, ok := s.issues[owner.issue]; ok && claim.owner == owner {
		return claim.slot
	}
	return 0
}

func (s *slotClaims) assignSlot(ctx context.Context, pending claimOwner) (int, claimOwner) {
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[pending.issue]
	slot := s.freeSlot()
	if ctx.Err() != nil || !ok || claim.owner != pending || claim.slot != 0 || slot == 0 {
		return 0, claimOwner{}
	}
	claim.slot = slot
	claim.owner.generation++
	s.busy[slot] = true
	s.issues[pending.issue] = claim
	return slot, claim.owner
}

func (s *slotClaims) transferToPending(owner claimOwner, pr readypr.Identity) (claimOwner, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[owner.issue]
	if !ok || claim.owner != owner || claim.slot == 0 || claim.quarantined {
		return claimOwner{}, false
	}
	s.busy[claim.slot] = false
	claim.pr = pr
	claim.slot = 0
	if claim.watch == readypr.Unwatched {
		claim.watch = readypr.WatchUnknown
	}
	claim.owner.generation++
	s.issues[owner.issue] = claim
	return claim.owner, true
}

func (s *slotClaims) retainSlot(owner claimOwner, pr readypr.Identity) (claimOwner, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[owner.issue]
	if !ok || claim.owner != owner || claim.slot == 0 || claim.quarantined {
		return claimOwner{}, false
	}
	claim.pr = pr
	claim.owner.generation++
	s.issues[owner.issue] = claim
	return claim.owner, true
}

func (s *slotClaims) quarantine(owner claimOwner, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[owner.issue]
	if !ok || claim.owner != owner || claim.slot == 0 || claim.quarantined {
		return
	}
	claim.quarantined = true
	s.issues[owner.issue] = claim
	s.stopDispatch(err)
}

func (s *slotClaims) retire(owner claimOwner, merged bool) (issueClaim, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[owner.issue]
	if !ok || claim.owner != owner {
		return issueClaim{}, false
	}
	if claim.slot != 0 && !claim.quarantined {
		s.busy[claim.slot] = false
	}
	delete(s.issues, owner.issue)
	if merged {
		delete(s.freeSlots.capacity.open, claim.pr)
	}
	s.reportFreeSlots()
	return claim, true
}

func (s *slotClaims) startIdle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle || s.working() {
		return false
	}
	s.idle = true
	return true
}

func (s *slotClaims) endIdle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idle = false
}

func (s *slotClaims) canResume() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.available(0) != 0
}
