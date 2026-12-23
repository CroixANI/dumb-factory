package factory

import (
	"strings"

	"dumb-factory/internal/github"
)

type prIdentity struct {
	repo   string
	number int
}

func newPRIdentity(repo string, number int) prIdentity {
	return prIdentity{repo: strings.ToLower(repo), number: number}
}

type prCapacity struct {
	limit int
	open  map[prIdentity]bool
}

func newPRCapacity(limit int, prs []github.OpenPRClaim) prCapacity {
	c := prCapacity{limit: limit}
	if limit > 0 {
		c.open = make(map[prIdentity]bool, len(prs))
		for _, pr := range prs {
			c.open[newPRIdentity(pr.Repo, pr.Number)] = true
		}
	}
	return c
}

func (c prCapacity) count(claims map[int]issueClaim) (prs, reservations int) {
	local := make(map[prIdentity]bool)
	for _, claim := range claims {
		switch {
		case claim.pr.number == 0:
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
	if ok && claim.owner == owner && claim.pr.number == 0 {
		claim.pr = newPRIdentity(repo, number)
		s.issues[owner.issue] = claim
	}
}
