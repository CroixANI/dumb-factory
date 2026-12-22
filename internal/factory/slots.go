package factory

import "sync"

type slotClaims struct {
	mu     sync.Mutex
	issues map[int]int
	busy   []bool
	idle   bool
}

func (s *slotClaims) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.issues)
}

func (s *slotClaims) free() int { return len(s.busy) - 1 - s.count() }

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
	if s.idle || s.issues[issue] != 0 {
		return 0
	}
	for i := 1; i < len(s.busy); i++ {
		if !s.busy[i] {
			return i
		}
	}
	return 0
}

func (s *slotClaims) reserve(issue, slot int) {
	s.issues[issue] = slot
	s.busy[slot] = true
}

func (s *slotClaims) release(issue, slot int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.issues, issue)
	s.busy[slot] = false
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
