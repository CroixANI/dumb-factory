package factory

import (
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

type prCapacity struct {
	limit int
	open  map[readypr.Identity]bool
}

func newPRCapacity(limit int, prs []github.OpenPRClaim) prCapacity {
	c := prCapacity{limit: limit}
	if limit > 0 {
		c.open = make(map[readypr.Identity]bool, len(prs))
		for _, pr := range prs {
			c.open[readypr.Identify(pr.Repo, pr.Number)] = true
		}
	}
	return c
}

func (c prCapacity) count(claims map[int]issueClaim) (prs, reservations int) {
	local := make(map[readypr.Identity]bool)
	for _, claim := range claims {
		switch {
		case claim.pr.Number == 0:
			reservations++
		case !c.open[claim.pr]:
			local[claim.pr] = true
		}
	}
	return len(c.open) + len(local), reservations
}

func (s *slotClaims) published(owner claimOwner, url string) {
	repo, number, err := github.ParsePRURL(url)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.issues[owner.issue]
	if ok && claim.owner == owner && claim.pr.Number == 0 {
		claim.pr = readypr.Identify(repo, number)
		s.issues[owner.issue] = claim
		s.reportFreeSlots()
	}
}
