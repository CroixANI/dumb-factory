package store

import (
	"errors"
	"fmt"
	"time"
)

type DeliveryKind string

const (
	DeliveryMerged DeliveryKind = "merged"
	DeliveryNoWork DeliveryKind = "no_work"
	DeliveryClosed DeliveryKind = "closed"
)

const (
	SummaryReady            = "ready"
	SummaryConflictRepaired = "conflict repair finished"
)

var (
	ErrUnsupportedDelivery = errors.New("unsupported delivery evidence")
	ErrStaleDelivery       = errors.New("delivery evidence names another PR")
)

type DeliveryEvidence struct {
	Kind  DeliveryKind `json:"kind"`
	At    time.Time    `json:"at"`
	PRURL string       `json:"pr_url,omitempty"`
}

func (e *DeliveryEvidence) strength() int {
	if e == nil {
		return 0
	}
	switch e.Kind {
	case DeliveryMerged:
		return 2
	case DeliveryNoWork:
		return 1
	}
	return 0
}

func (e *DeliveryEvidence) delivered() bool {
	return e.strength() > 0
}

func (e *DeliveryEvidence) closedPR(prURL string) bool {
	return e != nil && e.Kind == DeliveryClosed && prURL != "" && SamePR(e.PRURL, prURL)
}

func SamePR(a, b string) bool {
	return canonicalPRURL(a) == canonicalPRURL(b)
}

func cloneDelivery(e *DeliveryEvidence) *DeliveryEvidence {
	if e == nil {
		return nil
	}
	c := *e
	c.At = c.At.UTC()
	return &c
}

func validDelivery(r *RunSummary, e DeliveryEvidence, now time.Time) (DeliveryEvidence, error) {
	switch e.Kind {
	case DeliveryMerged:
	case DeliveryNoWork:
		if !r.archiveTarget() {
			return e, fmt.Errorf("%w: %s for a %s run", ErrUnsupportedDelivery, e.Kind, r.Kind)
		}
	case DeliveryClosed:
		if e.PRURL == "" && r.PRURL == "" {
			return e, fmt.Errorf("%w: %s without a PR", ErrUnsupportedDelivery, e.Kind)
		}
	default:
		return e, fmt.Errorf("%w: kind %q", ErrUnsupportedDelivery, e.Kind)
	}
	switch {
	case e.PRURL == "":
		e.PRURL = r.PRURL
	case r.PRURL != "" && !SamePR(r.PRURL, e.PRURL):
		return e, fmt.Errorf("%w: %s, run tracks %s", ErrStaleDelivery, e.PRURL, r.PRURL)
	}
	if e.At.IsZero() {
		e.At = now
	}
	e.At = e.At.UTC()
	return e, nil
}

func preferDelivery(current, next *DeliveryEvidence) *DeliveryEvidence {
	if next.strength() > current.strength() {
		return next
	}
	return current
}

func (r *RunSummary) archiveTarget() bool {
	return r.Kind == KindArchive || r.BlueprintID == BlueprintArchive
}
