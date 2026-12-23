package factory

import "sync"

type claimOwner struct {
	issue      int
	runID      uint64
	generation uint64
}

type issueClaim struct {
	owner       claimOwner
	slot        int
	reopenCount int
	public      bool
}

type slotClaims struct {
	nextRunID uint64
	mu        sync.Mutex
	issues    map[int]issueClaim
	busy      []bool
	idle      bool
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
	for i := 1; i < len(s.busy); i++ {
		if !s.busy[i] {
			return i
		}
	}
	return 0
}

func (s *slotClaims) reserve(issue, slot, reopenCount int, public bool) claimOwner {
	s.nextRunID++
	owner := claimOwner{issue: issue, runID: s.nextRunID}
	s.issues[issue] = issueClaim{owner: owner, slot: slot, reopenCount: reopenCount, public: public}
	s.busy[slot] = true
	return owner
}

func (s *slotClaims) transferToPending(owner claimOwner) (claimOwner, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[owner.issue]
	if !ok || claim.owner != owner || claim.slot == 0 {
		return claimOwner{}, false
	}
	s.busy[claim.slot] = false
	claim.slot = 0
	claim.owner.generation++
	s.issues[owner.issue] = claim
	return claim.owner, true
}

func (s *slotClaims) retire(owner claimOwner) (issueClaim, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[owner.issue]
	if !ok || claim.owner != owner {
		return issueClaim{}, false
	}
	if claim.slot != 0 {
		s.busy[claim.slot] = false
	}
	delete(s.issues, owner.issue)
	return claim, true
}

func (s *slotClaims) startIdle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.issues) != 0 {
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
