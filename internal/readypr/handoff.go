package readypr

import (
	"context"
	"errors"
	"strings"
	"time"

	"dumb-factory/internal/github"
)

var ErrHeld = errors.New("pull request waits for a person or other work")

type Outcome string

const (
	Escalated Outcome = "escalated"
	HandedOff Outcome = "handoff"
	Merged    Outcome = "merged"
	Closed    Outcome = "closed"
	Canceled  Outcome = "canceled"
)

type Identity struct {
	Repo   string
	Number int
}

func Identify(repo string, number int) Identity {
	return Identity{Repo: strings.ToLower(repo), Number: number}
}

type Repair struct {
	Head     string
	Conflict bool
	Failed   *github.FailedRunAttempt
}

type Hold uint8

const (
	HoldUnknown Hold = iota
	HoldAbsent
	HoldPresent
)

type Observation struct {
	Repair      Repair
	Terminal    Outcome
	After       time.Duration
	Err         error
	Hold        Hold
	Provisional bool
}

type Monitor interface {
	Observe(context.Context) Observation
	CoderReady() (bool, time.Time)
	Assign(slot int)
	Repair(context.Context, int, Repair) Outcome
	Finish(Outcome)
}

type Recovered struct {
	Issue   github.Issue
	Monitor Monitor
}

type Handoff struct {
	PR         Identity
	Accept     func(Identity) bool
	AcceptHeld func(Identity) bool
	Monitor    Monitor
	Quarantine func(error)
}

type handoffKey struct{}

func WithHandoff(ctx context.Context, h *Handoff) context.Context {
	return context.WithValue(ctx, handoffKey{}, h)
}

func FromContext(ctx context.Context) *Handoff {
	h, _ := ctx.Value(handoffKey{}).(*Handoff)
	return h
}

type WatchState uint8

const (
	Unwatched WatchState = iota
	WatchUnknown
	WatchReady
	WatchDraft
)

type watchKey struct{}

func WithWatch(ctx context.Context, report func(WatchState)) context.Context {
	return context.WithValue(ctx, watchKey{}, report)
}

func ReportWatch(ctx context.Context, state WatchState) {
	if report, ok := ctx.Value(watchKey{}).(func(WatchState)); ok {
		report(state)
	}
}
