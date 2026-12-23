package readypr

import (
	"context"
	"strings"
)

type Outcome string

const (
	Merged   Outcome = "merged"
	Closed   Outcome = "closed"
	Canceled Outcome = "canceled"
)

type Identity struct {
	Repo   string
	Number int
}

func Identify(repo string, number int) Identity {
	return Identity{Repo: strings.ToLower(repo), Number: number}
}

type Handoff struct {
	PR         Identity
	Start      func(context.Context, func(Outcome))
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
